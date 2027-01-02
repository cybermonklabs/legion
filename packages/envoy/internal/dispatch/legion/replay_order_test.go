package legion

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestReplayOrderLineage(t *testing.T) {
	t.Parallel()
	state := func(store, run string, seq int64) replayState {
		return replayState{storeID: store, run: run, seq: seq}
	}
	legacy := replayCursor{replayState: state("S", "A", 50)}
	positioned := replayCursor{replayState: state("S", "A", 200), streamSeq: 10}
	delivered := replayCursor{replayState: legacy.replayState, legacyPrefix: func() (uint64, error) { return 11, nil }}
	msg := replayTestMessage
	firstPart := msg(12, "S", "C", 201)
	firstPart.message.More = true
	for _, tc := range []struct {
		name          string
		cursor        replayCursor
		floor         *uint64
		snapshot      replayState
		retained      []replayMessage
		applied       []string
		left          []uint64
		warned        []replayRange
		through       uint64
		deferSnapshot bool
	}{
		{
			name:  "first discovery materializes the first publication below the floor",
			floor: new(uint64(20)), snapshot: state("S", "A", 3),
			retained: []replayMessage{msg(11, "S", "A", 1), msg(12, "S", "A", 3), msg(21, "S", "B", 4)},
			applied:  []string{"11:S/A1", "12:S/A3"}, left: []uint64{21}, through: 20,
		},
		{
			name:     "three stores after a positioned cursor",
			cursor:   replayCursor{replayState: state("A", "run-a", 50), streamSeq: 10},
			snapshot: state("C", "run-c", 2),
			retained: []replayMessage{
				msg(10, "A", "run-a", 50), msg(11, "A", "run-a", 51), msg(12, "B", "run-b", 1),
				msg(13, "B", "run-b", 2), msg(14, "C", "run-c", 1), msg(15, "C", "run-c", 2),
				msg(16, "D", "run-d", 1), msg(17, "C", "run-c", 3),
			},
			applied: []string{"11:A/run-a51", "12:B/run-b1", "13:B/run-b2", "14:C/run-c1", "15:C/run-c2"},
			left:    []uint64{16, 17}, through: 15,
		},
		{
			name:     "three stores after a retained cursor match",
			cursor:   replayCursor{replayState: state("A", "run-a", 50)},
			snapshot: state("C", "run-c", 1),
			retained: []replayMessage{
				msg(9, "B", "earlier-run-b", 5), msg(10, "A", "run-a", 50),
				msg(11, "B", "run-b", 1), msg(12, "C", "run-c", 1),
			},
			applied: []string{"11:B/run-b1", "12:C/run-c1"}, through: 12,
		},
		{
			name:   "three stores split by the original floor",
			cursor: replayCursor{replayState: state("A", "run-a", 50)},
			floor:  new(uint64(11)), snapshot: state("C", "run-c", 1),
			retained: []replayMessage{
				msg(11, "B", "run-b", 1), msg(12, "B", "run-b", 2), msg(13, "C", "run-c", 1),
			},
			applied: []string{"12:B/run-b2", "13:C/run-c1"}, warned: []replayRange{{from: 11, through: 11}}, through: 13,
		},
		{
			name: "three stores resume after committing the intermediate store",
			cursor: replayCursor{
				replayState: state("A", "run-a", 50), streamSeq: 12,
				counters: []replayCounter{{StoreID: "B", Run: "run-b", StateSeq: 1}},
			},
			snapshot: state("C", "run-c", 1),
			retained: []replayMessage{
				msg(11, "A", "run-a", 50), msg(12, "B", "run-b", 1), msg(13, "B", "run-b", 1),
				msg(14, "B", "run-b", 2), msg(15, "C", "run-c", 1), msg(16, "C", "run-c", 2),
			},
			applied: []string{"14:B/run-b2", "15:C/run-c1"}, left: []uint64{16}, through: 15,
		},
		{
			name: "three stores resume after committing the snapshot sequence",
			cursor: replayCursor{
				replayState: state("A", "run-a", 50), streamSeq: 15,
				counters: []replayCounter{{StoreID: "C", Run: "run-c", StateSeq: 2}},
			},
			snapshot: state("C", "run-c", 2),
			retained: []replayMessage{
				msg(16, "B", "run-b", 3), msg(17, "C", "run-c", 2), msg(18, "C", "run-c", 3),
			},
			left: []uint64{16, 18}, through: 15,
		},
		{
			name:     "missing snapshot leaves a later store above the floor",
			cursor:   replayCursor{replayState: state("A", "run-a", 50), streamSeq: 10},
			floor:    new(uint64(11)),
			snapshot: state("C", "run-c", 1),
			retained: []replayMessage{msg(12, "D", "run-d", 1)},
			left:     []uint64{12}, through: 11,
		},
		{
			name:     "missing snapshot run leaves a later same-store run above the floor",
			cursor:   positioned,
			floor:    new(uint64(12)),
			snapshot: state("S", "A", 201),
			retained: []replayMessage{msg(13, "S", "B", 202)},
			left:     []uint64{13}, through: 12,
		},
		{
			name:     "missing snapshot run keeps a cursor-run move above the floor",
			cursor:   positioned,
			floor:    new(uint64(12)),
			snapshot: state("S", "B", 202),
			retained: []replayMessage{msg(13, "S", "A", 201)},
			applied:  []string{"13:S/A201"}, through: 13,
		},
		{
			name:     "missing snapshot run keeps a split transaction that starts at the floor",
			cursor:   positioned,
			floor:    new(uint64(12)),
			snapshot: state("S", "B", 204),
			retained: []replayMessage{firstPart, msg(13, "S", "C", 202)},
			applied:  []string{"12:S/C201+13:S/C202"}, through: 13,
		},
		{
			name:     "missing snapshot preserves earlier stores proved by the floor and snapshot run",
			cursor:   replayCursor{replayState: state("A", "run-a", 50), streamSeq: 10},
			floor:    new(uint64(11)),
			snapshot: state("C", "run-c", 2),
			retained: []replayMessage{
				msg(11, "B", "run-b", 1), msg(12, "B", "run-b", 2),
				msg(13, "C", "run-c", 1), msg(15, "D", "run-d", 1),
			},
			applied: []string{"11:B/run-b1", "12:B/run-b2", "13:C/run-c1"},
			left:    []uint64{15}, through: 13,
		},
		{
			name:   "third run and gap do not replace the baseline counter",
			cursor: positioned, snapshot: state("S", "B", 50),
			retained: []replayMessage{msg(11, "S", "A", 202), msg(12, "S", "C", 1), msg(13, "S", "B", 48), msg(14, "S", "B", 49), msg(15, "S", "B", 50), msg(16, "S", "B", 51)},
			applied:  []string{"11:S/A202", "12:S/C1", "13:S/B48", "14:S/B49", "15:S/B50"}, left: []uint64{16}, through: 15,
		},
		{
			name:   "third run with higher counter precedes the physical snapshot",
			cursor: positioned, snapshot: state("S", "B", 50),
			retained: []replayMessage{msg(11, "S", "A", 202), msg(12, "S", "C", 51), msg(13, "S", "B", 48), msg(14, "S", "B", 49), msg(15, "S", "B", 50), msg(16, "S", "D", 1)},
			applied:  []string{"11:S/A202", "12:S/C51", "13:S/B48", "14:S/B49", "15:S/B50"}, left: []uint64{16}, through: 15,
		},
		{
			name:   "a lower snapshot-run message also places the preceding third run",
			cursor: positioned, snapshot: state("S", "B", 50),
			retained: []replayMessage{msg(11, "S", "C", 51), msg(12, "S", "B", 49)},
			applied:  []string{"11:S/C51", "12:S/B49"}, through: 12,
		},
		{
			name:   "a later duplicate cannot replace the saved stream anchor",
			cursor: positioned, snapshot: state("T", "B", 2),
			retained: []replayMessage{msg(11, "T", "B", 1), msg(12, "S", "A", 200), msg(13, "U", "C", 1), msg(14, "S", "A", 202), msg(15, "T", "B", 2)},
			applied:  []string{"11:T/B1", "13:U/C1", "14:S/A202", "15:T/B2"}, through: 15,
		},
		{
			name:   "same store newer run without a retained boot",
			cursor: legacy, snapshot: state("S", "B", 56),
			retained: []replayMessage{msg(11, "S", "B", 54), msg(13, "S", "B", 56)},
			applied:  []string{"11:S/B54", "13:S/B56"}, through: 13,
		},
		{
			name:   "same store next boot places the third run after the cursor",
			cursor: legacy, snapshot: state("S", "B", 54),
			retained: []replayMessage{replayTestBoot(11, "S", "B", 51), msg(12, "S", "C", 1), msg(13, "S", "B", 54)},
			applied:  []string{"11:S/B51", "12:S/C1", "13:S/B54"}, through: 13,
		},
		{
			name:   "snapshot run identifies a lower counter on the same store",
			cursor: legacy, snapshot: state("S", "B", 33),
			retained: []replayMessage{replayTestBoot(11, "S", "B", 30), msg(12, "S", "B", 31), msg(13, "S", "B", 33), msg(14, "S", "C", 34)},
			applied:  []string{"11:S/B30", "12:S/B31", "13:S/B33"}, left: []uint64{14}, through: 13,
		},
		{
			name:   "changed store after floor with another run in its prefix",
			cursor: legacy, floor: new(uint64(12)), snapshot: state("T", "B", 6),
			retained: []replayMessage{msg(11, "T", "B", 1), msg(12, "T", "B", 2), msg(13, "T", "B", 3), msg(14, "T", "C", 1), msg(15, "T", "B", 6)},
			applied:  []string{"13:T/B3", "14:T/C1", "15:T/B6"}, warned: []replayRange{{from: 11, through: 12}}, through: 15,
		},
		{
			name:   "a successful empty stream observation orders a changed store",
			cursor: legacy, floor: new(uint64(0)), snapshot: state("T", "B", 2),
			retained: []replayMessage{msg(1, "T", "B", 1), msg(2, "T", "B", 2)},
			applied:  []string{"1:T/B1", "2:T/B2"}, through: 2,
		},
		{
			name:   "failed floor reports exact ranges across gaps in project history",
			cursor: legacy, snapshot: state("T", "B", 5),
			retained: []replayMessage{msg(11, "T", "B", 1), msg(13, "T", "B", 2), msg(15, "T", "B", 4), msg(16, "T", "B", 5)},
			warned:   []replayRange{{from: 11, through: 11}, {from: 13, through: 13}, {from: 15, through: 16}}, through: 16,
		},
		{
			name:   "retained exact baseline clears the restored prefix",
			cursor: legacy, floor: new(uint64(13)), snapshot: state("S", "A", 51),
			retained: []replayMessage{msg(11, "S", "Y", 49), msg(12, "S", "Z", 41), msg(13, "S", "Z", 47), msg(14, "S", "Z", 48), msg(15, "S", "A", 49), msg(16, "S", "A", 50), msg(17, "S", "A", 51)},
			applied:  []string{"17:S/A51"}, through: 17,
		},
		{
			name:   "lower message of the cursor run does not clear a restore warning",
			cursor: legacy, snapshot: state("S", "D", 52),
			retained: []replayMessage{msg(11, "S", "B", 30), msg(12, "S", "B", 31), msg(13, "S", "A", 49), msg(14, "S", "C", 45), replayTestBoot(15, "S", "D", 51), msg(16, "S", "D", 52)},
			applied:  []string{"15:S/D51", "16:S/D52"}, warned: []replayRange{{from: 14, through: 14}}, through: 16,
		},
		{
			name:   "the first floor orders other runs of the snapshot store",
			cursor: legacy, floor: new(uint64(10)), snapshot: state("S", "A", 51),
			retained: []replayMessage{msg(11, "S", "Z", 48), msg(12, "S", "Z", 49), msg(13, "S", "A", 51)},
			applied:  []string{"11:S/Z48", "12:S/Z49", "13:S/A51"}, through: 13,
		},
		{
			name:   "counter drops after the exact baseline",
			cursor: legacy, floor: new(uint64(11)), snapshot: state("S", "B", 49),
			retained: []replayMessage{msg(11, "S", "A", 50), msg(12, "S", "B", 48), msg(13, "S", "B", 49)},
			applied:  []string{"12:S/B48", "13:S/B49"}, through: 13,
		},
		{
			name:   "the first floor places the restored snapshot run without an exact cursor anchor",
			cursor: legacy, floor: new(uint64(10)), snapshot: state("S", "B", 49),
			retained: []replayMessage{msg(9, "S", "A", 47), msg(11, "S", "B", 48), msg(12, "S", "B", 49)},
			applied:  []string{"11:S/B48", "12:S/B49"}, through: 12,
		},
		{
			name:   "the retry floor alone cannot place the restored snapshot run",
			cursor: legacy, floor: new(uint64(12)), snapshot: state("S", "B", 49),
			retained: []replayMessage{msg(9, "S", "A", 47), msg(11, "S", "B", 48), msg(12, "S", "B", 49)},
			warned:   []replayRange{{from: 11, through: 12}}, through: 12,
		},
		{
			name:   "a lower snapshot without an observable reset boundary warns",
			cursor: legacy, snapshot: state("S", "C", 33),
			retained: []replayMessage{msg(11, "S", "B", 30), msg(12, "S", "B", 31), msg(13, "S", "C", 33)},
			warned:   []replayRange{{from: 11, through: 13}}, through: 13,
		},
		{
			name:   "recent delivery places a missing baseline before a verified retained prefix",
			cursor: delivered, snapshot: state("S", "A", 52),
			retained: []replayMessage{msg(11, "S", "C", 45), msg(12, "S", "A", 51), msg(13, "S", "A", 52)},
			applied:  []string{"11:S/C45", "12:S/A51", "13:S/A52"}, through: 13,
		},
		{
			name:   "unverified delivery leaves a counter reset unplaced without an anchor",
			cursor: legacy, floor: new(uint64(20)), snapshot: state("S", "A", 52),
			retained: []replayMessage{msg(11, "S", "C", 45), msg(12, "S", "D", 44), msg(13, "S", "A", 51), msg(14, "S", "A", 52)},
			applied:  []string{"13:S/A51", "14:S/A52"}, warned: []replayRange{{from: 12, through: 12}}, through: 20,
		},
		{
			name:   "a different snapshot run does not place a lower earlier message",
			cursor: legacy, snapshot: state("S", "B", 52),
			retained: []replayMessage{msg(11, "S", "C", 45), msg(12, "S", "B", 51), msg(13, "S", "B", 52)},
			applied:  []string{"12:S/B51", "13:S/B52"}, warned: []replayRange{{from: 11, through: 11}}, through: 13,
		},
		{
			name:   "a retained lower cursor-run message places the earlier third run before the baseline",
			cursor: legacy, floor: new(uint64(20)), snapshot: state("S", "A", 52),
			retained: []replayMessage{msg(11, "S", "C", 45), msg(12, "S", "A", 49), msg(13, "S", "A", 51), msg(14, "S", "A", 52)},
			applied:  []string{"13:S/A51", "14:S/A52"}, through: 20,
		},
		{
			name:   "snapshot cannot cross a message that is left for delivery",
			cursor: positioned, floor: new(uint64(20)), snapshot: state("T", "B", 4),
			retained: []replayMessage{msg(11, "T", "B", 3), msg(13, "T", "B", 5), msg(14, "S", "A", 202), msg(15, "T", "B", 6)},
			applied:  []string{"11:T/B3"}, left: []uint64{13, 14, 15}, through: 12, deferSnapshot: true,
		},
		{
			name:   "a duplicate delivery and a duplicate counter cannot regress state",
			cursor: positioned, snapshot: state("S", "B", 48),
			retained: []replayMessage{msg(10, "S", "A", 200), msg(11, "S", "A", 202), msg(11, "S", "A", 202), msg(12, "S", "C", 1), msg(13, "S", "A", 202), msg(14, "S", "B", 48)},
			applied:  []string{"11:S/A202", "12:S/C1", "14:S/B48"}, through: 14,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := replayTestRun(t, tc.cursor, tc.floor, tc.snapshot, tc.retained)
			if !slices.Equal(got.applied, tc.applied) || !slices.Equal(got.left, tc.left) || !slices.Equal(got.warned, tc.warned) {
				t.Fatalf("applied %v, left %v, warned %v, want %v, %v, %v", got.applied, got.left, got.warned, tc.applied, tc.left, tc.warned)
			}
			if got.result.streamSeq != tc.through || got.result.deferSnapshot != tc.deferSnapshot {
				t.Fatalf("result %+v, want stream sequence %d, defer snapshot %v", got.result, tc.through, tc.deferSnapshot)
			}
			if len(tc.left) != 0 && got.result.leftFrom != tc.left[0] {
				t.Fatalf("first left sequence %d, want %d", got.result.leftFrom, tc.left[0])
			}
		})
	}
}

func TestReplayOrderRestartKeepsTheOriginalFloorAndSkipsTheCommittedPrefix(t *testing.T) {
	t.Parallel()
	current := replayCursor{replayState: replayState{storeID: "S", run: "A", seq: 50}}
	snapshot := replayState{storeID: "T", run: "B", seq: 10}
	retained := []replayMessage{
		replayTestMessage(11, "T", "B", 1),
		replayTestMessage(12, "T", "B", 2),
		replayTestMessage(13, "T", "B", 3),
		replayTestMessage(14, "T", "B", 4),
		replayTestMessage(15, "T", "B", 5),
		replayTestMessage(16, "T", "B", 6),
		replayTestMessage(17, "T", "B", 7),
		replayTestMessage(18, "T", "B", 8),
		replayTestMessage(19, "T", "B", 9),
	}
	want := []string{"11:T/B1", "12:T/B2", "13:T/B3", "14:T/B4", "15:T/B5", "16:T/B6", "17:T/B7", "18:T/B8", "19:T/B9"}
	floor := new(uint64(10))
	for _, tc := range []struct {
		name    string
		through uint64
		want    []string
	}{
		{name: "held read was cut before any commit", want: want},
		{name: "intake restarts after three replay commits", through: 13, want: want[3:]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resumed := current
			resumed.streamSeq = tc.through
			got := replayTestRun(t, resumed, floor, snapshot, retained)
			if !slices.Equal(got.applied, tc.want) || len(got.warned) != 0 || got.result.streamSeq != 19 || got.result.leftFrom != 0 {
				t.Fatalf("restarted replay %+v, want history %v, no WARN and checkpoint 19", got, tc.want)
			}
		})
	}
	control := replayTestRun(t, current, new(uint64(19)), snapshot, retained)
	if len(control.applied) != 0 || !slices.Equal(control.warned, []replayRange{{from: 11, through: 19}}) {
		t.Fatalf("using the later request floor gave %+v, want only WARN 11 through 19", control)
	}
}

func TestReplayOrderThirdRunRestart(t *testing.T) {
	t.Parallel()
	control := errors.New("stop before the snapshot")
	current := replayCursor{replayState: replayState{storeID: "S", run: "A", seq: 200}, streamSeq: 10}
	snapshot := replayState{storeID: "S", run: "B", seq: 50}
	retained := []replayMessage{
		replayTestMessage(11, "S", "A", 202),
		replayTestMessage(12, "S", "C", 1),
		replayTestMessage(13, "S", "B", 48),
		replayTestMessage(14, "S", "B", 49),
		replayTestMessage(15, "S", "B", 50),
		replayTestMessage(16, "S", "B", 51),
	}
	var committed []uint64
	_, err := orderReplay(current, nil, snapshot, replayTestScan(retained), replaySink{apply: func(tx replayTransaction) error {
		stream := tx.messages[len(tx.messages)-1].streamSeq
		if stream == 14 {
			return control
		}
		committed = append(committed, stream)
		return nil
	}})
	if !errors.Is(err, control) || !slices.Equal(committed, []uint64{11, 12, 13}) {
		t.Fatalf("interrupted replay committed %v and returned %v, want [11 12 13] and the stop error", committed, err)
	}
	current.streamSeq = committed[len(committed)-1]
	got := replayTestRun(t, current, nil, snapshot, retained)
	if !slices.Equal(got.applied, []string{"14:S/B49", "15:S/B50"}) || !slices.Equal(got.left, []uint64{16}) ||
		len(got.warned) != 0 || got.result.streamSeq != 15 || got.result.deferSnapshot {
		t.Fatalf("resumed replay %+v, want B49 and B50, position 15, and B51 left to delivery", got)
	}
}

func TestReplayOrderSplitTransactions(t *testing.T) {
	t.Parallel()
	current := replayCursor{replayState: replayState{storeID: "S", run: "A", seq: 50}, streamSeq: 10}
	part := func(stream uint64, run string, seq int64) replayMessage {
		msg := replayTestMessage(stream, "S", run, seq)
		msg.message.More = true
		return msg
	}
	for _, tc := range []struct {
		name     string
		snapshot int64
		retained []replayMessage
		applied  []string
		left     []uint64
		through  uint64
	}{
		{
			name:     "retained split applied as one transaction, missing tail flushes only once",
			snapshot: 56,
			retained: []replayMessage{part(11, "A", 51), replayTestMessage(12, "S", "A", 52), part(13, "C", 1), replayTestMessage(15, "S", "A", 55), replayTestMessage(16, "S", "A", 56)},
			applied:  []string{"11:S/A51+12:S/A52", "13:S/C1", "15:S/A55", "16:S/A56"}, through: 16,
		},
		{
			name:     "leave every part of a transaction that crosses the snapshot",
			snapshot: 52,
			retained: []replayMessage{replayTestMessage(11, "S", "A", 51), part(12, "A", 52), replayTestMessage(13, "S", "A", 53)},
			applied:  []string{"11:S/A51"}, left: []uint64{12, 13}, through: 11,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := replayState{storeID: "S", run: "A", seq: tc.snapshot}
			got := replayTestRun(t, current, nil, snapshot, tc.retained)
			if !slices.Equal(got.applied, tc.applied) || !slices.Equal(got.left, tc.left) || len(got.warned) != 0 || got.result.streamSeq != tc.through {
				t.Fatalf("replay %+v, want applied %v, left %v, checkpoint %d and no WARN", got, tc.applied, tc.left, tc.through)
			}
		})
	}
}

func TestReplayOrderPropagatesScanAndSinkErrors(t *testing.T) {
	t.Parallel()
	failure := errors.New("cannot read or write replay")
	current := replayCursor{replayState: replayState{storeID: "S", run: "A", seq: 1}}
	snapshot := replayState{storeID: "S", run: "B", seq: 3}
	called := false
	failScan := func(_ uint64, visit func(replayMessage) error) error {
		if err := visit(replayTestMessage(2, "S", "B", 2)); err != nil {
			return err
		}
		return failure
	}
	if _, err := orderReplay(current, nil, snapshot, failScan, replaySink{apply: func(replayTransaction) error {
		called = true
		return nil
	}}); !errors.Is(err, failure) || called {
		t.Fatalf("preflight scan error=%v apply=%t, want scan error before any apply", err, called)
	}
	scan := replayTestScan([]replayMessage{replayTestMessage(2, "S", "B", 2), replayTestMessage(3, "S", "B", 3)})
	count := 0
	if _, err := orderReplay(current, nil, snapshot, scan, replaySink{apply: func(replayTransaction) error {
		count++
		return failure
	}}); !errors.Is(err, failure) || count != 1 {
		t.Fatalf("apply error=%v calls=%d, want one failed apply", err, count)
	}
}

type replayTestResult struct {
	result  replayResult
	applied []string
	left    []uint64
	warned  []replayRange
}

func replayTestRun(t *testing.T, current replayCursor, floor *uint64, snapshot replayState, retained []replayMessage) replayTestResult {
	t.Helper()
	var got replayTestResult
	result, err := orderReplay(current, floor, snapshot, replayTestScan(retained), replaySink{
		apply: func(tx replayTransaction) error {
			var parts []string
			for _, item := range tx.messages {
				for seq := max(item.message.FirstSeq, tx.afterSeq+1); seq <= item.message.Seq; seq++ {
					parts = append(parts, fmt.Sprintf("%d:%s/%s%d", item.streamSeq, item.message.StateID, item.message.Run, seq))
				}
			}
			if len(parts) == 0 {
				t.Errorf("unexpected empty transaction at stream %d", tx.messages[0].streamSeq)
			}
			got.applied = append(got.applied, strings.Join(parts, "+"))
			return nil
		},
		leave: func(item replayMessage) error {
			got.left = append(got.left, item.streamSeq)
			return nil
		},
		warn: func(span replayRange) error {
			got.warned = append(got.warned, span)
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	got.result = result
	return got
}

func replayTestScan(messages []replayMessage) replayScan {
	return func(after uint64, visit func(replayMessage) error) error {
		for _, item := range messages {
			if item.streamSeq > after {
				if err := visit(item); err != nil {
					return err
				}
			}
		}
		return nil
	}
}

func replayTestMessage(stream uint64, store, run string, seq int64) replayMessage {
	return replayMessage{streamSeq: stream, message: stateMessage{StateMessageWire: StateMessageWire{
		StateID: store, Run: run, FirstSeq: seq, Seq: seq,
	}}}
}

func replayTestBoot(stream uint64, store, run string, seq int64) replayMessage {
	msg := replayTestMessage(stream, store, run, seq)
	msg.message.Events = []stateEvent{{StateEventWire: StateEventWire{Kind: eventBoot, Seq: seq}}}
	return msg
}
