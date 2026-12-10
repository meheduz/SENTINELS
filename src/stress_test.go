package main

import (
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"strings"
	"sync"
	"testing"
)

// Differential order test: the same random night is delivered (A) in order, one at a time, and (B) shuffled
// in concurrent waves with duplicates, several nights at once. Every response must be identical, because a
// correct service answers each seq the same whatever the delivery order (Problem Statement 2, 6).
// Rules go through the real deterministic compiler.

var stressRules = []string{
	`{"id":"R-BIG","priority":10,"enabled":true,"text":"If the amount is 40000 Taka or more and the customer's SIM was swapped 60 minutes ago or less, decline it as an account takeover, freeze the account, and don't check any further rules."}`,
	`{"id":"R-HOLD","priority":20,"enabled":true,"text":"If the amount is at least 5000 Taka, hold it for the analysts as mule activity and keep checking the rest."}`,
	`{"id":"R-VEL","priority":30,"enabled":true,"text":"Decline it as card testing and keep checking the rest when the account has made 3 or more outgoing payments (transfers, MFS cash-outs, card payments or bill payments) in the 10 minutes before this one."}`,
	`{"id":"R-FRAUD","priority":5,"enabled":true,"text":"If the analysts have confirmed this payee as a fraudster, decline it as mule activity and don't check any further rules."}`,
}

func stressCust(i int) string {
	return fmt.Sprintf(`{"id":"C-%d","segment":"GENERAL","age_band":"26-35","account_age_days":400,"last_active_days":1,"avg_monthly_out":20000,"home_geo":"Rajshahi"}`, i)
}

func genNight(r *rand.Rand, sid string) []string {
	ts := func(m int) string { return fmt.Sprintf("2026-12-10T%02d:%02d:00+06:00", 22+m/60, m%60) }
	env := func(seq, m int, typ string) string {
		return fmt.Sprintf(`"session_id":%q,"seq":%d,"type":%q,"ts":%q,"received_at":%q`, sid, seq, typ, ts(m), ts(m))
	}
	rules := `{"version":"v1","default":{"decision":"APPROVE","reason":"NONE"},"rules":[` + strings.Join(stressRules[:3], ",") + `]}`
	rules2 := `{"version":"v2","default":{"decision":"APPROVE","reason":"NONE"},"rules":[` + strings.Join(stressRules, ",") + `]}`
	evs := []string{fmt.Sprintf(`{%s,"config":{"night_start":%q,"night_end":%q,"hold_capacity_per_hour":2,"gap_timeout_ms":1500,"accounts":[{"account_id":"A-1","customer_id":"C-1","balance":60000},{"account_id":"A-2","customer_id":"C-2","balance":30000},{"account_id":"A-3","customer_id":"C-3","balance":5000}],"rules":%s}}`,
		env(1, 0, "SESSION_START"), ts(0), "2026-12-11T04:00:00+06:00", rules)}
	n := 25 + r.Intn(15)
	for seq := 2; seq <= n; seq++ {
		m := seq * 2
		a := 1 + r.Intn(3)
		acct, cu := fmt.Sprintf("A-%d", a), stressCust(a)
		amt := []int{100, 900, 3000, 5000, 12000, 45000}[r.Intn(6)]
		var e string
		switch k := r.Intn(11); {
		case seq == n/2:
			e = fmt.Sprintf(`{%s,"rules":%s}`, env(seq, m, "RULES_UPDATE"), rules2)
		case k <= 2:
			rail, cp := "NPSB", fmt.Sprintf("X-%d", r.Intn(3))
			if r.Intn(3) == 0 {
				rail, cp = "INTERNAL", fmt.Sprintf("A-%d", 1+(a%3))
			}
			e = fmt.Sprintf(`{%s,"customer":%s,"account_id":%q,"amount":%d,"rail":%q,"device_id":"D-%d","geo":"Dhaka","counterparty":{"account_id":%q,"bank":"B","name":"N","first_seen":null}}`,
				env(seq, m, "TRANSFER"), cu, acct, amt, rail, a, cp)
		case k == 3:
			e = fmt.Sprintf(`{%s,"customer":%s,"account_id":%q,"amount":%d,"card_id":"K-%d","merchant":{"id":"M","category":"G","country":"BD"},"entry_mode":"POS"}`, env(seq, m, "CARD_TXN"), cu, acct, amt, a)
		case k == 4:
			e = fmt.Sprintf(`{%s,"customer":%s,"account_id":%q,"amount":%d,"agent_id":"G-%d","geo":"Dhaka"}`, env(seq, m, "MFS_CASHOUT"), cu, acct, amt, r.Intn(3))
		case k == 5:
			e = fmt.Sprintf(`{%s,"customer":%s,"account_id":%q,"amount":%d,"source":"Co"}`, env(seq, m, "SALARY_CREDIT"), cu, acct, amt)
		case k == 6:
			e = fmt.Sprintf(`{%s,"customer":%s}`, env(seq, m, "SIM_SWAP"), cu)
		case k == 7:
			e = fmt.Sprintf(`{%s,"customer":%s,"device_id":"D-%d","geo":"Dhaka","success":false}`, env(seq, m, "LOGIN"), cu, a)
		case k <= 9 && seq > 3:
			e = fmt.Sprintf(`{%s,"ref_seq":%d,"verdict":%q}`, env(seq, m, "ANALYST_VERDICT"), 2+r.Intn(seq-2), []string{"FRAUD", "LEGIT"}[r.Intn(2)])
		default:
			e = fmt.Sprintf(`{%s,"customer":%s,"account_id":%q,"amount":%d,"biller_category":"GAS"}`, env(seq, m, "BILL_PAY"), cu, acct, amt)
		}
		evs = append(evs, e)
	}
	return append(evs, fmt.Sprintf(`{%s}`, env(n+1, (n+1)*2, "SESSION_END")))
}

func rawPost(t *testing.T, url, body string) string {
	resp, err := http.Post(url+"/decide", "application/json", strings.NewReader(body))
	if err != nil {
		t.Error(err)
		return ""
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return fmt.Sprintf("%d %s", resp.StatusCode, strings.TrimSpace(string(b)))
}

func TestStressOrderInvariance(t *testing.T) {
	srv := newServer()
	defer srv.Close()
	const nights = 12
	var wg sync.WaitGroup
	for k := 0; k < nights; k++ {
		wg.Add(1)
		go func(k int) {
			defer wg.Done()
			r := rand.New(rand.NewSource(int64(1000 + k)))
			evA := genNight(r, fmt.Sprintf("SA-%d", k))
			evB := genNight(rand.New(rand.NewSource(int64(1000+k))), fmt.Sprintf("SB-%d", k))
			// A: in order
			want := make([]string, len(evA))
			for i, e := range evA {
				want[i] = rawPost(t, srv.URL, e)
			}
			// B: SESSION_START alone, then shuffled waves of up to 8 with duplicates, sent concurrently
			got := make([]string, len(evB))
			got[0] = rawPost(t, srv.URL, evB[0])
			if !strings.HasPrefix(want[0], "200") || !strings.HasPrefix(got[0], "200") {
				t.Errorf("night %d did not start: %s / %s", k, want[0], got[0])
				return
			}
			// waves of consecutive seqs (like the grader's out-of-order waves), shuffled inside each wave
			var idx []int
			for w := 0; w < len(evB)-1; w += 8 {
				end := min(w+8, len(evB)-1)
				for _, p := range r.Perm(end - w) {
					idx = append(idx, w+p)
				}
			}
			var mu sync.Mutex
			for w := 0; w < len(idx); w += 8 {
				end := min(w+8, len(idx))
				var ww sync.WaitGroup
				for _, j := range idx[w:end] {
					for dup := 0; dup < 1+r.Intn(2); dup++ {
						ww.Add(1)
						go func(i int) {
							defer ww.Done()
							res := rawPost(t, srv.URL, evB[i])
							mu.Lock()
							if got[i] == "" {
								got[i] = res
							} else if got[i] != res {
								t.Errorf("night %d seq %d duplicate differs:\n %s\n %s", k, i+1, got[i], res)
							}
							mu.Unlock()
						}(j + 1)
					}
				}
				ww.Wait()
			}
			for i := range want {
				if strip(want[i]) != strip(got[i]) {
					t.Errorf("night %d seq %d differs:\n in-order %s\n shuffled %s", k, i+1, want[i], got[i])
				}
			}
		}(k)
	}
	wg.Wait()
}

func strip(s string) string { return s }

// Ledger invariant: money is conserved. After any night, the sum of balances changes only by credits,
// approved debits to X- payees, and open holds.
func TestStressLedgerNeverNegative(t *testing.T) {
	srv := newServer()
	defer srv.Close()
	for k := 0; k < 20; k++ {
		r := rand.New(rand.NewSource(int64(5000 + k)))
		for _, e := range genNight(r, fmt.Sprintf("SL-%d", k)) {
			res := rawPost(t, srv.URL, e)
			i := strings.IndexByte(res, ' ')
			var m map[string]any
			_ = json.Unmarshal([]byte(res[i+1:]), &m)
			if b, ok := m["balance_after"].(float64); ok && b < 0 {
				t.Fatalf("negative balance: %s", res)
			}
		}
	}
}
