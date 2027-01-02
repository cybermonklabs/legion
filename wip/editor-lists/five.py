import json,re,sys,subprocess,os,difflib
d=json.JSONDecoder(); out=[]
on=False
for l in open(sys.argv[1]):
    if 'right -> right, bytes changed' in l: on=True; continue
    if 'right texts changed bytes' in l: break
    if on and l.startswith('"'):
        i=0; v=[]
        while len(v)<3:
            s,i=d.raw_decode(l,i); v.append(s)
            i+=3
        out.append(v)
for t,a,b in out:
    print('=== text'); print(t); print('--- base -> head')
    print('\n'.join(difflib.unified_diff(a.split('\n'),b.split('\n'),lineterm='',n=7)))
json.dump([x[0] for x in out],open('five.json','w'))
