"""step3.py : the host's word can come before its call returns; the search plays it and holds at_host against the rule."""
K='/legion/scratch/tmp/infra9024-r12.Vz7asB/box/packages/envoy/nativeclient/'; G='/legion/scratch/tmp/core62/gaps/'
def edit(p,pairs):
    t=open(p).read()
    for a,b in pairs:
        assert t.count(a)==1,(p,t.count(a),a); t=t.replace(a,b)
    open(p,'w').write(t)
edit(K+'inbox.go',[
('''	i := b.handing
	if i == nil || i.key != key || i.given != given {
		return
	}
	if !failed && i.copy != nil {
		b.isHad(i.key)
	}
	b.handing = nil
	if failed {
		b.said(key, given, boxNotNow, native.SessionRefuseReason{}, now)
	}
}
''','''	if b.handing == nil || b.handing.key != key || b.handing.given != given {
		return
	}
	b.handing = nil
	switch i := b.openItem(key, given); {
	case i == nil:
	case failed:
		b.answers(i, boxNotNow, native.SessionRefuseReason{}, now)
	case i.copy != nil:
		b.isHad(key)
	}
}

func (b *inbox) openItem(key string, given uint64) *boxItem {
	at := slices.IndexFunc(b.items, func(i *boxItem) bool { return i.key == key && i.state == open && i.given == given })
	if at < 0 {
		return nil
	}
	return b.items[at]
}
'''),
('''	at := slices.IndexFunc(b.items, func(i *boxItem) bool { return i.key == key })
	if at < 0 || b.items[at].state != open || b.items[at].given != given {
		return
	}
	i := b.items[at]
	if word == boxNever''','''	i := b.openItem(key, given)
	if i == nil {
		return
	}
	if i.copy != nil {
		b.isHad(key)
	}
	b.answers(i, word, reason, now)
}

func (b *inbox) answers(i *boxItem, word boxWord, reason native.SessionRefuseReason, now time.Time) {
	if word == boxNever'''),
('	b.items = slices.Delete(b.items, at, at+1)\n	switch {\n','	b.items = slices.DeleteFunc(b.items, func(old *boxItem) bool { return old == i })\n	switch {\n'),
])
edit(K+'inbox_test.go',[
('unread: map[string]bool{}, savedOnce: map[string]bool{}, ','unread: map[string]bool{}, savedOnce: map[string]bool{}, had: map[string]bool{}, shownAs: map[string]uint64{}, droppedAs: map[string]uint64{}, '),
('	defer w.waitsForNothingLost()\n','	defer func() {\n		w.waitsForNothingLost()\n		w.changesStore()\n		w.namesWhatTheHostHas()\n		w.keepsARecordOfEach()\n	}()\n'),
('	handing       []boxGive\n','	handing       []boxGive\n	hasSpoken     bool\n	had           map[string]bool\n	shownAs       map[string]uint64\n	droppedAs     map[string]uint64\n	atHostLeast   uint64\n'),
('	w.order, w.handing, w.answerGap, w.toldHandled, w.answeredBeat = nil, nil, nil, nil, nil\n','	w.order, w.handing, w.answerGap, w.toldHandled, w.answeredBeat = nil, nil, nil, nil, nil\n	w.hasSpoken, w.atHostLeast = false, 0\n	clear(w.had)\n	clear(w.shownAs)\n	clear(w.droppedAs)\n'),
('''		if event == "the host call succeeds" {
			w.gives(g)
		}
		needsPage := w.needsPage(g.key)
		w.box.gave(g.key, g.given, event == "the host call fails", w.now)
		if event == "the host call fails" {
			w.isPutOff(g.key, needsPage)
		}
''','''		failed, hasSpoken := event == "the host call fails", w.hasSpoken
		w.hasSpoken = false
		if !failed && !hasSpoken {
			w.gives(g)
		}
		needsPage := w.needsPage(g.key)
		w.box.gave(g.key, g.given, failed, w.now)
		if failed && !hasSpoken {
			w.isPutOff(g.key, needsPage)
		}
'''),
('''	case "the rights grow", "the rights shrink":
''','''	case "the host handles it before its call returns", "the host puts it off before its call returns", "the host refuses it before its call returns":
		if len(w.handing) == 0 || w.hasSpoken {
			return false
		}
		w.gives(w.handing[0])
		w.hasSpoken = true
		w.speaks(w.handing[0].key, map[string]boxWord{
			"the host handles it before its call returns":  boxHandled,
			"the host puts it off before its call returns": boxNotNow,
			"the host refuses it before its call returns":  boxNever,
		}[event])
	case "the rights grow", "the rights shrink":
'''),
('	"the host call succeeds", "the host call fails", "the rights grow",','	"the host call succeeds", "the host call fails",\n	"the host handles it before its call returns", "the host puts it off before its call returns", "the host refuses it before its call returns",\n	"the rights grow",'),
('''	given := w.open[key]
	delete(w.open, key)
''','''	w.speaks(key, word)
	w.pump()
	w.meets(event)
	return true
}

func (w *mailWorld) speaks(key string, word boxWord) {
	given := w.open[key]
	delete(w.open, key)
'''),
('''	if putOff {
		w.isPutOff(key, needsPage)
	}
	w.pump()
	w.meets(event)
	return true
}
''','''	if putOff {
		w.isPutOff(key, needsPage)
	}
}

func (w *mailWorld) hasShown(id string, seq uint64) {
	w.shownAs[id] = max(w.shownAs[id], seq)
	if _, isOpen := w.open[id]; isOpen || w.had[id] && w.ended[id] {
		w.atHostLeast = max(w.atHostLeast, seq)
	}
}

func (w *mailWorld) namesWhatTheHostHas() {
	most := uint64(0)
	for id := range w.had {
		most = max(most, w.shownAs[id], w.droppedAs[id])
	}
	if at := w.box.atHost(); at < w.atHostLeast || at > most {
		w.fails("at_host names %d, and the mailbox has shown what the host has as %d, at most as %d", at, w.atHostLeast, most)
	}
}

func (w *mailWorld) keepsARecordOfEach() {
	for _, i := range w.box.items {
		if k := w.box.known[i.key]; i.copy != nil && (k == nil || k.state != messageWaits && k.state != messageIsWithHost) {
			w.fails("%s stands in the row, and its record is %+v", i.key, k)
		}
	}
	for id := range w.box.refusals {
		if k := w.box.known[id]; k == nil || k.state != messageIsRefusing {
			w.fails("the refusal of %s has no answer, and its record is %+v", id, k)
		}
	}
}
'''),
('''	if i.copy == nil {
		return
	}
	for _, c := range w.stored {
		seenID''','''	if i.copy == nil {
		return
	}
	w.had[i.key] = true
	w.atHostLeast = max(w.atHostLeast, w.shownAs[i.key])
	for _, c := range w.stored {
		seenID'''),
('''	for _, c := range p.Copies {
		delete(w.words, c.Seq)
		w.told[c.Seq] = true
	}
''','''	for _, c := range p.Copies {
		delete(w.words, c.Seq)
		w.told[c.Seq] = true
		w.hasShown(c.MessageID, c.Seq)
	}
'''),
('''		for _, c := range p.Copies {
			if p.MailboxID == b.store {
				w.hearsOf(c.MessageID, c.Seq)
			}
		}
''','''		for _, c := range p.Copies {
			if p.MailboxID == b.store {
				w.hearsOf(c.MessageID, c.Seq)
				w.droppedAs[c.MessageID] = max(w.droppedAs[c.MessageID], c.Seq)
			}
		}
'''),
('''				w.past, w.told[c.Seq] = c.Seq, true
''','''				w.past, w.told[c.Seq] = c.Seq, true
				w.hasShown(c.id, c.Seq)
'''),
('''				if w.box.number.Seq == c.Seq {
					w.past = max(w.past, c.Seq)
				}
''','''				if w.box.number.Seq == c.Seq {
					w.past = max(w.past, c.Seq)
					w.hasShown(c.id, c.Seq)
				}
'''),
('''		w.shut, w.readBy = false, time.Time{}
		w.sign++
''','''		w.shut, w.readBy = false, time.Time{}
		w.sign++
		if w.mail != nil {
			w.earlier, w.mail = w.mail, nil
		}
'''),
('	v.given, v.needPage, v.shown, v.answeredAt = ','	v.had, v.shownAs, v.droppedAs = maps.Clone(v.had), maps.Clone(v.shownAs), maps.Clone(v.droppedAs)\n	v.given, v.needPage, v.shown, v.answeredAt = '),
('	fmt.Fprint(&s, w.store, w.log, b.log, w.rights, w.dialling, w.handing, ','	fmt.Fprint(&s, w.hasSpoken, w.had, w.shownAs, w.droppedAs, w.atHostLeast)\n	fmt.Fprint(&s, w.store, w.log, b.log, w.rights, w.dialling, w.handing, '),
('	w.boxStore = w.box.store\n}\n','	clear(w.shownAs)\n	clear(w.droppedAs)\n	w.atHostLeast, w.boxStore = 0, w.box.store\n}\n'),
])
t=open(G+'v46/builds.py').read()
a="json.dump(B,open(G+'v46/builds.json','w'),indent=1)"; assert t.count(a)==1
t=t.replace(a,'''b('rec-49','HB13 | a call that returns after the word asks a record that may be gone',(I,'	case i == nil:\\n	case failed:\\n','	case i == nil && !failed:\\n		b.isHad(key)\\n	case i == nil:\\n	case failed:\\n'))
b('rec-50','HB13 | a word before the call returns proves nothing',(I,'	if i.copy != nil {\\n		b.isHad(key)\\n	}\\n	b.answers(i, word, reason, now)\\n','	b.answers(i, word, reason, now)\\n'))
b('rec-51','HB13 | a call that fails counts at the host',(I,'	case failed:\\n		b.answers(','	case failed:\\n		if i.copy != nil {\\n			b.isHad(key)\\n		}\\n		b.answers('))
'''+a)
open(G+'v46/builds.py','w').write(t)
