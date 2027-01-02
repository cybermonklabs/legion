import json,sys,collections
R=[json.loads(l) for l in open(sys.argv[1])]; c=collections.Counter(); best={}
for a,b in zip(R[::2],R[1::2]):
    say=lambda r:'REFUSED' if (r['gewwriteerr'] or r['gewerr']) else 'stored'
    k=(('right' if a['right'] else 'wrong')+' '+say(a),('right' if b['right'] else 'wrong')+' '+say(b)); c[k]+=1
    if k not in best or len(a['md'])<len(best[k][0]['md']): best[k]=(a,b)
for k,n in c.most_common():
    print(n,' -> '.join(k)); 
    if 'REFUSED' in k[1]: a,b=best[k]; print('     ',json.dumps(b['md']),'\n      now',json.dumps(b['w']),'\n     ',(b['gewwriteerr'] or b['gewerr'])[:200])
