"""step7.py : the cases of the review, and what the search has to see."""
K='/legion/scratch/tmp/infra9024-r12.Vz7asB/box/packages/envoy/nativeclient/'
def edit(p,pairs):
    t=open(K+p).read()
    for a,b,*n in pairs:
        n=n[0] if n else 1
        assert t.count(a)==n,(p,t.count(a),a); t=t.replace(a,b)
    open(K+p,'w').write(t)
edit('inbox_cases_test.go',[('boxBeat{at: w.b.beatAt.Add(time.Second), store: storeTwo, confirms: true}','boxBeat{store: storeTwo, confirms: true}')])
t=open(K+'inbox_cases_test.go').read().rstrip('\n')+'''

func TestInbox_RC8_HandledNamesTheCopyThatTheHostWasGiven(t *testing.T) {
	t.Parallel()
	for name, comes := range map[string]liveCopy{
		"a later copy that is dropped":       {seenCopy: seenCopy{spotOf(6), nameOf(1)}, store: storeOne, before: 5},
		"the same copy without its log place": {seenCopy: seenCopy{spot{Seq: 1}, nameOf(1)}, store: storeOne},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			w.page(pageOf(1, 1))
			w.b.live(comes, native.SessionMailCopy{}, w.now)
			w.pump()
			w.says(1, boxHandled)
			if h := w.receipt.Handled; h == nil || h.MessageID != nameOf(1) || h.LogSeq != 100 {
				t.Fatalf("the receipt names %+v as handled, want copy 1 at log place 100", h)
			}
		})
	}
}

func TestInbox_RD14_ADroppedPageRaisesNoPlace(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(3, 1, 3))
	w.says(1, boxHandled)
	w.confirms()
	w.reconnect()
	w.getsDropped(pageWith(storeOne, 3, numbered(2, nameOf(1)), numbered(3, nameOf(3))))
	w.namesNoPlaceFrom(2)
	w.page(pageWith(storeOne, 3, numbered(2, nameOf(1)), numbered(3, nameOf(3))))
	w.receiptNames(map[string]spot{me: spotOf(2)})
}

func TestInbox_HB13_ADroppedCopyInANewMailboxDoesNotCount(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(1, 1))
	w.beats(boxBeat{store: storeTwo})
	w.pump()
	w.livesAs(6, 7, nameOf(1), storeTwo)
	if at := w.b.atHost(); at != 0 {
		t.Fatalf("at_host names %d before a page of the new mailbox, want none", at)
	}
	w.page(pageWith(storeTwo, 7, numbered(7, nameOf(1))))
	if at := w.b.atHost(); at != 7 {
		t.Fatalf("at_host names %d after the page that shows 7, want 7", at)
	}
}

func (w *inboxCase) getsDamaged(seq uint64) {
	w.b.live(liveCopy{seenCopy: seenCopy{spot: spot{Seq: seq}}, store: w.b.store}, native.SessionMailCopy{}, w.now)
	w.pump()
}

func TestInbox_LV9_ADamagedLiveCopyLeavesThePageOfTheReadThatIsOut(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(1, 1))
	w.reconnect()
	w.calls = nil
	w.getsDamaged(2)
	w.page(pageOf(2, 1, 2))
	w.sees("", "copy 1; copy 2")
}

func TestInbox_LV9_AStreamOfDamagedLiveCopiesKeepsNoMessageFromTheHost(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(1, 1))
	w.reconnect()
	for seq := uint64(2); seq <= 11; seq++ {
		w.now = w.now.Add(time.Second)
		w.getsDamaged(seq)
		if w.b.read.number == 0 {
			t.Fatalf("no read goes for the damaged copy %d", seq)
		}
		first := w.mail.After[me] + 1
		var copies []uint64
		for n := first; n <= seq; n++ {
			copies = append(copies, n)
		}
		w.page(pageOf(seq, copies...))
		if len(w.heard) != int(seq) {
			t.Fatalf("the host heard %q, want each of the %d copies", w.heard, seq)
		}
	}
}

func TestInbox_RC15_AMessageStaysKnownWhileTheServiceStandsBelowIt(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	p := pageOf(3, 2, 3)
	p.More = true
	w.page(p)
	w.says(2, boxHandled)
	w.confirms()
	w.says(3, boxHandled)
	w.receiptStandsAt(spotOf(1))
	w.page(pageOf(4))
	w.reconnect()
	w.page(pageOf(4, 2, 3))
	w.hears("copy 2; copy 3")
}

func TestInbox_RI2_ALateCopyAboveALowerAnswerIsReadAndHoldsThePlace(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(3))
	w.confirms()
	w.live(3, 4)
	w.says(4, boxHandled)
	w.receiptStandsAt(spotOf(1))
	w.calls, w.receipt = nil, nil
	w.live(1, 2)
	w.sees("mail after=map[] reach=4", "copy 4")
	w.after(time.Minute)
	w.namesNoPlaceFrom(2)
	w.page(pageOf(4, 2, 4))
	w.hears("copy 4; copy 2")
}
'''
open(K+'inbox_cases_test.go','w').write(t)

t=open(K+'inbox_test.go').read()
i=t.index('func (w *mailWorld) counts('); j=t.index('func (w *mailWorld) forgets(')
t=t[:i]+'''func (w *mailWorld) counts(place uint64) {
	if w.low != 0 && w.low <= place {
		place = w.placeBelow(w.low)
	}
	w.stood = min(place, w.ownPlace())
	for id, at := range w.answeredAt {
		w.answeredAt[id] = min(at, place)
	}
	for _, c := range w.stored {
		if id := w.id(c.seq); c.seq <= place && w.isEnded(c.seq) {
			w.answeredAt[id] = max(w.answeredAt[id], c.seq)
		}
	}
	w.forgets()
}

func (w *mailWorld) holds(seq uint64) bool {
	return w.told[seq] && !(w.ended[w.id(seq)] && w.isEnded(seq))
}

func (w *mailWorld) ownPlace() uint64 {
	for _, c := range w.stored {
		if c.seq <= w.past && w.holds(c.seq) {
			return w.placeBelow(c.seq)
		}
	}
	return w.past
}

func (w *mailWorld) isPlace(seq uint64) bool {
	isShown, isHere := w.here[seq]
	return w.pageEnds[seq] || isHere && !w.holds(seq) && (isShown && w.handled[w.id(seq)] || w.refused[w.id(seq)])
}

func (w *mailWorld) placeBelow(seq uint64) uint64 {
	for at := seq; at > 1; at-- {
		if w.isPlace(at - 1) {
			return at - 1
		}
	}
	return 0
}

func (w *mailWorld) hasShown(id string, seq uint64) {
	w.shownAs[id] = max(w.shownAs[id], seq)
	w.here[seq], w.counted[seq] = true, true
	delete(w.pageEnds, seq)
}

'''+t[j:]
open(K+'inbox_test.go','w').write(t)
edit('inbox_test.go',[
('	hadLeast      uint64\n','	hadLeast      uint64\n	here          map[uint64]bool\n	pageEnds      map[uint64]bool\n	counted       map[uint64]bool\n'),
('had: map[string]bool{}, ','had: map[string]bool{}, here: map[uint64]bool{}, pageEnds: map[uint64]bool{}, counted: map[uint64]bool{}, '),
('	clear(w.had)\n','	clear(w.had)\n	clear(w.here)\n	clear(w.pageEnds)\n	clear(w.counted)\n'),
('	w.hadLeast, w.boxStore = 0, w.box.store\n','	clear(w.here)\n	clear(w.pageEnds)\n	w.hadLeast, w.boxStore = 0, w.box.store\n'),
('	v.had, v.shownAs,','	v.here, v.pageEnds, v.counted = maps.Clone(v.here), maps.Clone(v.pageEnds), maps.Clone(v.counted)\n	v.had, v.shownAs,'),
('	fmt.Fprint(&s, w.hasSpoken, w.had,','	fmt.Fprint(&s, w.here, w.pageEnds, w.counted)\n	fmt.Fprint(&s, w.hasSpoken, w.had,'),
('w.shownAs[c.MessageID] = max(w.shownAs[c.MessageID], c.Seq)','w.hasShown(c.MessageID, c.Seq)'),
('w.shownAs[c.id] = max(w.shownAs[c.id], c.Seq)','w.hasShown(c.id, c.Seq)',2),
('	w.told[seq] = true\n	if seq > w.stood','	w.told[seq] = true\n	delete(w.pageEnds, seq)\n	if _, isHere := w.here[seq]; !isHere {\n		w.here[seq] = false\n	}\n	if seq > w.stood'),
('''		return c.seq <= seq && w.told[c.seq] && !(w.ended[w.id(c.seq)] && w.isEnded(c.seq))
''','''		return c.seq <= seq && w.holds(c.seq)
'''),
('	w.stood = min(w.stood, low-1)\n','	if low <= w.stood {\n		w.stood = w.placeBelow(low)\n	}\n'),
('''		maps.DeleteFunc(w.ended, func(id string, _ bool) bool { return w.answeredAt[id] >= w.heard[id] })
''','''		maps.DeleteFunc(w.ended, func(id string, _ bool) bool {
			if w.answeredAt[id] < w.heard[id] {
				return false
			}
			maps.DeleteFunc(w.told, func(seq uint64, _ bool) bool { return w.id(seq) == id })
			return true
		})
'''),
('''	if h := r.Handled; h != nil && !w.handled[h.MessageID] {
		w.fails("a receipt names %s as handled by the host", h.MessageID)
	}
''','''	if h := r.Handled; h != nil && (!w.handled[h.MessageID] || !w.counted[h.LogSeq/100] || w.id(h.LogSeq/100) != h.MessageID) {
		w.fails("a receipt names %s at log place %d as handled by the host", h.MessageID, h.LogSeq)
	}
	if at.Seq != 0 && at.Seq != w.past && !w.isPlace(at.Seq) {
		w.fails("a receipt names %d, where neither a page ends nor the library has finished a copy", at.Seq)
	}
'''),
('''		r := w.oldReceipt
		w.oldReceipt = nil
''','''		r := w.oldReceipt
		w.oldReceipt = nil
		if r.store != w.store {
			w.box.receipted(r.number, &native.SessionCallAnswer[native.SessionPlaces]{Refusal: &native.SessionCallRefusal{
				Code: native.SessionCallRefusalOtherMailbox, MailboxID: w.store,
			}}, w.now)
			if w.receipt != nil && w.receipt.number == r.number {
				w.receipt = nil
			}
			break
		}
'''),
('"the live copy arrives", "the live copy is lost", "the page comes",\n','"the live copy arrives", "the live copy arrives damaged", "the live copy is lost", "the page comes",\n'),
('	case "the live copy arrives", "the live copy is lost":\n','''	case "the live copy arrives damaged":
		if len(w.air) == 0 {
			return false
		}
		c := w.air[0]
		w.air = w.air[1:]
		w.box.live(liveCopy{seenCopy: seenCopy{spot: spot{Seq: c.Seq}}, store: c.store}, native.SessionMailCopy{}, w.now)
		w.changesStore()
		w.storeIsOut = w.storeIsOut || w.box.online
	case "the live copy arrives", "the live copy is lost":
'''),
('	for _, c := range p.Copies {\n		delete(w.words, c.Seq)\n','	if at := p.Through[me].Seq; at != 0 {\n		w.pageEnds[at] = true\n	}\n	for _, c := range p.Copies {\n		delete(w.words, c.Seq)\n'),
('		if k := w.box.known[i.key]; i.copy != nil && (k == nil || k.state != messageWaits && k.state != messageIsWithHost) {\n','		if k := w.box.known[i.key]; i.copy != nil && (k == nil || k.end != endNone) {\n'),
('k == nil || k.state != messageIsRefusing {\n','k == nil || k.end != endNone {\n'),
('id, k.state, k.isHad)','id, k.end, k.isHad)'),
('i.page, i.state, i.old, i.slept, i.saved)','i.page, i.state, i.old, i.slept)'),
('i.page, i.slept, i.saved, i == b.handing)','i.page, i.slept, i == b.handing)'),
('given page slept saved"','given page slept"'),
('"state isHad copies"','"end isHad copies"'),
('''		w.keepsARecordOfEach()
''','''		w.keepsARecordOfEach()
		if at := w.box.answered.Seq; at != w.stood {
			w.fails("the answered place is %d, want %d", at, w.stood)
		}
'''),
])
