"""step4.py : at_host is read from the records, and a "not now" gives the message back."""
K='/legion/scratch/tmp/infra9024-r12.Vz7asB/box/packages/envoy/nativeclient/'; G='/legion/scratch/tmp/core62/gaps/'
def edit(p,pairs):
    t=open(p).read()
    for a,b in pairs:
        assert t.count(a)==1,(p,t.count(a),a); t=t.replace(a,b)
    open(p,'w').write(t)
t=open(K+'messages.go').read()
i=t.index('func (m *messages) shows('); j=t.index('func (m *messages) passes(')
t=t[:i]+'''func (m *messages) shows(id string, at spot, read uint64) {
	m.isTold(id, m.store, at, read).isShown = true
}

func (m *messages) isHad(id string) { m.known[id].isHad = true }

func (m *messages) atHost() uint64 {
	highest := m.hostHad
	for _, k := range m.known {
		highest = max(highest, m.atHostAs(k))
	}
	return highest
}

func (m *messages) atHostAs(k *message) (highest uint64) {
	for _, c := range k.copies {
		if k.isHad && c.store == m.store && c.isShown {
			highest = max(highest, c.Seq)
		}
	}
	return highest
}

'''+t[j:]
open(K+'messages.go','w').write(t)
edit(K+'messages.go',[
('	wasHad bool\n','	isHad  bool\n'),
('	hostHas uint64\n','	hostHad uint64\n'),
('m.store, m.places, m.hostHas = store, nil, 0','m.store, m.places, m.hostHad = store, nil, 0'),
('func (m *messages) becomes(id string, state messageState) { m.known[id].state = state }\n','''func (m *messages) becomes(id string, state messageState) {
	k := m.known[id]
	k.state, k.isHad = state, k.isHad && state >= messageIsWithHost
}
'''),
('func (m *messages) isTold(id, store string, at spot, read uint64) {\n','func (m *messages) isTold(id, store string, at spot, read uint64) *messageCopy {\n'),
('		k.copies[i] = heard\n		return\n	}\n	k.copies = append(k.copies, heard)\n','		k.copies[i] = heard\n		return &k.copies[i]\n	}\n	k.copies = append(k.copies, heard)\n	return &k.copies[len(k.copies)-1]\n'),
('				m.takesPlace(c.spot)\n			}\n','				m.takesPlace(c.spot)\n			}\n			m.hostHad = max(m.hostHad, m.atHostAs(k))\n'),
])
edit(K+'inbox.go',[
('func (b *inbox) atHost() uint64 { return b.hostHas }\n\n',''),
('	if i.copy != nil {\n		b.isHad(key)\n	}\n	b.answers(i, word, reason, now)\n','	if i.copy != nil {\n		b.isHad(key)\n	}\n	b.answers(i, word, reason, now)\n'),
])
t=open(K+'inbox_test.go').read()
i=t.index('func (w *mailWorld) hasShown('); j=t.index('func (w *mailWorld) keepsARecordOfEach(')
t=t[:i]+'''func (w *mailWorld) namesWhatTheHostHas() {
	least, most := uint64(0), uint64(0)
	for id := range w.had {
		if _, isOpen := w.open[id]; isOpen || w.ended[id] {
			least, most = max(least, w.shownAs[id]), max(most, w.shownAs[id], w.droppedAs[id])
		}
		if w.ended[id] {
			w.hadLeast, w.hadMost = max(w.hadLeast, w.shownAs[id]), max(w.hadMost, w.shownAs[id], w.droppedAs[id])
		}
	}
	if at := w.box.atHost(); at < max(least, w.hadLeast) || at > max(most, w.hadMost) {
		w.fails("at_host names %d, and the mailbox has shown what the host has as %d, at most as %d", at, max(least, w.hadLeast), max(most, w.hadMost))
	}
}

'''+t[j:]
open(K+'inbox_test.go','w').write(t)
t=open(K+'inbox_test.go').read()
t=t.replace('w.hasShown(c.MessageID, c.Seq)','w.shownAs[c.MessageID] = max(w.shownAs[c.MessageID], c.Seq)').replace('w.hasShown(c.id, c.Seq)','w.shownAs[c.id] = max(w.shownAs[c.id], c.Seq)')
t=t.replace('b.hostHas,','b.hostHad,').replace('k.wasHad','k.isHad').replace('places handled hostHas"','places handled hostHad"').replace('"state wasHad copies"','"state isHad copies"')
open(K+'inbox_test.go','w').write(t)
edit(K+'inbox_test.go',[
('	atHostLeast   uint64\n','	hadLeast      uint64\n	hadMost       uint64\n'),
('	w.atHostLeast, w.boxStore = 0, w.box.store\n','	w.hadLeast, w.hadMost, w.boxStore = 0, 0, w.box.store\n'),
('	w.hasSpoken, w.atHostLeast = false, 0\n','	w.hasSpoken, w.hadLeast, w.hadMost = false, 0, 0\n'),
('	w.had[i.key] = true\n	w.atHostLeast = max(w.atHostLeast, w.shownAs[i.key])\n','	w.had[i.key] = true\n'),
('w.droppedAs, w.atHostLeast)','w.droppedAs, w.hadLeast, w.hadMost)'),
])
t=open(K+'inbox_cases_test.go').read()
i=t.index('		"not now, and the message is hidden after a new connection"'); j=t.index('}, atHost: 1},',i)
t=t[:j]+'}, atHost: 0},'+t[j+len('}, atHost: 1},'):]
a='word: boxNotNow, after: nothing, atHost: 1}'; assert t.count(a)==1; t=t.replace(a,'word: boxNotNow, after: nothing, atHost: 0}')
t=t.rstrip('\n')+'''

func TestInbox_HB13_AMessageThatTheHostGaveBackDoesNotCount(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(3, 1, 2, 3))
	w.says(2, boxHandled)
	if at := w.b.atHost(); at != 3 {
		t.Fatalf("at_host names %d, want 3", at)
	}
	w.says(3, boxNotNow)
	if at := w.b.atHost(); at != 2 {
		t.Fatalf("at_host names %d after a \\"not now\\" to 3, want 2, the highest that the host has", at)
	}
	w.says(1, boxHandled)
	w.confirms()
	if at := w.b.atHost(); at != 2 {
		t.Fatalf("at_host names %d once 1 and 2 are confirmed, want 2", at)
	}
	w.after(5 * time.Second)
	if at := w.b.atHost(); at != 3 {
		t.Fatalf("at_host names %d once the host has 3 again, want 3", at)
	}
}
'''
open(K+'inbox_cases_test.go','w').write(t)
p=G+'v46/builds.py'; L=open(p).read().split('\n')
new={
"rec-9":"b('rec-9','HB13 | a message that the host never got counts at the host',(R,'if k.isHad && c.store == m.store','if c.store == m.store'))",
"rec-10":"b('rec-10','HB13 | a handled message of the mailbox before does not count at the host',(R,'if k.isHad && c.store == m.store','if k.isHad && k.state == messageIsWithHost && c.store == m.store'))",
"rec-17":"b('rec-17','13 | another mailbox keeps the places of the first',(R,'m.store, m.places, m.hostHad = store, nil, 0','m.store, m.hostHad = store, 0'))",
"rec-18":"b('rec-18','HB13 | the number at the host outlives its mailbox',(R,'m.store, m.places, m.hostHad = store, nil, 0','m.store, m.places = store, nil'))",
"rec-44":"b('rec-44','HB13 | a message counts at the host under a number that no page has shown',(R,'c.store == m.store && c.isShown {','c.store == m.store {'))",
"rec-46":"b('rec-46','HB13 | a message counts at the host under its lowest number alone',(R,'			highest = max(highest, c.Seq)\\n','			highest = k.numberIn(m.store)\\n'))\nb('rec-53','HB13 | a message that the host gave back counts',(R,'k.isHad && state >= messageIsWithHost','k.isHad'))\nb('rec-54','HB13 | a message that is forgotten no longer counts at the host',(R,'			m.hostHad = max(m.hostHad, m.atHostAs(k))\\n',''))",
}
for at,l in enumerate(L):
    for id,n in new.items():
        if l.startswith("b('"+id+"',"): L[at]=n; new[id]=None; break
assert not any(new.values()),new
open(p,'w').write('\n'.join(L))
