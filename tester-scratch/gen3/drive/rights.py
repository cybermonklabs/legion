"""rights.py OLD.json NEW.json: each right that OLD gives Dispatch and the listener and NEW does not cover, and each denial that only NEW has."""
import json,sys
a,b=[json.load(open(p)) for p in sys.argv[1:3]];k=lambda d,n:next((v or [] for x,v in d.items() if x.lower()==n.lower()),[])
def covers(w,s):
    w,s=w.split(' '),s.split(' ')
    if len(w)>1 and w[1:]!=s[1:]:return False
    w,s=w[0].split('.'),s[0].split('.')
    for i,t in enumerate(w):
        if t=='>':return len(s)>i
        if i>=len(s) or s[i]=='>' or (t!='*' and t!=s[i]):return False
    return len(w)==len(s)
for who in ('dispatch','listener'):
    for part in ('Publish','Subscribe'):
        gone=[s for s in k(a[who],part) if not any(covers(w,s) for w in k(b[who],part))];print('tester: rights',who,part,len(k(a[who],part)),'before,',len(k(b[who],part)),'now; no longer covered:',gone or 'none')
    for part in ('PublishDeny','SubscribeDeny'):
        new=[s for s in k(b[who],part) if not any(covers(w,s) for w in k(a[who],part))];print('tester: rights',who,part,'denied now and not before:',new or 'none')
