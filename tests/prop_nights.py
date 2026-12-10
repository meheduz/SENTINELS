import httpx,json,random,copy,concurrent.futures as cf
U=__import__("os").environ.get("NW_URL","http://127.0.0.1:8000")+"/decide"
n0=json.load(open(__import__("os").path.join(__import__("os").path.dirname(__file__),"../../problem_set/Night_Watch_Night_0.json")))
evs=[e for e in json.dumps(n0)]  # placeholder
def find(o):
  if isinstance(o,dict):
    if o.get("type")=="SESSION_START": return o
    for v in o.values():
      r=find(v)
      if r: return r
  if isinstance(o,list):
    for v in o:
      r=find(v)
      if r: return r
start=find(n0); rules=start["config"]["rules"]
cust=lambda c:{"id":c,"segment":"GENERAL","age_band":"26-35","account_age_days":10,"last_active_days":1,"avg_monthly_out":5000,"home_geo":"Dhaka"}
def night(sid,rng):
  T=lambda m:"2026-12-10T%02d:%02d:00+06:00"%(22+m//60,m%60)
  evs=[]; m=0
  for s in range(2,40):
    m+=rng.randint(0,3); c=rng.choice(["C1","C2"]); a={"C1":"A-1","C2":"A-2"}[c]
    t=rng.choice(["TRANSFER","TRANSFER","LOGIN","SIM_SWAP","SALARY_CREDIT","ANALYST_VERDICT","MFS_CASHOUT"])
    e={"session_id":sid,"seq":s,"type":t,"ts":T(m),"received_at":T(m)}
    if t=="TRANSFER": e.update(customer=cust(c),account_id=a,amount=rng.choice([500,20000,60000]),rail=rng.choice(["NPSB","INTERNAL"]),device_id="d",geo="Dhaka",counterparty={"account_id":rng.choice(["A-1","A-2"]),"bank":"b","name":"n","first_seen":rng.choice([None,"2026-01-01"])})
    elif t=="LOGIN": e.update(customer=cust(c),device_id="d",geo="Dhaka",success=rng.random()<.5)
    elif t=="SIM_SWAP": e.update(customer=cust(c))
    elif t=="SALARY_CREDIT": e.update(customer=cust(c),account_id=a,amount=30000,source="x")
    elif t=="MFS_CASHOUT": e.update(customer=cust(c),account_id=a,amount=1000,agent_id="g",geo="Dhaka")
    else: e.update(ref_seq=rng.randint(1,s),verdict=rng.choice(["FRAUD","LEGIT"]))
    evs.append(e)
  T0=T(0)
  st={"session_id":sid,"seq":1,"type":"SESSION_START","ts":T0,"received_at":T0,"config":{"night_start":T0,"night_end":T0,"hold_capacity_per_hour":2,"gap_timeout_ms":1500,"accounts":[{"account_id":"A-1","customer_id":"C1","balance":100000},{"account_id":"A-2","customer_id":"C2","balance":50000}],"rules":rules}}
  return st,evs
bad=0
cl=httpx.Client(timeout=10)
for trial in range(15):
  rng=random.Random(trial)
  st,evs=night("P%dA"%trial,rng)
  cl.post(U,json=st); ref={e["seq"]:cl.post(U,json=e).json() for e in evs}
  st2,evs2=night("P%dB"%trial,random.Random(trial))
  cl.post(U,json=st2)
  order=evs2+rng.sample(evs2,10); rng.shuffle(order)
  with cf.ThreadPoolExecutor(80) as ex:
    res=list(ex.map(lambda e:(e["seq"],httpx.post(U,json=e,timeout=10).json()),order))
  for s,b in res:
    b.pop("explanation",None); r=dict(ref[s]); r.pop("explanation",None)
    if b!=r: bad+=1; print("DIFF",trial,s,r,b)
print("diffs",bad)
