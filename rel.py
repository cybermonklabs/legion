import json,sys,time
f=sys.argv[1]; key=sys.argv[2:]
for l in open(f):
    r=json.loads(l)
    k=r.get("kind")
    if k in("delivery","reply","published","replayed-new-sequence","direct-to-host"):
        s=json.dumps(r)
        if not key or any(x in s for x in key):
            h=r.get("headers",{})
            t=time.strftime("%H:%M:%S",time.gmtime(r["at"]/1000))+".%03d"%(r["at"]%1000)
            d=""
            if k=="delivery":
                try:
                    e=json.loads(r["data"]); d=(e.get("payload_summary") or "")[:60]
                except Exception: d=r["data"][:60]
                print(t,k,h.get("Envoy-Stream-Seq"),str(h.get("Envoy-Stream-Id"))[:30],"dlv",h.get("Envoy-Delivered"),h.get("Envoy-Subject"),d,"reply",r.get("reply","")[-12:])
            elif k=="reply": print(t,k,r["subject"][-12:],r["data"][:60])
            else: print(t,k,(r.get("ack") or {}).get("seq"),json.dumps(r)[:100])
