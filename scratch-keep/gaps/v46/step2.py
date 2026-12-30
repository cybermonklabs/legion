"""step2.py : at_host by the highest shown number, and the read after a recovery at once."""
K='/legion/scratch/tmp/infra9024-r12.Vz7asB/box/packages/envoy/nativeclient/'; G='/legion/scratch/tmp/core62/gaps/'
def edit(p,pairs):
    t=open(p).read()
    for a,b in pairs:
        assert t.count(a)==1,(p,t.count(a),a); t=t.replace(a,b)
    open(p,'w').write(t)
edit(K+'messages.go',[
('	heardWith uint64\n	isPassed  bool\n','	heardWith uint64\n	isPassed  bool\n	isShown   bool\n'),
('c.store == store && c.Seq == at.Seq }); i >= 0 {\n		k.copies[i] = heard\n','c.store == store && c.Seq == at.Seq }); i >= 0 {\n		heard.isShown = k.copies[i].isShown\n		k.copies[i] = heard\n'),
('''	m.isTold(id, m.store, at, read)
	if k := m.known[id]; k.wasHad && k.state >= messageIsWithHost {
		m.hostHas = max(m.hostHas, at.Seq)
	}
}

func (m *messages) isHad(id string) {
	m.known[id].wasHad = true
	m.hostHas = max(m.hostHas, m.numberOf(id))
}
''','''	m.isTold(id, m.store, at, read)
	k := m.known[id]
	k.copies[slices.IndexFunc(k.copies, func(c messageCopy) bool { return c.store == m.store && c.Seq == at.Seq })].isShown = true
	m.countsAtHost(k)
}

func (m *messages) isHad(id string) {
	k := m.known[id]
	k.wasHad = true
	m.countsAtHost(k)
}

func (m *messages) countsAtHost(k *message) {
	if !k.wasHad || k.state < messageIsWithHost {
		return
	}
	for _, c := range k.copies {
		if c.store == m.store && c.isShown {
			m.hostHas = max(m.hostHas, c.Seq)
		}
	}
}
'''),
])
edit(K+'inbox.go',[('''		b.sign, b.restUntil = sign, time.Time{}
		if b.read.number == 0 {
			b.read.at = b.read.until
		}
''','''		b.sign, b.restUntil = sign, time.Time{}
		b.read.number, b.read.tries, b.read.at = 0, 0, b.read.until
''')])
edit(K+'inbox_test.go',[
('			fmt.Fprint(&s, c.store, c.Seq, c.isPassed, c.heardWith < b.read.number)\n','			fmt.Fprint(&s, c.store, c.Seq, c.isPassed, c.isShown, c.heardWith < b.read.number)\n'),
('{messageCopy{}, "spot store heardWith isPassed"}','{messageCopy{}, "spot store heardWith isPassed isShown"}'),
])
edit(K+'inbox_cases_test.go',[('''	number := w.b.read.number
	w.b.opens(w.b.sign+1, w.b.first)
	if _, err := w.b.paged(number, &native.SessionCallAnswer[native.SessionMailPage]{Result: &p}, w.now); err != nil {
		w.t.Fatal(err)
	}
''','''	number := w.b.read.number
	w.b.shuts()
	if _, err := w.b.paged(number, &native.SessionCallAnswer[native.SessionMailPage]{Result: &p}, w.now); err != nil {
		w.t.Fatal(err)
	}
	w.b.opens(w.b.sign+1, w.b.first)
''')])
t=open(G+'v46/builds.py').read()
a="json.dump(B,open(G+'v46/builds.json','w'),indent=1)"; assert t.count(a)==1
t=t.replace("b('rec-9','HB13 | a message that the host never got counts at the host',(R,'k.wasHad && k.state >= messageIsWithHost','k.state >= messageIsWithHost'))","b('rec-9','HB13 | a message that the host never got counts at the host',(R,'!k.wasHad || k.state < messageIsWithHost','k.state < messageIsWithHost'))")
t=t.replace("(R,'k.wasHad && k.state >= messageIsWithHost','k.wasHad && k.state == messageIsWithHost'))","(R,'!k.wasHad || k.state < messageIsWithHost','!k.wasHad || k.state != messageIsWithHost'))")
t=t.replace(a,'''b('rec-44','HB13 | a message counts at the host under a number that no page has shown',(R,'c.store == m.store && c.isShown {','c.store == m.store {'))
b('rec-45','HB13 | a live copy that is dropped counts at the host',(M,'		m.isTold(c.id, m.store, c.spot, read)\\n','		m.shows(c.id, c.spot, read)\\n'))
b('rec-46','HB13 | a message counts at the host under its lowest number alone',(R,'			m.hostHas = max(m.hostHas, c.Seq)\\n','			m.hostHas = max(m.hostHas, m.numberOf2(k))\\n'),(R,'func (m *messages) countsAtHost(','func (m *messages) numberOf2(k *message) uint64 { return k.numberIn(m.store) }\\n\\nfunc (m *messages) countsAtHost('))
b('rec-47','3 | the read after a recovery waits for one that nobody answered',(I,'		b.read.number, b.read.tries, b.read.at = 0, 0, b.read.until\\n','		if b.read.number == 0 {\\n			b.read.at = b.read.until\\n		}\\n'))
b('rec-48','3 | the read after a recovery ignores a named wait',(I,'b.read.number, b.read.tries, b.read.at = 0, 0, b.read.until','b.read.number, b.read.tries, b.read.at = 0, 0, time.Time{}'))
'''+a)
open(G+'v46/builds.py','w').write(t)
