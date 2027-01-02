import json,sys,re
def rows(f):
    out={}
    for l in open(f):
        m=re.match(r'^(\w) (\S+)\s+(\S+)\s+(\S+)\s+end=.*?\| left=(\S*)\s+live=(\S*)',l)
        if m: out[m.groups()[1:4]]=(m.group(5),m.group(6))
        else: print('unread',l[:80])
    return out
for p in 'nr':
    base=rows(f'log/{p}1.txt'); base.update(rows(f'log/{p}2.txt')); head=rows(f'log/{p}3.txt')
    print(p,'base',len(base),'head',len(head),'changed',sum(base[k]!=head[k] for k in base))
    for k in sorted(head):
        if base.get(k)!=head[k]: print('  ',*k,'|',base.get(k),'->',head[k])
    own=lambda v:'T' in v[1].split(',')
    for o in ('old','1s-after','newer'):
        ks=[k for k in head if k[2]==o and k[0] not in('agent-only','same-roleonly')]
        print('  head',o,'kept',sum(own(head[k]) for k in ks),'of',len(ks),'| ended although old' if o=='old' else '| kept:',[k[:2] for k in ks if own(head[k])!=(o=='old')])
