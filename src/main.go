// Night Watch HTTP service: GET /health, POST /decide. One process; all state in memory.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
)

type result struct {
	status int
	body   any
}

type pending struct {
	canon string
	ev    *Event
	done  chan struct{}
	res   result
}

type compileJob struct {
	done chan struct{}
	res  map[string]Rule
	err  error
}

type Night struct {
	mu       sync.Mutex
	s        *Session
	buffer   map[int64]*pending
	compiles map[int64]*compileJob // RULES_UPDATE compiles started at arrival
	timer    *time.Timer
	timerFor int64
	timerGen int64
	gap      time.Duration
}

// maxBody caps a request body (a ruleset is a few KB) so one client cannot exhaust memory.
const maxBody = 1 << 20

var (
	sessionsMu sync.Mutex
	sessions   = map[string]*Night{}
)

// safe turns a panic in a handler into a plain 500 instead of an aborted connection.
func safe(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("handler panic: %v", rec)
				writeJSON(w, 500, errBody("INTERNAL"))
			}
		}()
		h(w, r)
	}
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(body)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

func errBody(code string) map[string]string { return map[string]string{"error": code} }

func startCompile(rs map[string]any, deadline time.Time) *compileJob {
	j := &compileJob{done: make(chan struct{})}
	go func() {
		j.res, j.err = CompileRules(rs, deadline)
		close(j.done)
	}()
	return j
}

// process the next in-order event; caller holds n.mu.
func (n *Night) process(p *pending) result {
	s, ev := n.s, p.ev
	res := result{200, ack()}
	switch ev.Type {
	case "RULES_UPDATE":
		j := n.compiles[ev.Seq]
		delete(n.compiles, ev.Seq)
		if j == nil {
			j = startCompile(ev.M["rules"].(map[string]any), time.Now().Add(budget))
		}
		<-j.done
		if j.err != nil {
			log.Printf("RULES_UPDATE compile failed in %s: %v", s.SID, j.err)
			res = result{422, errBody("COMPILATION_FAILED")}
		} else {
			s.SetRules(ev.M["rules"].(map[string]any), j.res)
		}
	case "SESSION_START":
		// a SESSION_START with a new seq in an existing night: nothing to do
	default:
		func() {
			defer func() {
				if r := recover(); r != nil {
					log.Printf("processing seq %d panicked: %v", ev.Seq, r)
					res = result{200, ack()}
				}
			}()
			res = result{200, s.Process(ev)}
		}()
	}
	n.record(ev, res, p.canon)
	return res
}

func (n *Night) record(ev *Event, res result, canon string) {
	s := n.s
	s.Responses[ev.Seq] = Stored{res.status, res.body, canon}
	s.History = append(s.History, ev)
	s.BySeq[ev.Seq] = ev
	s.NextSeq = ev.Seq + 1
}

func (n *Night) drain() {
	for {
		p, ok := n.buffer[n.s.NextSeq]
		if !ok {
			break
		}
		delete(n.buffer, n.s.NextSeq)
		p.res = n.process(p)
		close(p.done)
	}
	n.armTimer()
}

func (n *Night) armTimer() {
	if len(n.buffer) == 0 {
		if n.timer != nil {
			n.timer.Stop()
		}
		n.timer, n.timerFor = nil, 0
		n.timerGen++
		return
	}
	if n.timer != nil && n.timerFor == n.s.NextSeq {
		return
	}
	if n.timer != nil {
		n.timer.Stop()
	}
	n.timerGen++
	gen, target := n.timerGen, n.s.NextSeq
	n.timerFor = target
	n.timer = time.AfterFunc(n.gap, func() {
		n.mu.Lock()
		defer n.mu.Unlock()
		if n.timerGen != gen {
			return
		}
		_, waiting := n.buffer[target]
		if n.s.NextSeq == target && !waiting && len(n.buffer) > 0 {
			log.Printf("%s: giving up on seq %d", n.s.SID, target)
			n.s.NextSeq = target + 1
			n.timer, n.timerFor = nil, 0
			n.drain()
		}
	})
}

func handleStart(w http.ResponseWriter, m map[string]any, ev *Event, arrived time.Time) {
	sid := m["session_id"].(string)
	cfg := m["config"].(map[string]any)
	sessionsMu.Lock()
	n, exists := sessions[sid]
	if !exists {
		s := NewSession(sid, cfg)
		n = &Night{s: s, buffer: map[int64]*pending{}, compiles: map[int64]*compileJob{},
			gap: time.Duration(s.GapMs) * time.Millisecond}
		sessions[sid] = n
		n.mu.Lock() // take the night lock before it is visible, so a racing duplicate waits for this compile
	}
	sessionsMu.Unlock()
	canon := Canonical(m)
	if exists {
		n.mu.Lock()
	}
	defer n.mu.Unlock()
	s := n.s
	if st, ok := s.Responses[ev.Seq]; ok {
		if st.Canon != canon {
			writeJSON(w, 409, errBody("PAYLOAD_MISMATCH"))
			return
		}
		writeJSON(w, st.Status, st.Body)
		return
	}
	if exists {
		if ev.Seq < s.NextSeq {
			writeJSON(w, 409, errBody("STALE_SEQ"))
		} else {
			writeJSON(w, 200, ack())
		}
		return
	}
	rs := cfg["rules"].(map[string]any)
	res := result{200, ack()}
	compiled, err := CompileRules(rs, arrived.Add(budget))
	if err != nil {
		log.Printf("SESSION_START compile failed in %s: %v", sid, err)
		s.ClearRules(rs)
		res = result{422, errBody("COMPILATION_FAILED")}
	} else {
		s.SetRules(rs, compiled)
	}
	n.record(ev, res, canon)
	n.drain()
	writeJSON(w, res.status, res.body)
}

func handleDecide(w http.ResponseWriter, r *http.Request) {
	arrived := time.Now()
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		writeJSON(w, 400, errBody("MALFORMED_JSON"))
		return
	}
	v, err := decodeJSON(raw)
	if err != nil {
		writeJSON(w, 400, errBody("MALFORMED_JSON"))
		return
	}
	if e := Validate(v); e != nil {
		writeJSON(w, e.Status, errBody(e.Code))
		return
	}
	m := v.(map[string]any)
	ev := NewEvent(m)
	if ev.Type == "SESSION_START" {
		handleStart(w, m, ev, arrived)
		return
	}
	sessionsMu.Lock()
	n := sessions[m["session_id"].(string)]
	sessionsMu.Unlock()
	if n == nil {
		writeJSON(w, 400, errBody("UNKNOWN_SESSION"))
		return
	}
	s := n.s // Accounts is fixed after creation: safe to read without the lock
	if isMoney(ev.Type) && !s.Accounts[ev.Str("account_id")] {
		writeJSON(w, 400, errBody("UNKNOWN_ACCOUNT"))
		return
	}
	if ev.Type == "TRANSFER" && ev.Str("rail") == "INTERNAL" {
		if cp, _ := getPath(m, "counterparty.account_id").(string); !s.Accounts[cp] {
			writeJSON(w, 400, errBody("UNKNOWN_ACCOUNT"))
			return
		}
	}
	canon := Canonical(m)
	n.mu.Lock()
	if st, ok := s.Responses[ev.Seq]; ok {
		n.mu.Unlock()
		if st.Canon != canon {
			writeJSON(w, 409, errBody("PAYLOAD_MISMATCH"))
			return
		}
		writeJSON(w, st.Status, st.Body)
		return
	}
	p, buffered := n.buffer[ev.Seq]
	if buffered {
		if p.canon != canon {
			n.mu.Unlock()
			writeJSON(w, 409, errBody("PAYLOAD_MISMATCH"))
			return
		}
	} else {
		if ev.Seq < s.NextSeq {
			n.mu.Unlock()
			writeJSON(w, 409, errBody("STALE_SEQ"))
			return
		}
		if ev.Type == "RULES_UPDATE" {
			// compile from arrival so buffer wait + compile stays inside the 8 s limit
			n.compiles[ev.Seq] = startCompile(m["rules"].(map[string]any), arrived.Add(budget))
		}
		p = &pending{canon: canon, ev: ev, done: make(chan struct{})}
		n.buffer[ev.Seq] = p
		if ev.Seq == s.NextSeq {
			n.drain()
		} else {
			n.armTimer()
		}
	}
	n.mu.Unlock()
	select {
	case <-p.done:
		writeJSON(w, p.res.status, p.res.body)
	case <-time.After(time.Until(arrived.Add(7600 * time.Millisecond))):
		writeJSON(w, 409, errBody("STALE_SEQ"))
	}
}

// handleSeed preloads compiled rules for offline tests. Enabled only with NW_TEST_SEED=1.
func handleSeed(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	v, err := decodeJSON(raw)
	m, ok := v.(map[string]any)
	if err != nil || !ok {
		writeJSON(w, 400, errBody("MALFORMED_JSON"))
		return
	}
	cm, _ := m["compiled"].(map[string]any)
	then, _ := cm["then"].(map[string]any)
	id, _ := m["id"].(string)
	text, _ := m["text"].(string)
	dec, _ := then["decision"].(string)
	rea, _ := then["reason"].(string)
	fz, _ := then["freeze"].(bool)
	st, _ := cm["stop"].(bool)
	SeedCache(id, text, Rule{When: cm["when"], Then: Then{dec, rea, fz}, Stop: st})
	writeJSON(w, 200, map[string]string{"status": "ok"})
}

// runCompileCLI: `nightwatch compile` reads a ruleset JSON on stdin and prints
// {"elapsed_s": x, "rules": {...}} or {"error": ...}. Used by tests/compile_phrasings.py.
func runCompileCLI() {
	raw, _ := io.ReadAll(os.Stdin)
	v, err := decodeJSON(raw)
	rs, ok := v.(map[string]any)
	if err != nil || !ok {
		log.Fatal("stdin must be a ruleset JSON object")
	}
	t0 := time.Now()
	got, err := CompileRules(rs, t0.Add(budget))
	out := map[string]any{"elapsed_s": time.Since(t0).Seconds()}
	if err != nil {
		out["error"] = err.Error()
	} else {
		out["rules"] = got
	}
	b, _ := json.Marshal(out)
	os.Stdout.Write(append(b, '\n'))
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "compile" {
		runCompileCLI()
		return
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("POST /decide", safe(handleDecide))
	if os.Getenv("NW_TEST_SEED") == "1" {
		mux.HandleFunc("POST /_seed", handleSeed)
	}
	port := envOr("PORT", "8000")
	log.Printf("Night Watch listening on :%s (deterministic rule compiler)", port)
	srv := &http.Server{Addr: ":" + port, Handler: mux, ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 30 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 120 * time.Second,
		MaxHeaderBytes: 64 << 10}
	go func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("listen: %v", err)
		}
	}()
	// graceful shutdown: let in-flight /decide calls finish (each is bounded by ~8 s)
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
	ctx, cancel := context.WithTimeout(context.Background(), 9*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		log.Printf("shutdown: %v", err)
	}
}
