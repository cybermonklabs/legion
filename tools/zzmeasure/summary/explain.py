import json,sys
def walk(n,rel,s):
    r=n.get("Relation Name") or rel; h,d=n.get("Shared Hit Blocks",0),n.get("Shared Read Blocks",0)
    for c in n.get("Plans",[]):
        h-=c.get("Shared Hit Blocks",0); d-=c.get("Shared Read Blocks",0); walk(c,n.get("Relation Name"),s)
    if not n.get("Relation Name") and not n.get("Index Name"): r=""
    k=f'{r} | {n.get("Index Name") or n["Node Type"]}'; a=s.setdefault(k,[0,0,0,0]); a[0]+=max(h,0); a[1]+=max(d,0); a[2]+=n.get("Actual Loops",0); a[3]+=n.get("Actual Loops",0)*n.get("Actual Rows",0)
p=json.load(open(sys.argv[1]))[0]; r=p["Plan"]; s={}; walk(r,"",s)
print(f'rows {r["Actual Rows"]:.0f} touched {r["Shared Hit Blocks"]+r["Shared Read Blocks"]} read {r["Shared Read Blocks"]} ms {p["Execution Time"]:.0f}')
for k,a in sorted(s.items(),key=lambda x:-x[1][0]-x[1][1])[:22]:
    if a[0]+a[1]>150: print(f'  {k:62s} touched {a[0]+a[1]:8.0f} read {a[1]:7.0f} loops {a[2]:7.0f} rows {a[3]:8.0f}')
