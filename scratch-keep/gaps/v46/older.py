"""older.py : the older builds of the mailbox half whose text is gone from my tree, with their edits."""
import json
K='/legion/scratch/tmp/infra9024-r12.Vz7asB/box/packages/envoy/nativeclient/'
B=json.load(open('/legion/scratch/tmp/core62/builds-now40.json')); src={}
def s(f):
    f=f.split('/')[-1]
    if f not in src: src[f]=open(K+f).read()
    return src[f]
mine=('inbox.go','mailbox.go','mailcore.go')
gone=[b for b in B if any(e['file'].split('/')[-1] in mine and s(e['file']).count(e['old'])!=1 for e in b['edits'])]
json.dump(gone,open('/legion/scratch/tmp/core62/gaps/v46/older-gone.json','w'),indent=1)
print(len(gone),'gone of',sum(any(e['file'].split('/')[-1] in mine for e in b['edits']) for b in B))
for b in gone:
    print('==',b['id'],'|',b['case'])
    for e in b['edits']: print('  ',e['file'].split('/')[-1],s(e['file']).count(e['old']),'OLD',repr(e['old'])[:330]); print('      NEW',repr(e['new'])[:330])
