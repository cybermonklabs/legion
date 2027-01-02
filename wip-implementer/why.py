import re,sys
for f in sys.argv[1:]:
    t=open(f,errors='replace').read().replace('\x16','')
    print('=====',f); print('\n'.join(sorted({re.sub(' +',' ',x) for x in re.findall(r'(?m)^//\S+ +(?:FAILED|TIMEOUT).*$',t)})))
    parts=re.split(r'=+ Test output for (//\S+?):\n',t); seen=set()
    for i in range(1,len(parts),2):
        n=parts[i]; b=parts[i+1].split('\n=================')[0].split('\n')
        if n in seen: continue
        pat=re.compile(r'^\s*--- FAIL|cap \d+ s \(|cap \d+ s$|; cap |panic: |gave up waiting|^\s+\w+_test\.go:\d+: (?!testwait|storetest|time=)|\(fail\)|no flag that|flag provided|error: script|exit status [1-9]')
        h=[x for x in b if pat.search(x) and not re.search(r'helpers_test\.go:300: [-+ ]',x)]
        if not any(re.search(r'--- FAIL|cap \d+ s|panic: |\(fail\)|no flag|exit status',x) for x in h): continue
        seen.add(n); print('##',n); k=[]
        for x in h:
            y=re.sub(r'0x[0-9a-f]+','0x',x[:330])
            if y not in k: k.append(y)
        fi=[x for x in k if re.search(r'--- FAIL|cap \d+ s|panic: |gave up|\(fail\)|no flag|exit status',x)]
        print('\n'.join(fi[:9])); 
        for j,x in enumerate(b):
            if x.lstrip().startswith('--- FAIL'):
                c=[y[:260] for y in b[max(0,j-12):j] if re.search(r'_test\.go:\d+: ',y) and 'time=' not in y]
                print('   <', *c[-3:], sep='\n   ')
