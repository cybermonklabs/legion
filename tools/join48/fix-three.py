D='/legion/scratch/tmp/edit-size.EMSQLO/fix-tree/packages/envoy/internal/dispatch/docs/'
def edit(f,*pairs):
    t=open(D+f).read()
    for a,b in pairs:
        assert t.count(a)==1,(f,t.count(a),a[:90]); t=t.replace(a,b)
    open(D+f,'w').write(t)
edit('waiting_messages.go',
('''	from := refusedClocks(items)
	gone := refusedRanges(from)
	r.messages.mu.Lock()
''','''	from := refusedClocks(items)
	r.messages.mu.Lock()
'''),
('			message.ranges = withoutRanges(message.ranges, gone)\n','			message.ranges = rangesBefore(from, message.ranges)\n'))
edit('refused_clients.go',
('''func refusedSuffixesIn(refused''','''func rangesBefore(from map[crdt.ClientID]uint64, ranges []guardedRange) []guardedRange {
	var left []guardedRange
	for _, span := range ranges {
		if clock, refused := from[span.client]; refused {
			if clock <= span.clock {
				continue
			}
			span.length = min(span.length, clock-span.clock)
		}
		left = append(left, span)
	}
	return left
}

func refusedSuffixesIn(refused'''),
('	earlier  []*refusalWrite\n',''),
('		write.earlier = slices.Clone(instance.refusing)\n',''),
('''func awaitWrites(writes []*refusalWrite, pairs [][2]uint64) {
	for _, write := range writes {
		if slices.ContainsFunc(pairs, func(pair [2]uint64) bool {
			_, refuses := write.clients[crdt.ClientID(pair[0])]
			return refuses
		}) {
			<-write.ended
		}
	}
}

''','''func (write *refusalWrite) previous() *refusalWrite {
	write.instance.refusingMu.Lock()
	defer write.instance.refusingMu.Unlock()
	if at := slices.Index(write.instance.refusing, write); at > 0 {
		return write.instance.refusing[at-1]
	}
	return nil
}

'''),
('''	if !errors.As(cause, &again) {
		return nil
	}
	awaitWrites(write.earlier, again.pairs)
	return write.instance.deliveryFailure()
''','''	if write.instance == nil || !errors.As(cause, &again) {
		return nil
	}
	for earlier := write.previous(); earlier != nil; earlier = write.previous() {
		<-earlier.ended
	}
	return write.instance.deliveryFailure()
'''),
('	write.earlier = nil\n',''),
('''	awaitWrites(writes, pairs)
''','''	for _, write := range writes {
		if slices.ContainsFunc(pairs, func(pair [2]uint64) bool {
			_, refuses := write.clients[crdt.ClientID(pair[0])]
			return refuses
		}) {
			<-write.ended
		}
	}
'''))
edit('guarded_markers.go',
('	beside  atomic.Pointer[[]guardedRange]\n','	beside  atomic.Pointer[map[crdt.ClientID]uint64]\n'),
('''func (m *messageRecord) standBeside(refused []guardedRange) {
	if known := m.beside.Load(); known != nil {
		refused = slices.Concat(*known, refused)
	}
	m.beside.Store(&refused)
}
''','''func (m *messageRecord) standBeside(refused map[crdt.ClientID]uint64, ranges []guardedRange) {
	beside := make(map[crdt.ClientID]uint64)
	if known := m.beside.Load(); known != nil {
		maps.Copy(beside, *known)
	}
	for _, own := range ranges {
		if clock, found := refused[own.client]; found {
			lowerRefusedClocks(beside, []crdt.ID{{Client: own.client, Clock: clock}})
		}
	}
	m.beside.Store(&beside)
}
'''),
('		ranges = withoutRanges(ranges, *beside)\n','		ranges = rangesBefore(*beside, ranges)\n'))
edit('guarded_refusals.go',
('	items, beside := inOrder(d.items), refusedRanges(refusedClocks(d.items))\n','	items, from := inOrder(d.items), refusedClocks(d.items)\n'),
('			message.record.standBeside(beside)\n','			message.record.standBeside(from, held)\n'),
('''stands func(edit int) bool) (fallen []int) {
''','''stands func(edit int) bool) (fallen []int) {
	falls := false
	for edit, ranges := range edits {
		falls = falls || anyRefused(from, ranges) && !stands(edit)
	}
	if !falls {
		return nil
	}
'''))
edit('measured_text.go',
('''func (r *roomRendering) textFits(view *crdt.ApplyView, landing *insertedIDs, earlier int64) bool {
	gone, withheld := map[crdt.SharedType]struct{}(nil), 0
	if landing != nil {
		gone, withheld = landing.gone, landing.withheld
	}
	before, after := r.textAround(view, gone)
	return int64(after-withheld) <= max(pmdoc.MaxDocumentBytes, int64(before)-earlier)
}

''',''))
edit('page_update_size.go',
('''func (r *roomRendering) judgeArrival(''','''func typedNearTheLimit(text, shown int64) bool {
	return shown <= maxTypedInsertBytes && text < pmdoc.MaxDocumentBytes+typingHeadroomBytes
}

func (r *roomRendering) textFits(view *crdt.ApplyView, landing *insertedIDs, earlier, shown int64) bool {
	before, after := r.textAround(view, landing.gone)
	prior := int64(before) - earlier
	return int64(after-landing.withheld) <= max(pmdoc.MaxDocumentBytes, prior) || typedNearTheLimit(prior, shown)
}

func (r *roomRendering) judgeArrival('''),
('''		before < pmdoc.MaxDocumentBytes+typingHeadroomBytes && inserted.shown <= maxTypedInsertBytes:
''','''		typedNearTheLimit(int64(before), int64(inserted.shown)):
'''),
('''				before < pmdoc.MaxDocumentBytes+typingHeadroomBytes && inserted.shown <= maxTypedInsertBytes ||
				r.textFits(view, nil, 0)) {
''','''				typedNearTheLimit(int64(before), int64(inserted.shown)) ||
				r.textFits(view, &insertedIDs{}, 0, int64(inserted.shown))) {
'''),
('''			size.visible <= maxTypedInsertBytes && prior < pmdoc.MaxDocumentBytes+typingHeadroomBytes ||
			r.textFits(view, landing, text-prior)) {
''','''			typedNearTheLimit(prior, size.visible) ||
			r.textFits(view, landing, text-prior, size.visible)) {
'''))
edit('page_update_size_test.go',
('''func TestAnEditThatStopsATextFromRenderingIsHeldToTheTextBeforeIt(''','''func TestASmallEditThatMakesATextRenderAgainIsSavedNearTheLimit(t *testing.T) {
	t.Parallel()
	const start = 1_048_500
	for _, row := range []struct {
		name  string
		waits bool
	}{{"sent after the edit before it", false}, {"sent before the edit before it", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := openSizeRoom(t, textOfBytes("", start), nil)
			page, sender := r.dial(t, currentPageCapabilities), r.dial(t, currentPageCapabilities)
			requireSaved(t, page, "a callout with no content", pageChild("", "callout")(t, r.writer(t, 864)))
			writer := r.writer(t, 865)
			paragraph := elementOfType(t, writer.GetXmlFragment(fragmentName), "paragraph")
			hidden := docspeer.Transact(writer, func(tx *crdt.Transaction) {
				paragraph.SetAttribute(tx, "note", strings.Repeat("n", 100_000))
			})
			small := lastBlockReplacedByText(t, writer, 512)
			if row.waits {
				requireWaits(t, sender, "the end of the callout and 512 characters", small)
			}
			requireSaved(t, page, "100,000 bytes that the text does not show", hidden)
			if !row.waits {
				requireSaved(t, sender, "the end of the callout and 512 characters", small)
			}
			r.requireTextBytes(t, "after the edits", start+512)
		})
	}
}

func TestAnEditThatStopsATextFromRenderingIsHeldToTheTextBeforeIt('''))
edit('page_update_work_test.go',
('''	for version, name := range []string{"one edit of many parts is refused before''','''	t.Run("each stands beside two messages that repeat it", func(t *testing.T) {
		t.Parallel()
		judge, first := &roomRendering{}, []guardedRange{{clock: 5, length: 10}}
		for index := range waiting {
			judge.messages.waiting = append(judge.messages.waiting, &waitingMessage{
				ranges: []guardedRange{{client: crdt.ClientID(index), clock: 5, length: 10}}, record: new(messageRecord)})
		}
		decided := make(chan int, 1)
		go func() {
			for _, clock := range []uint64{9, 8} {
				decision := refusalDecision{alone: true}
				for index := range waiting {
					decision.items = append(decision.items, crdt.ID{Client: crdt.ClientID(index), Clock: clock})
				}
				fallen := judge.refusedBy(decision.items, nil)
				decision.noteWaiting(judge.messages.waiting, fallen)
				judge.dropRefused(decision.items)
			}
			stand := 0
			for index, message := range judge.messages.waiting {
				first[0].client = crdt.ClientID(index)
				if slices.Equal(message.ranges, []guardedRange{{client: first[0].client, clock: 5, length: 3}}) &&
					!message.record.refusedWhole(map[crdt.ClientID]uint64{first[0].client: 8}, first) {
					stand++
				}
			}
			decided <- stand
		}()
		if stand := testwait.Receive(t, "what is left of the waiting edits", decided); stand != waiting {
			t.Fatalf("%d waiting edits stand with what lies before both refusals, want %d", stand, waiting)
		}
	})
	for version, name := range []string{"one edit of many parts is refused before'''))
print('edited')
