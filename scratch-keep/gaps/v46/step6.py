"""step6.py : both causes of the review, and the record without the row's states. The library alone."""
K='/legion/scratch/tmp/infra9024-r12.Vz7asB/box/packages/envoy/nativeclient/'
def edit(p,pairs):
    t=open(K+p).read()
    for a,b in pairs:
        assert t.count(a)==1,(p,t.count(a),a); t=t.replace(a,b)
    open(K+p,'w').write(t)
edit('messages.go',[
('''type messageState int

const (
	messageHeardOf messageState = iota
	messageWaits
	messageIsWithHost
	messageIsRefusing
	messageIsRefused
	messageIsHandled
)

func (s messageState) hasEnded() bool { return s == messageIsRefused || s == messageIsHandled }
''','''type messageEnd int

const (
	endNone messageEnd = iota
	endRefused
	endHandled
)
'''),
('	state  messageState\n','	end    messageEnd\n'),
('''func (m *messages) isNew(id string) bool {
	k := m.known[id]
	return k == nil || k.state == messageHeardOf
}

func (m *messages) becomes(id string, state messageState) { m.known[id].state = state }
''','''func (m *messages) isNew(id string, isHeld func(string) bool) bool {
	k := m.known[id]
	return (k == nil || k.end == endNone) && !isHeld(id)
}
'''),
('		heard.isShown = k.copies[i].isShown\n		k.copies[i] = heard\n','		if k.copies[i].isShown {\n			heard.spot, heard.isShown = k.copies[i].spot, true\n		}\n		k.copies[i] = heard\n'),
('	m.isTold(id, m.store, at, read).isShown = true\n','	c := m.isTold(id, m.store, at, read)\n	c.spot, c.isShown = at, true\n'),
('''func (m *messages) passes(through, read uint64) {
	for _, k := range m.known {
		if k.state != messageHeardOf {
''','''func (m *messages) passes(through, read uint64, isHeld func(string) bool) {
	for id, k := range m.known {
		if !m.isNew(id, isHeld) {
'''),
('''	for _, k := range m.known {
		if k.state.hasEnded() {
			continue
		}
		if seq := k.numberIn(m.store); seq != 0 && (lowest''','''	for _, k := range m.known {
		if k.end != endNone {
			continue
		}
		if seq := k.numberIn(m.store); seq != 0 && (lowest'''),
('''func (m *messages) isOwedARead(number uint64) bool {
	for _, k := range m.known {
		if k.state != messageHeardOf {
			continue
		}
		if seq := k.numberIn(m.store); seq != 0 && seq <= number {
			return true
		}
	}
	return false
}
''','''func (m *messages) isOwedARead(number uint64, isHeld func(string) bool) bool {
	for id, k := range m.known {
		if seq := k.numberIn(m.store); seq != 0 && seq <= number && m.isNew(id, isHeld) {
			return true
		}
	}
	return false
}

func (m *messages) highestHeardOf(isHeld func(string) bool) (highest uint64) {
	for id, k := range m.known {
		for _, c := range k.copies {
			if c.store == m.store && !c.isPassed && c.Seq > highest && m.isNew(id, isHeld) {
				highest = c.Seq
			}
		}
	}
	return highest
}
'''),
('''		if !k.state.hasEnded() {
			continue
		}
		for _, c := range k.copies {
			if c.store == m.store && at.Seq''','''		if k.end == endNone {
			continue
		}
		for _, c := range k.copies {
			if c.isShown && c.store == m.store && at.Seq'''),
('		if k.state.hasEnded() && slices.ContainsFunc(k.copies, func(c messageCopy) bool { return c.store == m.store && c.spot == at }) {\n','		if k.end != endNone && slices.ContainsFunc(k.copies, func(c messageCopy) bool { return c.isShown && c.store == m.store && c.spot == at }) {\n'),
('''func (m *messages) isHandled(id string) {
	k := m.known[id]
	k.state = messageIsHandled
	for _, c := range k.copies {
		if h''','''func (m *messages) isRefused(id string) { m.known[id].end = endRefused }

func (m *messages) isHandled(id string) {
	k := m.known[id]
	k.end = endHandled
	for _, c := range k.copies {
		if !c.isShown {
			continue
		}
		if h'''),
('''func (m *messages) forgets(answered uint64) {
	maps.DeleteFunc(m.known, func(_ string, k *message) bool {
		if k.state != messageHeardOf && k.state != messageIsHandled ||
			slices''','''func (m *messages) forgets(answered uint64, isHeld func(string) bool) {
	maps.DeleteFunc(m.known, func(id string, k *message) bool {
		if k.end != endHandled && !m.isNew(id, isHeld) ||
			slices'''),
('''		if k.state == messageIsHandled {
			for _, c := range k.copies {
				m.takesPlace(c.spot)
			}
		}
''','''		for _, c := range k.copies {
			if k.end == endHandled && c.isShown {
				m.takesPlace(c.spot)
			}
		}
'''),
])
edit('mailbox.go',[
('func (m *mailbox) arrives(c liveCopy, first listNumber, free bool, read uint64) fate {\n','func (m *mailbox) arrives(c liveCopy, first listNumber, free bool, read uint64, isHeld func(string) bool) fate {\n'),
('		if !c.isGap {\n			m.isTold(c.id, c.store,','		if !c.isGap && c.id != "" {\n			m.isTold(c.id, c.store,'),
('		isNew := m.isNew(c.id)\n','		isNew := m.isNew(c.id, isHeld)\n'),
('	if !c.isGap && c.Seq > m.answered.Seq {\n','	if !c.isGap && c.id != "" && c.Seq > m.answered.Seq {\n'),
('func (m *mailbox) page(p native.SessionMailPage, after *uint64, until time.Time, read uint64) (fresh','func (m *mailbox) page(p native.SessionMailPage, after *uint64, until time.Time, read uint64, isHeld func(string) bool) (fresh'),
('	m.moved(p.MailboxID)\n	m.log','	hasMoved := m.moved(p.MailboxID, isHeld)\n	m.log'),
('		m.passes(through.Seq, read)\n','		m.passes(through.Seq, read, isHeld)\n'),
('m.isNew(c.MessageID) &&','m.isNew(c.MessageID, isHeld) &&'),
('	if m.reach <= m.number.Seq || !m.rests() {\n','	if m.reach <= m.number.Seq || !m.rests() && !hasMoved {\n'),
('	if at.Seq > m.answered.Seq {\n		m.answered = at\n	}\n}','	m.answered = at\n}'),
])
t=open(K+'mailbox.go').read()
i=t.index('func (m *mailbox) moved('); j=t.index('\n}\n',i); print(t[i:j])
f=t[i:j].replace('moved(store string) bool','moved(store string, isHeld func(string) bool) bool').replace('m.answered, m.stands, m.reach, m.sentMost = spot{}, spot{}, 0, 0','m.answered, m.stands, m.reach, m.sentMost = spot{}, spot{}, m.highestHeardOf(isHeld), 0')
assert f!=t[i:j] and f.count('isHeld')==2,f
open(K+'mailbox.go','w').write(t[:i]+f+t[j:])
edit('inbox.go',[
('	saved bool\n}','}'),
('	if b.arrives(c, b.first, free, b.calls) == nextInLine {\n','	if b.arrives(c, b.first, free, b.calls, b.isHeld) == nextInLine {\n'),
('b.isOwedARead(b.number.Seq)','b.isOwedARead(b.number.Seq, b.isHeld)'),
('	b.becomes(item.key, messageWaits)\n',''),
('	b.becomes(i.key, messageIsRefusing)\n',''),
('''		if i.copy != nil {
			b.becomes(i.key, messageIsWithHost)
		}
''',''),
('		b.becomes(i.key, messageWaits)\n		seq := b.numberOf(i.key)\n		if seq == 0 {\n			b.becomes(i.key, messageHeardOf)\n','		seq := b.numberOf(i.key)\n		if seq == 0 {\n'),
('''	b.items = slices.DeleteFunc(b.items, func(i *boxItem) bool {
		if i.state != open && i.copy != nil {
			b.becomes(i.key, messageHeardOf)
		}
		return i.state != open
	})
''','	b.items = slices.DeleteFunc(b.items, func(i *boxItem) bool { return i.state != open })\n'),
('		delete(b.refusals, id)\n		b.becomes(id, messageIsRefused)\n','		delete(b.refusals, id)\n		b.isRefused(id)\n'),
('	if word == boxNotNow && !i.saved {\n','	if word == boxNotNow && !b.isSaved(i) {\n'),
('		if !i.saved {\n','		if !b.isSaved(i) {\n'),
('''	for _, i := range b.items {
		i.saved = i.saved || i.key == gapKey(id.GapID)
	}
	b.items = slices.DeleteFunc(b.items, func(i *boxItem) bool { return i.saved && i.state != open })
''','	b.items = slices.DeleteFunc(b.items, func(i *boxItem) bool { return b.isSaved(i) && i.state != open })\n'),
('i.gap.Session == b.session && !i.saved })','i.gap.Session == b.session && !b.isSaved(i) })'),
('b.page(*a.Result, b.readAfter, b.waitUntil(a.Result.RetryAfterMs, now), number)','b.page(*a.Result, b.readAfter, b.waitUntil(a.Result.RetryAfterMs, now), number, b.isHeld)'),
('		b.forgets(b.answered.Seq)\n','		b.forgets(b.answered.Seq, b.isHeld)\n'),
('	if !b.moved(store) {\n','	if !b.moved(store, b.isHeld) {\n'),
('func (b *inbox) call(c *boxCall,','''func (b *inbox) isHeld(id string) bool {
	return b.refusals[id] != nil || slices.ContainsFunc(b.items, func(i *boxItem) bool { return i.copy != nil && i.key == id })
}

func (b *inbox) isSaved(i *boxItem) bool { return i.gap != nil && b.knownGaps[i.gap.GapID] }

func (b *inbox) call(c *boxCall,'''),
])
