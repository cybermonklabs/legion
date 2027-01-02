import re,sys,statistics
for p in sys.argv[1:]:
    v={}
    for line in open(p,errors='replace'):
        g=re.search(r'rendered an OpenAPI document","root":"([^"]+)","bytes":(\d+).*?"took_ms":(\d+)',line)
        if g: v.setdefault((g[1],g[2]),set()).add((line[:60],int(g[3])))
    print(p[-40:])
    for k,s in v.items(): x=sorted(t for _,t in s); print('   render',k,len(x),'median',statistics.median(x),'max',x[-1])
