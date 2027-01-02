# judge2.py <out>... : counts, and every row that differs for a reason that is not known
import json,sys,re,collections
sys.path.insert(0,'x'); import judge
empty=r'(?:\**\[(?:\\\n[ >]*)*\](?:\([^)]*\)|\[[^\]]*\])\**)'
task=re.compile(r'\[[ xX]\] +'+empty+r'*[ >]*(?:\n|$)|\[[ xX]\] +(?:\[x\]: |\[y\]: |- |\* |1\. |> |# |\||---|```|:::|\[\^)')
dash=re.compile(r'\[[xy]\]: [^\n]*(?:\n[ >]*\'t\')?\n[ >]*-(?:\n|$)')
for f in sys.argv[1:]:
    c=collections.Counter(); left=[]
    for l in open(f):
        r=json.loads(l)
        if not r.get('g'): c['Go refuses']+=1; continue
        s=judge.same(r['g'],r.get('pm'))
        if s=='same': c['same']+=1; continue
        if s!='spread' and task.search(r['md']): c['empty task']+=1; continue
        if dash.search(r['md']): c['dash after a definition']+=1; continue
        c[s]+=1; left.append((s,r))
    print(f,dict(c)); left.sort(key=lambda x:len(x[1]['md']))
    for s,r in left[:25]: print('  ',s,r['id'],json.dumps(r['md'])[:260])
