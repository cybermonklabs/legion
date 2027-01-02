import json,sys
for d in json.load(open(sys.argv[1])):
    if "bad" in d: print("BAD |",d["name"],"|",repr(d["bad"])[:300]); continue
    print(d["needs"],"|",d["name"])
    if d["needs"]!="nothing":
        print("     whole:", ("REFUSED "+d["refusal"] if d["refusal"] else repr(d["document"]))[:330])
        for p in (d["parts"] or [])[-1:]: print("     parts:", repr(p)[:330])
