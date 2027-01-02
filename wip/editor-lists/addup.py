import json,sys,re,collections
c=collections.Counter()
for o in re.findall(r'\{[^{}]*\}',sys.stdin.read()):
    try: c.update(json.loads(re.sub(r',\s*\}','}',re.sub(r'^(\s*)(\w+):',r'\1"\2":',o,flags=re.M))))
    except ValueError: print('unread',o[:200])
for k,n in c.most_common(): print(n,k)
