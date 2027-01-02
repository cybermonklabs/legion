import json,sys,tarfile,re
t=tarfile.open(sys.argv[1]); cases={}; keep=[]
for m in t.getmembers():
    if not m.isfile() or not re.search('zz_tester|twobuild_previous',m.name): continue
    b=t.extractfile(m).read().decode('utf8','replace')
    if m.name.endswith('go-cases.jsonl'):
        for l in b.splitlines():
            try: d=json.loads(l)
            except ValueError: continue
            cases.setdefault(json.dumps({k:d[k] for k in d if k.lower() in('test','name','result','action','outcome','status','case')}),m.name.split('/cmd/dispatch/')[1].split('/')[0])
    elif m.name.endswith('test.log'):
        for l in b.splitlines():
            if re.search(r'--- (PASS|FAIL|SKIP)|zz_tester_check_journal_test\.go:\d+',l) : keep.append(m.name.split('/cmd/dispatch/')[1].split('/')[0][:12]+' '+l[:420])
print(len(cases),'case rows'); [print(v,k[:230]) for k,v in cases.items()]
print('\n'.join(dict.fromkeys(keep)))
