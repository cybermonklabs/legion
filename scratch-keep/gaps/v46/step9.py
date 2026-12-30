"""step9.py : the seven older builds that the second change moved."""
import json
G='/legion/scratch/tmp/core62/gaps/'
p=G+'v46/builds.py'; L=open(p).read().split('\n')
at=next(n for n,l in enumerate(L) if l.startswith("b('rec-12',"))
L[at]="b('rec-12','4 | a message that only a dropped copy has shown holds no place',(R,'		if k.end != endNone {\\n			continue\\n		}\\n		if seq := k.numberIn(m.store); seq != 0 && (lowest','		if k.end != endNone || !slices.ContainsFunc(k.copies, func(c messageCopy) bool { return c.isShown && c.store == m.store }) {\\n			continue\\n		}\\n		if seq := k.numberIn(m.store); seq != 0 && (lowest'))"
open(p,'w').write('\n'.join(L))
p=G+'v46/older_builds.py'; t=open(p).read()
t=t.replace("SAME={\n","SAME={\n'mailbox34-25':('rev-15','a gap that a list answer has saved holds the end while the host has it'),\n",1)
t=t.replace("GONE={\n","GONE={\n'mailbox34-40':'Rules 1 and 5 now want the opposite: the answered place falls with a lower answer. `rev-7` checks that.',\n",1)
t=t.rstrip('\n')+'''
    own='return i.gap != nil && i.gap.Session == b.session && !b.isSaved(i) })'
    for i,case,new in (
        ('mailbox34-21','a gap with the host does not hold the end',own.replace(' })',' && i.state != open })')),
        ('mailbox34-22','a gap that was put off does not hold the end',own.replace(' })',' && i.state != putOff })')),
        ('mailbox34-23','a gap that waits for a slot does not hold the end',own.replace(' })',' && i.state != waiting })')),
        ('mailbox34-24','a gap of another session holds the end',own.replace('i.gap.Session == b.session && ','')),
        ('mailbox34-26','only a gap with the word holds the end',own.replace(' })',' && i.slept })'))):
        b(i,'14 FO31 | '+case,(I,own,new))
'''
open(p,'w').write(t)
g=json.load(open(G+'v46/older-gone.json')); have={x['id'] for x in g}
more={'mailbox34-21','mailbox34-22','mailbox34-23','mailbox34-24','mailbox34-25','mailbox34-26','mailbox34-40'}
g+=[b for b in json.load(open('/legion/scratch/tmp/core62/builds-now40.json')) if b['id'] in more-have]; json.dump(g,open(G+'v46/older-gone.json','w'),indent=1)
