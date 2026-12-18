package legion

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// This file holds the tests of where a cursor stands in the stream (stream_seq and stream_subject):
// what a whole read, a batch and a write of the setting leave of it, the trigger that clears it, and
// a message past it that the fill leaves to its delivery.

// TestAWholeReadAndABatchSetTheStreamPositionAndAWriteOfTheSettingClearsIt: where a cursor stands in
// the stream follows what moves it. A message of GHOST, a key that is no project, is stored before
// INFRA's take-over: the take-over's starting read sets INFRA's stream position to the stream's last
// sequence on the state lanes as the read began, GHOST's, with no lane. INFRA's move at 11 moves the
// position to its own sequence and names INFRA's lane. A write of the setting naming another daemon
// resets the cursor, and clears both.
func TestAWholeReadAndABatchSetTheStreamPositionAndAWriteOfTheSettingClearsIt(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.publish("GHOST", change(1, "GHOST-1", moved("phase", "planning")))
	floor := int64(rig.storedSeq())
	rig.start()
	rig.awaitStartingRead("INFRA")
	if seq, lane := streamPositionOf(t, rig.database, "INFRA"); seq == nil || *seq != floor || lane != nil {
		t.Errorf("INFRA's stream position after its starting read is %s on %s, want %d, the stream's last state message as the read began, on none",
			orNone(seq), orNone(lane), floor)
	}

	rig.publishMove(11)
	rig.settled()
	at := int64(rig.storedSeq())
	if seq, lane := streamPositionOf(t, rig.database, "INFRA"); seq == nil || *seq != at || lane == nil || *lane != infraLane {
		t.Errorf("INFRA's stream position after its move at 11 is %s on %s, want %d on %s", orNone(seq), orNone(lane), at, infraLane)
	}

	other := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	if _, err := PutSettings(t.Context(), rig.database.Pool, "INFRA", other.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
		t.Fatalf("point INFRA at another daemon: %v", err)
	}
	if seq, lane := streamPositionOf(t, rig.database, "INFRA"); seq != nil || lane != nil {
		t.Errorf("INFRA's stream position after a write of another daemon is %s on %s, want none", orNone(seq), orNone(lane))
	}
}

// TestWhatAReadLeavesOfTheCursorsStreamPosition: cursor.afterRead's rule for the stream position. A
// cursor at 20 of the rig's store stands at stream sequence 41 on INFRA's lane, and the stream's
// last state sequence before each read began is 57: a good read that moves the cursor sets 57 and
// keeps the lane; one that finds another store sets 57 and no lane; one whose stream sequence was
// not read sets none and keeps the lane; a read that keeps the cursor, and a failed read of the
// daemon the cursor follows, keep 41 on the lane; a failed read of another daemon sets neither; and
// a write of the setting resets both to none (cursor.reset).
func TestWhatAReadLeavesOfTheCursorsStreamPosition(t *testing.T) {
	t.Parallel()
	const address, otherAddress = "http://daemon.internal.example", "http://other.internal.example"
	run, store, otherStore, lane := rigRun, rigStateID, otherStateID, infraLane
	at, stream, floor := int64(20), int64(41), int64(57)
	current := emptyCursor()
	current.exists, current.stateURL, current.run, current.lastSeq, current.stateID = true, address, &run, &at, &store
	current.streamSeq, current.streamSubject = &stream, &lane
	read := func(source, stateID string, stateSeq int64, failure error, floor *int64) *wholeRead {
		return &wholeRead{source: source, stateSeq: &stateSeq, stateID: &stateID, stateRun: &run, started: time.Now(), failure: failure, floor: floor}
	}
	for _, tc := range []struct {
		name  string
		owed  owedRead
		read  *wholeRead
		reset bool
		seq   *int64
		lane  *string
	}{
		{name: "a good read that moves the cursor", owed: readOf(ReadSource{Project: "INFRA", StateURL: address}, ReadReasonGap),
			read: read(address, store, 30, nil, &floor), seq: &floor, lane: &lane},
		{name: "a good read that finds another store", owed: readOf(ReadSource{Project: "INFRA", StateURL: address}, ReadReasonStore),
			read: read(address, otherStore, 30, nil, &floor), seq: &floor},
		{name: "a good read whose stream sequence was not read keeps the position it had", owed: readOf(ReadSource{Project: "INFRA", StateURL: address}, ReadReasonGap),
			read: read(address, store, 30, nil, nil), seq: &stream, lane: &lane},
		{name: "a good read of another store whose stream sequence was not read", owed: readOf(ReadSource{Project: "INFRA", StateURL: address}, ReadReasonStore),
			read: read(address, otherStore, 30, nil, nil)},
		{name: "a read that keeps the cursor", owed: readOf(ReadSource{Project: "INFRA", StateURL: address}, ReadReasonAddress),
			read: read(address, store, 30, nil, &floor), seq: &stream, lane: &lane},
		{name: "a failed read of the daemon the cursor follows", owed: readOf(ReadSource{Project: "INFRA", StateURL: address}, ReadReasonGap),
			read: read(address, store, 30, ErrNoStateID, &floor), seq: &stream, lane: &lane},
		{name: "a failed read of another daemon", owed: readOf(ReadSource{Project: "INFRA", StateURL: otherAddress}, ReadReasonStart),
			read: read(otherAddress, store, 30, ErrNoStateID, &floor)},
		{name: "a write of the setting", reset: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var left cursor
			if tc.reset {
				left = current.reset(otherAddress)
			} else {
				left = current.afterRead(tc.owed, tc.read, current.outcomeOf(tc.owed, tc.read), replayResult{})
			}
			if orNone(left.streamSeq) != orNone(tc.seq) || orNone(left.streamSubject) != orNone(tc.lane) {
				t.Errorf("the cursor's stream position is %s on %s, want %s on %s",
					orNone(left.streamSeq), orNone(left.streamSubject), orNone(tc.seq), orNone(tc.lane))
			}
		})
	}
}

// TestAnUpdateThatTakesTheCursorBackOrMovesItsStoreClearsItsStreamPosition: the trigger of migration
// 20261212184321 (legion_event_cursors_stream_seq_stale) clears a cursor's stream position and its
// lane where an update, a write of a build that names neither, takes last_seq back, to a lower value
// or to none, or changes state_id or state_url, and leaves stream_seq as it was. INFRA's cursor
// stands at 20 of a store, at stream sequence 7 on a lane, before each update. An update that moves
// last_seq forward keeps both; one that takes it back with a different stream position keeps that
// position; one that takes it back while writing the same stream position clears both.
func TestAnUpdateThatTakesTheCursorBackOrMovesItsStoreClearsItsStreamPosition(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedProject(t, database, "INFRA")
	seven, nine, lane := int64(7), int64(9), infraLane
	for _, tc := range []struct {
		name   string
		update string
		seq    *int64
		lane   *string
	}{
		{name: "last_seq forward", update: `last_seq = 21`, seq: &seven, lane: &lane},
		{name: "last_seq back", update: `last_seq = 19`},
		{name: "last_seq to none", update: `last_seq = null`},
		{name: "another store", update: `state_id = 'store-b'`},
		{name: "another daemon", update: `state_url = ''`},
		{name: "last_seq back with a stream position of its own", update: `last_seq = 19, stream_seq = 9`, seq: &nine, lane: &lane},
		{name: "last_seq back writing the stream position it holds", update: `last_seq = 19, stream_seq = 7`},
		{name: "an owed read", update: `read_reasons = '{gap}'`, seq: &seven, lane: &lane},
	} {
		if _, err := database.Pool.Exec(t.Context(), `delete from legion_event_cursors where project = 'INFRA'`); err != nil {
			t.Fatalf("%s: delete INFRA's cursor: %v", tc.name, err)
		}
		if _, err := database.Pool.Exec(t.Context(), `
			insert into legion_event_cursors (project, state_url, last_seq, state_id, stream_seq, stream_subject)
			values ('INFRA', 'http://daemon.internal.example', 20, 'store-a', 7, $1)
		`, lane); err != nil {
			t.Fatalf("%s: write INFRA's cursor: %v", tc.name, err)
		}
		if _, err := database.Pool.Exec(t.Context(), `update legion_event_cursors set `+tc.update+` where project = 'INFRA'`); err != nil {
			t.Fatalf("%s: update INFRA's cursor: %v", tc.name, err)
		}
		if seq, got := streamPositionOf(t, database, "INFRA"); orNone(seq) != orNone(tc.seq) || orNone(got) != orNone(tc.lane) {
			t.Errorf("%s: INFRA's stream position is %s on %s, want %s on %s", tc.name, orNone(seq), orNone(got), orNone(tc.seq), orNone(tc.lane))
		}
	}
}

// TestAMessageOfADroppedStorePastTheStreamPositionEndsWhileAStoreReadIsOwed: INFRA's cursor
// owes a store read and marks a store as no daemon of the project, and a message of that marked
// store arrives past the cursor's stream position. The fill that rechecks the stream before taking
// a message past that position leaves the marked store's message to its delivery, so the stream
// position stays where it was. The delivery must still end, unapplied, rather than ask for that
// fill again and again on the project's runner.
func TestAMessageOfADroppedStorePastTheStreamPositionEndsWhileAStoreReadIsOwed(t *testing.T) {
	t.Parallel()
	const marked = "6e2a9c41-0b7d-4f53-a8e6-3d1c5b9f7a20"
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 50, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	rig.settled()
	want := storedRows(t, rig.database, "INFRA")
	info, err := rig.publisher.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `update legion_event_cursors set stream_seq = $1,
		stream_subject = $2, read_reasons = '{store}', foreign_state_ids = array[$3]
		where project = 'INFRA'`, int64(info.State.LastSeq), infraLane, marked); err != nil {
		t.Fatal(err)
	}
	rig.publishMessage("INFRA", map[string]any{"project": "INFRA", "stateId": marked, "run": otherRun,
		"firstSeq": 71, "seq": 71, "at": time.Now().UTC(),
		"events": []map[string]any{change(71, "INFRA-1", moved("phase", "marked store"))}})
	if !rig.runUntil(rig.acknowledgedAll, 2*ReadRetryAfter, 30*time.Second) {
		t.Fatal("the message of the marked store was never acknowledged")
	}
	rig.drained("INFRA")
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("INFRA's rows are %v, want %v: no event of the marked store applied", got, want)
	}
}
