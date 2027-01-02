import json,sys
n=0
for l in sys.stdin:
    r=json.loads(l)
    if r['k'].startswith('right'):
        n+=1
        if n<20: print(json.dumps(r['t']),'|',json.dumps(r['wa']),'|',json.dumps(r['wb']))
print(n,'right texts changed bytes or got worse')
