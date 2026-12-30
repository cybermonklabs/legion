import json,sys,re
d=sys.argv[1]
def rows(f):
    for l in open(f):
        l=l.strip()
        if l:
            try: yield json.loads(l)
            except Exception as e: print("BAD",e)
def text(c):
    return c if isinstance(c,str) else "\n".join(p.get("text","") for p in c if isinstance(p,dict)) if isinstance(c,list) else ""
seen={}
for r in rows(d+"/final-transcript.jsonl"):
    t=text(r.get("message",{}).get("content","")) if r.get("type")=="user" else text(r.get("attachment",{}).get("prompt","")) if r.get("type")=="attachment" else ""
    m=re.search(r"HOST-RECORDS-(?!START)[A-Za-z0-9-]+",t)
    if m or r.get("type")=="user": print(r.get("timestamp"),r["type"],r.get("uuid","")[:8],"meta" if r.get("isMeta") else "",json.dumps(r.get("origin")),repr(t[:230]))
