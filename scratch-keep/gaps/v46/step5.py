"""step5.py : a "not now" takes nothing from at_host."""
K='/legion/scratch/tmp/infra9024-r12.Vz7asB/box/packages/envoy/nativeclient/'; G='/legion/scratch/tmp/core62/gaps/'
def edit(p,pairs):
    t=open(p).read()
    for a,b in pairs:
        assert t.count(a)==1,(p,t.count(a),a); t=t.replace(a,b)
    open(p,'w').write(t)
edit(K+'messages.go',[
('''func (m *messages) becomes(id string, state messageState) {
	k := m.known[id]
	k.state, k.isHad = state, k.isHad && state >= messageIsWithHost
}
''','func (m *messages) becomes(id string, state messageState) { m.known[id].state = state }\n'),
('''		if k.state == messageIsHandled {
			for _, c := range k.copies {
				m.takesPlace(c.spot)
			}
			m.hostHad = max(m.hostHad, m.atHostAs(k))
		}
''','''		if k.state == messageIsHandled {
			for _, c := range k.copies {
				m.takesPlace(c.spot)
			}
		}
		m.hostHad = max(m.hostHad, m.atHostAs(k))
'''),
])
t=open(K+'inbox_test.go').read()
i=t.index('func (w *mailWorld) namesWhatTheHostHas('); j=t.index('func (w *mailWorld) keepsARecordOfEach(')
t=t[:i]+'''func (w *mailWorld) namesWhatTheHostHas() {
	most := w.hadLeast
	for id := range w.had {
		if _, isOpen := w.open[id]; isOpen || w.ended[id] {
			w.hadLeast = max(w.hadLeast, w.shownAs[id])
		}
		most = max(most, w.shownAs[id], w.droppedAs[id])
	}
	if at := w.box.atHost(); at < w.hadLeast || at > most {
		w.fails("at_host names %d, and the mailbox has shown what the host has as %d, at most as %d", at, w.hadLeast, most)
	}
}

'''+t[j:]
open(K+'inbox_test.go','w').write(t)
edit(K+'inbox_test.go',[
('	hadMost       uint64\n',''),
('	w.hadLeast, w.hadMost, w.boxStore = 0, 0, w.box.store\n','	w.hadLeast, w.boxStore = 0, w.box.store\n'),
('	w.hasSpoken, w.hadLeast, w.hadMost = false, 0, 0\n','	w.hasSpoken, w.hadLeast = false, 0\n'),
('	w.had[i.key] = true\n','	w.had[i.key], w.hadLeast = true, max(w.hadLeast, w.shownAs[i.key])\n'),
('w.droppedAs, w.hadLeast, w.hadMost)','w.droppedAs, w.hadLeast)'),
])
p=K+'inbox_cases_test.go'; t=open(p).read()
i=t.index('func TestInbox_HB13_AMessageThatTheHostGaveBackDoesNotCount('); j=t.index('\n}\n',i)+3
t=t[:i]+'''func TestInbox_HB13_AMessageThatTheHostPutsOffStillCounts(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(3, 1, 2, 3))
	for pause := range 5 {
		w.says(3, boxNotNow)
		if at := w.b.atHost(); at != 3 {
			t.Fatalf("at_host names %d in pause %d, want 3, which waits for the host", at, pause+1)
		}
		w.after(5 * time.Second)
	}
	w.says(3, boxNotNow)
	w.reconnect()
	if at := w.b.atHost(); at != 3 {
		t.Fatalf("at_host names %d on a new connection, want 3", at)
	}
}
'''+t[j:]
t=t.replace('func TestInbox_HB13_AMessageThatTheHostGaveBackBelowAnOpenOneChangesNothing(','func TestInbox_HB13_AMessageThatIsPutOffBelowAnOpenOneChangesNothing(')
i=t.index('		"not now, and the message is hidden after a new connection"'); j=t.index('}, atHost: 0},',i)
t=t[:j]+'}, atHost: 1},'+t[j+len('}, atHost: 0},'):]
a='word: boxNotNow, after: nothing, atHost: 0}'; assert t.count(a)==1; t=t.replace(a,'word: boxNotNow, after: nothing, atHost: 1}')
open(p,'w').write(t)
p=G+'v46/builds.py'; L=open(p).read().split('\n')
new={
"rec-53":"b('rec-53','HB13 | a \"not now\" takes the number at the host back',(R,'{ m.known[id].state = state }','{\\n	k := m.known[id]\\n	k.state, k.isHad = state, k.isHad && state >= messageIsWithHost\\n}'))",
"rec-54":"b('rec-54','HB13 | a message that is forgotten no longer counts at the host',(R,'		m.hostHad = max(m.hostHad, m.atHostAs(k))\\n',''))",
}
for at,l in enumerate(L):
    for id,n in new.items():
        if l.startswith("b('"+id+"',"): L[at]=n; new[id]=None; break
assert not any(new.values()),new
open(p,'w').write('\n'.join(L))
