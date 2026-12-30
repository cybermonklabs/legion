"""step11.py : reach begins at 0 in a mailbox that comes back."""
K='/legion/scratch/tmp/infra9024-r12.Vz7asB/box/packages/envoy/nativeclient/'; G='/legion/scratch/tmp/core62/gaps/v46/'
def edit(p,pairs):
    t=open(p).read()
    for a,b,*n in pairs:
        n=n[0] if n else 1
        assert t.count(a)==n,(p,t.count(a),a); t=t.replace(a,b)
    open(p,'w').write(t)
t=open(K+'messages.go').read(); i=t.index('func (m *messages) highestHeardOf('); j=t.index('\n}\n',i)+4; t=t[:i]+t[j:]; open(K+'messages.go','w').write(t)
edit(K+'messages.go',[('	isHere    bool\n',''),(', isHere: store == m.store}','}'),('		heard.isHere = heard.isHere || k.copies[i].isHere\n','')])
edit(K+'mailbox.go',[
('moved(store string, isHeld func(string) bool) bool','moved(store string) bool'),
('spot{}, spot{}, m.highestHeardOf(isHeld), 0','spot{}, spot{}, 0, 0'),
('	hasMoved := m.moved(p.MailboxID, isHeld)\n','	m.moved(p.MailboxID)\n'),
('!m.rests() && !hasMoved {','!m.rests() {'),
])
edit(K+'inbox.go',[('b.moved(store, b.isHeld)','b.moved(store)')])
edit(K+'mailbox_test.go',[('b.moved(storeTwo, b.isHeld)','b.moved(storeTwo)',2)])
edit(K+'inbox_test.go',[('c.isShown, c.isHere, c.heardWith','c.isShown, c.heardWith'),('isPassed isShown isHere"','isPassed isShown"')])
t=open(K+'inbox_cases_test.go').read()
i=t.index('\nfunc TestInbox_LV12_ANumberLearnedWhileItsMailboxStoodIsReachAgain('); j=t.index('\n}\n',i)+3; t=t[:i]+t[j:]
a='w.b.moved(storeOne, w.b.isHeld)'; assert t.count(a)==1; t=t.replace(a,'w.b.moved(storeOne)')
open(K+'inbox_cases_test.go','w').write(t)
L=open(G+'builds.py').read().split('\n')
L=[l for l in L if not l.startswith(("b('rev-9',","b('rev-10',"))]
at=next(n for n,l in enumerate(L) if l.startswith("b('rev-16',"))
L[at]="b('rev-16','2 LV12 | the number of another mailbox\\'s time is reach once that mailbox stands',(M,'spot{}, spot{}, 0, 0','spot{}, spot{}, m.hold(), 0'))"
open(G+'builds.py','w').write('\n'.join(L))
edit(G+'older_builds.py',[
("m.answered, m.stands, m.reach, m.sentMost = spot{}, spot{}, m.highestHeardOf(isHeld), 0','m.answered, m.stands, m.reach = spot{}, spot{}, m.highestHeardOf(isHeld)'","m.answered, m.stands, m.reach, m.sentMost = spot{}, spot{}, 0, 0','m.answered, m.stands, m.reach = spot{}, spot{}, 0'"),
("m.answered, m.stands, m.reach, m.sentMost = spot{}, spot{}, m.highestHeardOf(isHeld), 0','m.stands, m.reach, m.sentMost = spot{}, m.highestHeardOf(isHeld), 0'","m.answered, m.stands, m.reach, m.sentMost = spot{}, spot{}, 0, 0','m.stands, m.reach, m.sentMost = spot{}, 0, 0'"),
])
