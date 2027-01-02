import re,sys
bad=0
for p in sys.argv[1:]:
    s=open(p).read(); m=re.search(r'^import \((.*?)^\)',s,re.S|re.M)
    if not m: continue
    body=s[m.end():]
    for l in m.group(1).splitlines():
        g=re.match(r'\s*(?:(\S+)\s+)?"([^"]+)"',l)
        if not g: continue
        n=g.group(1) or re.sub(r'^v\d+$','',g.group(2).split('/')[-1]) or g.group(2).split('/')[-2]
        n={'nats.go':'nats'}.get(n,n)
        if n in('_','.'): continue
        if not re.search(r'\b'+re.escape(n)+r'\.',body): print(p,'unused:',g.group(2)); bad=1
sys.exit(bad)
