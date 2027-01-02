import re,sys
t=open(sys.argv[1],errors='replace').read(); step=sys.argv[2]; most=int(sys.argv[3])
a=[m.end() for m in re.finditer(r'(?m)^=== '+step+r' \d+$',t)][-1]; n=re.search(r'(?m)^=== [A-Z]+ \d+$',t[a:]); t=t[a:a+n.start()] if n else t[a:]
for part in re.split(r'\n    generated_test.go:\d+: ',t)[2:]:
    head,_,rest=part.partition('\n'); e=re.findall(r'- (.*)\n\s+text:   (.*)\n\s+detail: (.*)',rest)
    print('##',head[:most]); 
    for i,x,d in e[:int(sys.argv[4])]: print('  ',x[:160]); print('      ',d[:most])
