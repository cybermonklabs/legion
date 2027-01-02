R='/legion/scratch/tmp/edit-size.EMSQLO/'
def edit(f,*pairs):
    t=open(f).read()
    for a,b in pairs:
        assert t.count(a)==1,(f,t.count(a),a[:90]); t=t.replace(a,b)
    open(f,'w').write(t)
edit(R+'fix-tree/packages/envoy/internal/dispatch/docs/page_update_work_test.go',
('''			message.record.version.Store(int64(version))
''','''			message.record.version.Store(int64(version))
			var rows []waitingMessage
			if version != 0 {
				rows = []waitingMessage{{version: int64(version), ranges: ranges}}
			}
'''),
('decision.refused([]waitingMessage{{version: int64(version), ranges: ranges}}, crdt.StateVector{0: 2})','decision.refused(rows, crdt.StateVector{0: 2})'))
edit(R+'join46/command-review.in',
('''func TestZZLoops(t *testing.T) {
''','''func zzAfter(ranges []guardedRange, item crdt.ID) []guardedRange {
	own := slices.DeleteFunc(slices.Clone(ranges), func(span guardedRange) bool { return span.client != item.Client })
	return rangesFrom(own, crdt.StateVector{item.Client: item.Clock})
}

func zzRefused(d refusalDecision, messages []waitingMessage, landed crdt.StateVector) (map[crdt.ClientID]uint64, []waitingMessage) {
	from := refusedClocks(firstClocks(rangesFrom(d.rest, landed)))
	for _, item := range d.items {
		left := []crdt.ID{item}
		if waits, open := d.waits[item]; open {
			left = firstClocks(rangesFrom(waits, landed))
		} else if version, stored := d.stored[item]; stored {
			left = nil
			for _, message := range messages {
				if message.version == version {
					left = firstClocks(zzAfter(message.ranges, item))
				}
			}
		}
		lowerRefusedClocks(from, left)
	}
	for more := true; more; {
		more = false
		messages = slices.DeleteFunc(messages, func(message waitingMessage) bool {
			left := rangesFrom(message.ranges, d.applied)
			if !slices.Contains(d.versions, message.version) {
				if !anyRefused(from, left) {
					return false
				}
				if ids := idsForRanges(message.ranges); d.alone && !message.unfinished() && slices.ContainsFunc(d.items, ids.HasID) {
					return false
				}
			}
			lowerRefusedClocks(from, firstClocks(left))
			more = true
			return true
		})
	}
	return from, messages
}

func zzNote(d *refusalDecision, waiting, fallen []*waitingMessage) (beside []int) {
	d.stored, d.waits = make(map[crdt.ID]int64), make(map[crdt.ID][]guardedRange)
	from := refusedClocks(d.items)
	for index, message := range waiting {
		if !anyRefused(from, message.ranges) {
			continue
		}
		held, version, holds := guardedRangesOf(idsForRanges(message.ranges)), message.record.version.Load(), false
		for _, item := range d.items {
			if !hasClock(held, item) {
				continue
			}
			holds = true
			if version != 0 {
				d.stored[item] = version
			} else {
				d.waits[item] = zzAfter(message.ranges, item)
			}
		}
		if holds && d.alone && !slices.Contains(fallen, message) {
			beside = append(beside, index)
		}
	}
	return beside
}

func TestZZRefused(t *testing.T) {
	random := rand.New(rand.NewPCG(3, 4))
	some := func(most int) []guardedRange {
		ids := crdt.NewIDSet()
		for range 1 + random.IntN(most) {
			ids.Add(crdt.ClientID(random.IntN(5)), uint64(random.IntN(12)), uint64(1+random.IntN(6)))
		}
		ranges := guardedRangesOf(ids)
		random.Shuffle(len(ranges), func(a, b int) { ranges[a], ranges[b] = ranges[b], ranges[a] })
		return ranges
	}
	vector := func() crdt.StateVector {
		clocks := crdt.StateVector{}
		for client := range crdt.ClientID(5) {
			if random.IntN(3) == 0 {
				clocks[client] = uint64(random.IntN(9))
			}
		}
		return clocks
	}
	fell, stood, trimmed := 0, 0, 0
	for range 300_000 {
		var waiting, fallen []*waitingMessage
		var rows []waitingMessage
		decision := refusalDecision{items: firstClocks(some(4)), alone: random.IntN(2) == 0, applied: vector()}
		if random.IntN(3) == 0 {
			decision.rest = some(2)
		}
		for index := range random.IntN(6) {
			message := &waitingMessage{ranges: some(4), record: new(messageRecord)}
			if random.IntN(3) > 0 {
				message.record.version.Store(int64(index + 1))
				rows = append(rows, waitingMessage{version: int64(index + 1), ranges: message.ranges})
				if random.IntN(4) == 0 {
					decision.versions = append(decision.versions, int64(index+1))
				}
			}
			waiting = append(waiting, message)
			if random.IntN(4) == 0 {
				fallen = append(fallen, message)
			}
		}
		landed, old := vector(), decision
		beside := zzNote(&old, waiting, fallen)
		decision.noteWaiting(waiting, fallen)
		for index, message := range waiting {
			if (message.record.beside.Load() != nil) != slices.Contains(beside, index) {
				t.Fatalf("edit %d stands beside %t", index, message.record.beside.Load() != nil)
			}
		}
		wantFrom, wantLeft := zzRefused(old, slices.Clone(rows), landed)
		gotFrom, gotLeft := decision.refused(slices.Clone(rows), landed)
		versions := func(messages []waitingMessage) (of []int64) {
			for _, message := range messages {
				of = append(of, message.version)
			}
			return of
		}
		if !maps.Equal(wantFrom, gotFrom) || !slices.Equal(versions(wantLeft), versions(gotLeft)) {
			t.Fatalf("items %v rest %v versions %v applied %v landed %v rows %v: %v %v, want %v %v", decision.items, decision.rest, decision.versions, decision.applied, landed, rows, gotFrom, versions(gotLeft), wantFrom, versions(wantLeft))
		}
		if len(rows)-len(gotLeft) > 1 {
			fell++
		}
		stood += len(beside)
		if !maps.Equal(wantFrom, refusedClocks(decision.items)) {
			trimmed++
		}
	}
	t.Logf("measured: of 300,000 refusals %d take out more than one edit, %d edits stand beside, %d move a clock", fell, stood, trimmed)
}

func TestZZLoops(t *testing.T) {
'''),
("control once TestEachOfMany 3 ","control once TestEachOfMany 5 "),
("		return zzFallen(from, edits, stands)\n	}'\n","		return zzFallen(from, edits, stands)\n	}@@	if waits {\n			clock, left := clockFrom(ranges, item.Client, item.Clock)'\n" if False else "		return zzFallen(from, edits, stands)\n	}'\n"))
