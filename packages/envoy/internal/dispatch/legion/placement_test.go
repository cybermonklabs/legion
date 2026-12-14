package legion

import (
	"slices"
	"testing"
)

// placePoint is one retained message of a placement case: its run, its store and its sequence, a
// boot at that sequence, or a snapshot answer's part, which is no state message. Its stream
// sequence is its place in the case plus one.
type placePoint struct {
	run, store string
	seq        int64
	boot, part bool
}

// placeCursor is the cursor every placement case places: run a of store S at 50, with streamSeq as
// its stream position, nil for none, marking each of foreign as no daemon of the project.
func placeCursor(streamSeq *int64, foreign ...string) cursor {
	store, run, seq := "S", "a", int64(50)
	return cursor{exists: true, stateURL: "http://daemon", stateID: &store, run: &run, lastSeq: &seq, streamSeq: streamSeq,
		foreignStateIDs: foreign}
}

// placeScan is points as a scan for current and read (nil for a fill) reads them back.
func placeScan(current cursor, read *wholeRead, points []placePoint) retained {
	scan := newRetained()
	for i, point := range points {
		stored := storedMessage{Sequence: uint64(i + 1), Subject: "notifications.legion.infra.state", Data: []byte("{}")}
		if point.part {
			scan.add(retainedMessage{stored: stored, bytes: len(stored.Data)}, current, read)
			continue
		}
		message := stateMessage{Project: "INFRA", Run: point.run, StateID: point.store, FirstSeq: point.seq, Seq: point.seq}
		if point.boot {
			message.Events = []stateEvent{{Seq: point.seq, Kind: eventBoot}}
		}
		scan.add(retainedMessage{stored: stored, bytes: len(stored.Data), message: message, state: true,
			bootsNext: message.bootsNext(current)}, current, read)
	}
	return scan
}

// TestThePlacementStep: the one placement step of the fill and the replay decides each retained
// message of a cursor with no stream position, or past a known one, with no stream and no
// database: the delivery fact is the case's. Each case lists the step's decisions in order, a
// stepDelivery followed by what the fact decided, and stops where the scan stops: a fill at the
// first message it starts or stops at, a replay at its live suffix, a deferral or its end. by is
// what the decisions that place the baseline name.
func TestThePlacementStep(t *testing.T) {
	t.Parallel()
	five := int64(5)
	one := int64(1)
	two := int64(2)
	three := int64(3)
	snapshot := func(store, run string, seq int64, floor *int64) *wholeRead {
		return &wholeRead{source: "http://daemon", stateID: &store, stateRun: &run, stateSeq: &seq, floor: floor}
	}
	for _, tc := range []struct {
		name      string
		current   cursor
		read      *wholeRead // nil for a fill
		points    []placePoint
		delivered bool
		want      []placeKind
		by        []string
		// before, only and unordered are the stream ranges the scan has to name, by reason.
		before, only, unordered []streamRange
	}{
		{name: "a fill passes what is no state message and a store the cursor drops, and starts at another store",
			current: placeCursor(nil, "T"),
			points:  []placePoint{{part: true}, {run: "t", store: "T", seq: 3}, {run: "u", store: "U", seq: 7}},
			want:    []placeKind{stepPassed, stepPassed, stepOtherStore}},
		{name: "a replay passes a store that is neither the cursor's nor the snapshot's",
			current: placeCursor(nil), read: snapshot("S", "a", 50, nil),
			points: []placePoint{{run: "u", store: "U", seq: 7}, {run: "a", store: "S", seq: 50}},
			want:   []placeKind{stepOtherStore, stepBaseline, stepEnd}, by: []string{placedCursorRun}},
		{name: "a boot at the next sequence between two messages of the cursor's run at or below its sequence is the baseline's",
			current: placeCursor(nil),
			points:  []placePoint{{run: "a", store: "S", seq: 48}, {run: "b", store: "S", seq: 51, boot: true}, {run: "a", store: "S", seq: 50}},
			want:    []placeKind{stepOlder, stepOlder, stepBaseline}, by: []string{placedCursorRun}},
		{name: "the replay too passes that boot as the baseline's, and records what follows the cursor's own message",
			current: placeCursor(nil), read: snapshot("S", "b", 52, nil),
			points: []placePoint{{run: "a", store: "S", seq: 48}, {run: "b", store: "S", seq: 51, boot: true}, {run: "a", store: "S", seq: 50},
				{run: "b", store: "S", seq: 52}},
			want: []placeKind{stepOlder, stepOlder, stepBaseline, stepAfter, stepEnd}, by: []string{placedCursorRun}},
		{name: "another run above the cursor's sequence is lost to a fill until a message of the cursor's run places the baseline",
			current: placeCursor(nil),
			points:  []placePoint{{run: "b", store: "S", seq: 52}, {run: "a", store: "S", seq: 53}},
			want:    []placeKind{stepLost, stepDelivery, stepPlaces}, by: []string{placedCursorRun},
			before: []streamRange{{from: 1, through: 1, count: 1}}},
		{name: "another run above the cursor's sequence places a replay's baseline by the store's sequence",
			current: placeCursor(nil), read: snapshot("S", "b", 53, nil),
			points: []placePoint{{run: "b", store: "S", seq: 52}, {run: "b", store: "S", seq: 53}},
			want:   []placeKind{stepPlaces, stepAfter, stepEnd}, by: []string{placedStoreSequence}},
		{name: "a boot at the next sequence that the store's sequence steps down after places nothing",
			current: placeCursor(nil),
			points:  []placePoint{{run: "b", store: "S", seq: 51, boot: true}, {run: "c", store: "S", seq: 30}},
			want:    []placeKind{stepLost, stepUnordered, stepDelivery, stepEnd},
			only:    []streamRange{{from: 1, through: 1, count: 1}}, unordered: []streamRange{{from: 2, through: 2, count: 1}}},
		{name: "a late row the baseline holds, then a late row after a step down that nothing orders",
			current: placeCursor(nil),
			points:  []placePoint{{run: "c", store: "S", seq: 45}, {run: "d", store: "S", seq: 30}, {run: "b", store: "S", seq: 51, boot: true}},
			want:    []placeKind{stepLateHeld, stepUnordered, stepDelivery, stepPlaces}, by: []string{placedStoreSequence},
			unordered: []streamRange{{from: 2, through: 2, count: 1}}},
		{name: "a late row the store's order places after the baseline stops a fill",
			current: placeCursor(nil),
			points:  []placePoint{{run: "b", store: "S", seq: 48}, {run: "c", store: "S", seq: 48}},
			want:    []placeKind{stepLateHeld, stepDelivery, stepRestored}, by: []string{placedStoreSequence}},
		{name: "late rows after a step down stored after the cursor's own message are recorded",
			current: placeCursor(nil), read: snapshot("S", "b", 48, nil),
			points: []placePoint{{run: "a", store: "S", seq: 50}, {run: "b", store: "S", seq: 46, boot: true}, {run: "b", store: "S", seq: 47},
				{run: "b", store: "S", seq: 48}},
			want: []placeKind{stepBaseline, stepRestored, stepRestored, stepRestored, stepEnd}, by: []string{placedCursorRun}},
		{name: "a late row above the floor after the old history below it is recorded",
			current: placeCursor(nil), read: snapshot("S", "b", 47, &one),
			points: []placePoint{{run: "a", store: "S", seq: 50}, {run: "b", store: "S", seq: 46, boot: true}, {run: "b", store: "S", seq: 47}},
			want:   []placeKind{stepBaseline, stepRestored, stepRestored, stepEnd}, by: []string{placedCursorRun}},
		{name: "late rows after a step down before a message of the cursor's run below its sequence are the baseline's",
			current: placeCursor(nil),
			points:  []placePoint{{run: "c", store: "S", seq: 48}, {run: "d", store: "S", seq: 30}, {run: "a", store: "S", seq: 49}},
			want:    []placeKind{stepOlder, stepOlder, stepBaseline}, by: []string{placedCursorRun}},
		{name: "the delivery places every message a replay passed, the late ones among them, and the replay scans again",
			current: placeCursor(nil), read: snapshot("S", "a", 52, nil), delivered: true,
			points: []placePoint{{run: "b", store: "S", seq: 52}, {run: "c", store: "S", seq: 30}, {run: "a", store: "S", seq: 51},
				{run: "a", store: "S", seq: 52}},
			want: []placeKind{stepLost, stepUnordered, stepDelivery, stepRestart, stepAfter, stepRestored, stepAfter, stepAfter, stepEnd},
			by:   []string{placedDelivery}},
		{name: "a message of the snapshot's store above the floor places the baseline by the stream end",
			current: placeCursor(nil), read: snapshot("T", "t", 4, &two),
			points: []placePoint{{run: "t", store: "T", seq: 1, boot: true}, {run: "t", store: "T", seq: 2}, {run: "t", store: "T", seq: 3},
				{run: "t", store: "T", seq: 4}},
			want: []placeKind{stepLost, stepLost, stepDelivery, stepPlaces, stepAfter, stepEnd}, by: []string{placedStreamEnd},
			before: []streamRange{{from: 1, through: 2, count: 2}}},
		{name: "the snapshot's run first places the baseline before it, and its late rows after it",
			current: placeCursor(nil), read: snapshot("S", "b", 33, nil),
			points: []placePoint{{run: "b", store: "S", seq: 30, boot: true}, {run: "b", store: "S", seq: 31}},
			want:   []placeKind{stepPlaces, stepAfter, stepEnd}, by: []string{placedSnapshotRun}},
		{name: "nothing places the baseline",
			current: placeCursor(nil), read: snapshot("T", "t", 2, nil),
			points: []placePoint{{run: "t", store: "T", seq: 1, boot: true}, {run: "t", store: "T", seq: 2}},
			want:   []placeKind{stepLost, stepLost, stepDelivery, stepEnd},
			only:   []streamRange{{from: 1, through: 2, count: 2}}},
		{name: "a later message of the snapshot's run in the cursor's store ends the replay",
			current: placeCursor(nil), read: snapshot("S", "a", 51, nil),
			points: []placePoint{{run: "a", store: "S", seq: 50}, {run: "a", store: "S", seq: 51}, {run: "a", store: "S", seq: 52}},
			want:   []placeKind{stepBaseline, stepAfter, stepLive}, by: []string{placedCursorRun}},
		{name: "past a known position, a later run is left to its delivery and a newer move of the cursor's run defers the read",
			current: placeCursor(&five), read: snapshot("S", "b", 52, &one),
			points: []placePoint{{run: "b", store: "S", seq: 52}, {run: "c", store: "S", seq: 53, boot: true}, {run: "a", store: "S", seq: 51}},
			want:   []placeKind{stepAfter, stepPastLive, stepDefer}},
		{name: "with no floor, another run above a snapshot below the cursor's sequence defers the read",
			current: placeCursor(nil), read: snapshot("S", "b", 40, nil),
			points: []placePoint{{run: "a", store: "S", seq: 50}, {run: "c", store: "S", seq: 51, boot: true}, {run: "c", store: "S", seq: 52}},
			want:   []placeKind{stepBaseline, stepNoFloor}, by: []string{placedCursorRun}},
		{name: "control: with the floor above it, the same run is recorded before the snapshot",
			current: placeCursor(nil), read: snapshot("S", "b", 40, &three),
			points: []placePoint{{run: "a", store: "S", seq: 50}, {run: "c", store: "S", seq: 51, boot: true}, {run: "c", store: "S", seq: 52}},
			want:   []placeKind{stepBaseline, stepAfter, stepAfter, stepEnd}, by: []string{placedCursorRun}},
		{name: "with no floor and no restore shown, another run above the snapshot is left to its delivery",
			current: placeCursor(nil), read: snapshot("S", "b", 52, nil),
			points: []placePoint{{run: "a", store: "S", seq: 50}, {run: "b", store: "S", seq: 51, boot: true}, {run: "c", store: "S", seq: 53, boot: true}},
			want:   []placeKind{stepBaseline, stepAfter, stepPastLive, stepEnd}, by: []string{placedCursorRun}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			scan := placeScan(tc.current, tc.read, tc.points)
			p := fillPlacer(tc.current, "http://daemon", scan)
			stops := []placeKind{stepOtherStore, stepBaseline, stepPlaces, stepRestored, stepRestart}
			if tc.read != nil {
				p = replayPlacer(tc.current, tc.read, scan)
				stops = []placeKind{stepLive, stepDefer, stepNoFloor}
			}
			var got []placeKind
			var by []string
			for at := 0; ; at++ {
				var step placeStep
				if at < len(scan.messages) {
					step = p.step(at, scan.messages[at])
				} else {
					step = p.end()
				}
				got = append(got, step.kind)
				if step.kind == stepDelivery {
					step = p.delivery(tc.delivered)
					got = append(got, step.kind)
				}
				if step.by != "" && !slices.Contains(by, step.by) {
					by = append(by, step.by)
				}
				if step.kind == stepRestart && tc.read != nil {
					at = -1
					continue
				}
				if step.kind == stepEnd || slices.Contains(stops, step.kind) {
					break
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("the step decided %v, want %v", got, tc.want)
			}
			if !slices.Equal(by, tc.by) {
				t.Errorf("the decisions that place the baseline name %v, want %v", by, tc.by)
			}
			for _, named := range []struct {
				reason    string
				got, want []streamRange
			}{{unplacedBefore, p.before.ranges, tc.before}, {unplacedOnly, p.only.ranges, tc.only}, {unplacedRestore, p.unordered.ranges, tc.unordered}} {
				if !slices.Equal(named.got, named.want) {
					t.Errorf("the scan has %v to name as %q, want %v", named.got, named.reason, named.want)
				}
			}
		})
	}
}

// TestThePlacementStepLabel: the position line names what placed the baseline, and where nothing
// did, none where the scan passed messages unplaced, and otherwise the stream end.
func TestThePlacementStepLabel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		p    placer
		want string
	}{
		{name: "placed", p: placer{by: placedCursorRun, only: unplaced{count: 1}}, want: placedCursorRun},
		{name: "unplaced", p: placer{only: unplaced{count: 1}}, want: placedNone},
		{name: "unordered", p: placer{unordered: unplaced{count: 1}}, want: placedNone},
		{name: "nothing retained", want: placedStreamEnd},
	} {
		if got := tc.p.label(); got != tc.want {
			t.Errorf("%s: the label is %q, want %q", tc.name, got, tc.want)
		}
	}
}
