package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// TestMixRecordReadsTheDocSocketOpenCountCapturedBeforeCancel: the mix record's doc_sockets.open is
// the count execute captured before cancel (mr.docs.Open), not the live atomic, which every socket
// has decremented to 0 by the time the record is built. Seen failing first: record read
// mr.docOpen.Load(), so doc_sockets.open was the post-cancel value.
func TestMixRecordReadsTheDocSocketOpenCountCapturedBeforeCancel(t *testing.T) {
	t.Parallel()
	mr := &mixRun{setup: &mixSetup{}, counts: map[string]*mixEntryCounts{}, writes: newCollector[mixWrite](1)}
	mr.docOpen.Store(5) // the live atomic; a real run's would be 0 here, after cancel
	mr.docs.Open = 3    // the count execute captured before cancel, while the sockets were open
	rec := mr.record(nil, nil, nil, mixSocketCounts{})
	if rec.DocSockets.Open != 3 {
		t.Errorf("doc_sockets.open = %d, want the count captured before cancel (3), not the live atomic", rec.DocSockets.Open)
	}
}

// TestDocRoomsDrawOnlyIdsTheCopyHolds: at multiple 3 every room docRooms draws is an id the copy
// holds. A room drawn from the copy's uuid pool is already a replica id and must be sent as drawn;
// only a source (production) id of the hole's top is mapped to one of its replicas. Seen failing
// first: docRooms ran copyReplicaID on every draw, so a pool id was mapped again to an id no row
// holds.
func TestDocRoomsDrawOnlyIdsTheCopyHolds(t *testing.T) {
	t.Parallel()
	s := mixTestSetup(t, mixReplayOptions{})
	s.copy.Multiple = 3
	valid := map[string]bool{}
	for _, id := range s.pools.ids["artifacts"] {
		valid[id] = true
	}
	for _, route := range s.doc.Routes {
		if route.Route != "/ws/doc/{room}" {
			continue
		}
		for _, k := range route.Keys {
			if k.Hole != "room" {
				continue
			}
			for _, tk := range k.Top {
				for r := range s.copy.Multiple {
					valid[copyReplicaID(tk.Key, r)] = true
				}
			}
		}
	}
	for _, room := range s.docRooms(5000) {
		if !valid[room] {
			t.Fatalf("docRooms drew %s, which the copy does not hold", room)
		}
	}
}

// missedEventRun is a run of two events owed to two standing sockets: deploy.recorded 501, of a
// POST /api/v1/deploys, which neither socket got, and comment.created 502, which both got, the
// later at 51 ns.
func missedEventRun() (*mixRun, []commitRow, []liveFrame) {
	mr := newMixRun(&mixSetup{}, newLogger("test", io.Discard))
	mr.writes.add(mixWrite{marker: 1, entry: "POST /api/v1/deploys", status: 201, inWindow: true, sent: 10, acked: 20})
	mr.writes.add(mixWrite{marker: 2, entry: "POST /api/v1/issues/{key}/comments", status: 201, inWindow: true, sent: 30, acked: 40})
	commits := []commitRow{{EventID: 501, Type: "deploy.recorded", Marker: 1}, {EventID: 502, Type: "comment.created", Marker: 2}}
	frames := []liveFrame{{socket: 0, id: 502, at: 50}, {socket: 1, id: 502, at: 51}}
	return mr, commits, frames
}

// TestFramesOfNamesTheEventTheSocketsMissed: of two events owed to two standing sockets, framesOf
// names the one neither socket got, with its type, the write it came from, 2 sockets owed and 0
// that got it, and not the one both got, beside the counts it kept, Missed at Expected - Got.
func TestFramesOfNamesTheEventTheSocketsMissed(t *testing.T) {
	t.Parallel()
	mr, commits, frames := missedEventRun()
	want := mixFrames{Events: 2, Expected: 4, Got: 2, Missed: 2, LastAt: time.Unix(0, 51).UTC(),
		MissedEvents: []effectsMissedEvent{{EventID: 501, Type: "deploy.recorded", Write: "POST /api/v1/deploys", SocketsOwed: 2}}}
	if got := mr.framesOf(commits, frames, 2); !reflect.DeepEqual(got, want) {
		t.Errorf("framesOf = %+v, want %+v", got, want)
	}
}

// TestEffectsFaultsNameTheEventTheSocketsMissed: the run's effects files of that run's frames.
// effects-faults.json, read back, names the missed event beside the count of missed frames, and
// effects.json, read back, judges effects.missed_frames and effects.out_of_order from the counts
// alone, as before the events were named.
func TestEffectsFaultsNameTheEventTheSocketsMissed(t *testing.T) {
	t.Parallel()
	mr, commits, frames := missedEventRun()
	dir := t.TempDir()
	writeEffectsFiles(dir, mr.effects(1, commits, mr.framesOf(commits, frames, 2)), time.Unix(0, 100), newLogger("test", io.Discard))
	read := func(name string, into any) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, into); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	var faults effectsFaults
	read(effectsFaultsFile, &faults)
	want := effectsFrameFaults{Count: 2, LastFrameAt: "1970-01-01T00:00:00.000000051Z", EventCount: 1,
		Events: []effectsMissedEvent{{EventID: 501, Type: "deploy.recorded", Write: "POST /api/v1/deploys", SocketsOwed: 2}}}
	if !reflect.DeepEqual(faults.MissedFrames, want) {
		t.Errorf("%s's missed_frames = %+v, want %+v", effectsFaultsFile, faults.MissedFrames, want)
	}
	var input effectsInput
	read(effectsInputFile, &input)
	if state, v := effectsState(t, input, measureEffectsMissed); state != measureFail || v != 2 {
		t.Errorf("effects.missed_frames read back from %s is %s at %g, want a fail at 2", effectsInputFile, state, v)
	}
	if state, v := effectsState(t, input, measureEffectsOrder); state != measurePass || v != 0 {
		t.Errorf("effects.out_of_order read back from %s is %s at %g, want a pass at 0", effectsInputFile, state, v)
	}
}
