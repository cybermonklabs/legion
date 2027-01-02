import json,os,collections
T=os.environ['TMPDIR']+'/ew/grid.'
b=json.load(open(T+'ew-base.json')); h=json.load(open(T+'infra-10563.editor-writer.json'))
c=collections.Counter(); ex=collections.defaultdict(list)
for x,y in zip(b,h):
    k=(x['back'],y['back'],'bytes same' if x['t']==y['t'] else 'bytes changed'); c[k]+=1; ex[k].append((x['k'],x['t'],y['t']))
for k,n in c.items(): print(k,n)
for k in ex:
    if (k[0]=='same' and k[2]!='bytes same') or k[1]=='refused' or (k[0]!='refused' and k[1]=='other' and k[2]!='bytes same'):
        print(k)
        for e in ex[k][:14]: print('   ',e)
