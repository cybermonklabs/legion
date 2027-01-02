D='/legion/scratch/tmp/edit-size.EMSQLO/fix-tree/packages/envoy/internal/dispatch/docs/'
def edit(f,*pairs):
    t=open(D+f).read()
    for a,b in pairs:
        assert t.count(a)==1,(f,t.count(a),a[:90]); t=t.replace(a,b)
    open(D+f,'w').write(t)
edit('guarded_refusals.go',
('''func itemsBesideWaiting(repeats''','''func clockFrom(held []guardedRange, client crdt.ClientID, clock uint64) (uint64, bool) {
	at := firstReaching(held, guardedRange{client: client, clock: clock})
	if at == len(held) || held[at].client != client {
		return 0, false
	}
	return max(held[at].clock, clock), true
}

func itemsBesideWaiting(repeats'''),
('''		at := firstReaching(repeats, guardedRange{client: client, clock: kept[client]})
		if at == len(repeats) || repeats[at].client != client {
			return math.MaxUint64
		}
		return max(repeats[at].clock, kept[client])
''','''		if clock, found := clockFrom(repeats, client, kept[client]); found {
			return clock
		}
		return math.MaxUint64
'''),
('''	edits, versions := make([][]guardedRange, len(messages)), make(map[int64][]guardedRange, len(messages))
	for index, message := range messages {
		edits[index], versions[message.version] = rangesFrom(message.ranges, d.applied), message.ranges
	}
	for _, item := range d.items {
		left := []crdt.ID{item}
		if waits, open := d.waits[item]; open {
			left = firstClocks(rangesFrom(waits, landed))
		} else if version, stored := d.stored[item]; stored {
			left = firstClocks(rangesAfter(versions[version], item))
		}
		lowerRefusedClocks(from, left)
	}
''','''	held := make(map[int64][]guardedRange)
	for _, version := range d.stored {
		held[version] = nil
	}
	edits := make([][]guardedRange, len(messages))
	for index, message := range messages {
		edits[index] = rangesFrom(message.ranges, d.applied)
		if _, holds := held[message.version]; holds {
			held[message.version] = guardedRangesOf(idsForRanges(message.ranges))
		}
	}
	for _, item := range d.items {
		ranges, waits := d.waits[item]
		if waits {
			item.Clock = max(item.Clock, landed[item.Client])
		} else if version, stored := d.stored[item]; stored {
			ranges, waits = held[version], true
		}
		if waits {
			clock, left := clockFrom(ranges, item.Client, item.Clock)
			if !left {
				continue
			}
			item.Clock = clock
		}
		lowerRefusedClocks(from, []crdt.ID{item})
	}
'''),
('''func rangesAfter(ranges []guardedRange, item crdt.ID) []guardedRange {
	own := slices.DeleteFunc(slices.Clone(ranges), func(span guardedRange) bool { return span.client != item.Client })
	return rangesFrom(own, crdt.StateVector{item.Client: item.Clock})
}
''','''func (d *refusalDecision) noteWaiting(waiting, fallen []*waitingMessage) {
	d.stored, d.waits = make(map[crdt.ID]int64), make(map[crdt.ID][]guardedRange)
	falls := make(map[*waitingMessage]struct{}, len(fallen))
	for _, message := range fallen {
		falls[message] = struct{}{}
	}
	items, beside := inOrder(d.items), refusedRanges(refusedClocks(d.items))
	for _, message := range waiting {
		if !holdsAny(items, message.ranges) {
			continue
		}
		version, held := message.record.version.Load(), guardedRangesOf(idsForRanges(message.ranges))
		for _, span := range held {
			for _, item := range itemsWithin(items, span) {
				if version != 0 {
					d.stored[item] = version
				} else {
					d.waits[item] = held
				}
			}
		}
		if _, fell := falls[message]; d.alone && !fell {
			message.record.standBeside(beside)
		}
	}
}
'''))
edit('owed_parts.go',
('''	decision.stored, decision.waits = make(map[crdt.ID]int64), make(map[crdt.ID][]guardedRange)
	items, beside := inOrder(decision.items), refusedRanges(refusedClocks(decision.items))
	for _, message := range judge.messages.waiting {
		version, holds := message.record.version.Load(), false
		for _, span := range message.ranges {
			for _, item := range itemsWithin(items, span) {
				holds = true
				if version != 0 {
					decision.stored[item] = version
				} else {
					decision.waits[item] = rangesAfter(message.ranges, item)
				}
			}
		}
		if holds && decision.alone && !slices.Contains(messages, message) {
			message.record.standBeside(beside)
		}
	}
''','''	decision.noteWaiting(judge.messages.waiting, messages)
'''))
edit('page_update_work_test.go',
('''			t.Fatalf("%d edits of %d clients fell, want %d of %d", fallen, len(from), waiting, waiting+1)
		}
	})
''','''			t.Fatalf("%d edits of %d clients fell, want %d of %d", fallen, len(from), waiting, waiting+1)
		}
	})
	for version, name := range []string{"one edit of many parts is refused before it is stored", "one edit of many parts is refused after it is stored"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var ranges []guardedRange
			for index := range waiting / 2 {
				ranges = append(ranges, guardedRange{client: crdt.ClientID(index + 1), clock: 3, length: 1}, guardedRange{clock: uint64(2*index + 1), length: 1})
			}
			message := &waitingMessage{ranges: ranges, record: new(messageRecord)}
			message.record.version.Store(int64(version))
			decided := make(chan map[crdt.ClientID]uint64, 1)
			go func() {
				decision := refusalDecision{items: firstClocks(ranges)}
				decision.noteWaiting([]*waitingMessage{message}, nil)
				from, _ := decision.refused([]waitingMessage{{version: int64(version), ranges: ranges}}, crdt.StateVector{0: 2})
				decided <- from
			}()
			from := testwait.Receive(t, "the clocks that are refused", decided)
			if first := uint64(3 - 2*version); len(from) != waiting/2+1 || from[1] != 3 || from[0] != first {
				t.Fatalf("%d clients are refused, one from %d and one from %d, want %d, from 3 and from %d", len(from), from[1], from[0], waiting/2+1, first)
			}
		})
	}
'''))
print('edited')
