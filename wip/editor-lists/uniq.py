"""uniq.py <rows.jsonl> <out.jsonl>: gives each typed block in `w` an id of its own, since Go refuses a text that names two blocks alike"""
import json,re,sys
with open(sys.argv[2],'w') as out:
    for l in open(sys.argv[1]):
        r=json.loads(l); n=[0]
        def own(m): n[0]+=1; return '{#b-%d'%n[0]
        r['w']=re.sub(r'\{#b-1(?![0-9A-Za-z-])',own,r['w']); out.write(json.dumps(r)+'\n')
