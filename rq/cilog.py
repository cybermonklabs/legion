import re,sys,collections
for f in sys.argv[1:]:
    L=[re.sub(r'\x1b\[[0-9;]*[A-Za-z]','',re.sub(r'^\S+Z ','',l.rstrip())) for l in open('/legion/scratch/tmp/rq/'+f,errors='replace')]
    print('=====',f,len(L))
    seen=collections.OrderedDict()
    for l in L:
        if re.search(r'^FAIL: |^//\S+ .*(FAILED|TIMEOUT|NO STATUS)|^Executed |^ERROR: |--- FAIL|\.go:\d+:\d+: |Not tested|^\s*\d+\) |✘|took [0-9.]+ s; cap|exit code [1-9]|^Build did NOT|\(fail\)',l): seen[l[:230]]=seen.get(l[:230],0)+1
    for k,v in list(seen.items())[:70]: print(v,k)
