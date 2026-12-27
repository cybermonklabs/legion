package envoyload

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestStoredDiscardLogsRequireCompleteTypedRecords(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 0, 1, 0, 0, time.UTC)
	record := StoredDiscard{At: at, MachineID: "machine-0", ProcessID: "41", SessionID: "load-session-0", StreamID: "stream-a", StreamSeq: 7,
		Subject: "notifications.agent.load-session-0", StoredAt: at.Add(-time.Second), Delivered: 2, AckSent: true}
	data := discardTestLine(record)
	for _, row := range []struct {
		name string
		data []byte
		bad  bool
	}{
		{"complete", data, false},
		{"unrelated", []byte("not a selected discard\n"), false},
		{"truncated newline", data[:len(data)-1], true},
		{"truncated JSON", append(slices.Clone(data[:len(data)-5]), '\n'), true},
		{"missing ack", []byte(strings.Replace(string(data), `"ack_sent":true,`, "", 1)), true},
		{"null ack", []byte(strings.Replace(string(data), `"ack_sent":true`, `"ack_sent":null`, 1)), true},
		{"string sequence", []byte(strings.Replace(string(data), `"stream_seq":7`, `"stream_seq":"7"`, 1)), true},
		{"missing process", []byte(strings.Replace(string(data), `"process_id":"41",`, "", 1)), true},
		{"duplicate field", []byte(strings.Replace(string(data), `"stream_seq":7`, `"stream_seq":8,"stream_seq":7`, 1)), true},
		{"wrong level", []byte(strings.Replace(string(data), `"level":"INFO"`, `"level":"DEBUG"`, 1)), true},
		{"inconsistent ack", []byte(strings.Replace(string(data), `"error":""`, `"error":"ack failed"`, 1)), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := parseStoredDiscards(ProgramLog{InstanceID: "listener-0", Data: row.data})
			if (err != nil) != row.bad {
				t.Fatalf("parse = %+v, %v; bad=%v", got, err, row.bad)
			}
			if !row.bad && row.name == "complete" && (len(got) != 1 || got[0].InstanceID != "listener-0" || got[0].ProcessID != "41" || got[0].Delivered != 2 || !got[0].AckSent) {
				t.Fatalf("lost process, identity, attempt or acknowledgement: %+v", got)
			}
		})
	}
}

func discardTestLine(record StoredDiscard) []byte {
	data, err := json.Marshal(struct {
		Level   string `json:"level"`
		Message string `json:"msg"`
		StoredDiscard
	}{Level: "INFO", Message: storedDiscardMessage, StoredDiscard: record})
	if err != nil {
		panic(err)
	}
	return append(data, '\n')
}

func TestDropFaultReconcilesLogsWithoutChangingIndependentLoss(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		change  func(*faultCut, *[]StoredDiscard)
		bad     bool
		matched int
	}{
		{"retry is one selected identity", nil, false, 1},
		{"retry repairs an earlier ack failure", func(_ *faultCut, logs *[]StoredDiscard) { (*logs)[0].AckSent = false; (*logs)[0].Error = "ack failed" }, false, 1},
		{"missing logs retain loss", func(_ *faultCut, logs *[]StoredDiscard) { *logs = nil }, true, 0},
		{"log only proves no loss", func(c *faultCut, _ *[]StoredDiscard) {
			c.Lost = nil
			c.Counts.Lost = 0
			c.Counts.Delivered = 100
			c.Frames = append(c.Frames, FrameTranscript{SessionID: "s0", StreamID: "stream-a", StreamSeq: 2, ReceivedAt: c.SettledAt})
		}, true, 0},
		{"wrong stream", func(_ *faultCut, logs *[]StoredDiscard) {
			for i := range *logs {
				(*logs)[i].StreamID = "stream-b"
			}
		}, true, 0},
		{"wrong subject", func(_ *faultCut, logs *[]StoredDiscard) {
			for i := range *logs {
				(*logs)[i].Subject = "notifications.agent.someone-else"
			}
		}, true, 0},
		{"wrong stored time", func(_ *faultCut, logs *[]StoredDiscard) {
			for i := range *logs {
				(*logs)[i].StoredAt = (*logs)[i].StoredAt.Add(time.Nanosecond)
			}
		}, true, 0},
		{"ack error is no settled floor", func(_ *faultCut, logs *[]StoredDiscard) {
			for i := range *logs {
				(*logs)[i].AckSent = false
				(*logs)[i].Error = "ack failed"
			}
		}, true, 0},
		{"wrong recipient identity", func(_ *faultCut, logs *[]StoredDiscard) {
			for i := range *logs {
				(*logs)[i].SessionID = "someone-else"
			}
		}, true, 0},
		{"collateral loss stays visible", func(c *faultCut, _ *[]StoredDiscard) {
			c.Lost = append(c.Lost, c.Eligible[2])
			c.Frames = slices.DeleteFunc(c.Frames, func(f FrameTranscript) bool { return f.StreamSeq == 3 })
			c.Counts.Lost++
			c.Counts.Delivered--
		}, false, 1},
		{"a holder receipt through a linked role forward is delivered", func(c *faultCut, _ *[]StoredDiscard) {
			c.Stored[2].Role = "reviewer"
			c.Stored[2].RoleForwards = &RoleFrameForward{SessionID: "s0", StreamSeq: 101}
			for i := range c.Frames {
				if c.Frames[i].StreamSeq == 3 {
					c.Frames[i].StreamSeq = 101
				}
			}
		}, false, 1},
		{"late receipt invalidates selected loss", func(c *faultCut, _ *[]StoredDiscard) {
			c.Frames = append(c.Frames, FrameTranscript{SessionID: "s0", StreamID: "stream-a", StreamSeq: 2, Subject: c.Lost[0].Subject, StoredAt: c.Lost[0].StoredAt, ReceivedAt: c.WorkloadStoppedAt.Add(time.Second)})
		}, true, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			e, _, _ := newEventTestContext(t, 1)
			at := e.now()
			cut := faultCut{StreamID: "stream-a", MeasuredFrom: at, WorkloadStoppedAt: at.Add(10 * time.Second), SettledAt: at.Add(12 * time.Second), ComparisonCutAt: at.Add(13 * time.Second),
				Counts: StorageToReceiptSummary{Stored: 100, Eligible: 100, Delivered: 99, Lost: 1}}
			for i := range 100 {
				d := LostDelivery{SessionID: "s0", StreamSeq: uint64(i + 1), Subject: "notifications.agent.s0", StoredAt: at.Add(time.Duration(i) * time.Millisecond)}
				cut.Eligible = append(cut.Eligible, d)
				cut.Stored = append(cut.Stored, StoredMessage{StreamSeq: d.StreamSeq, Subject: d.Subject, StoredAt: d.StoredAt})
				if i == 1 {
					cut.Lost = append(cut.Lost, d)
				} else {
					cut.Frames = append(cut.Frames, FrameTranscript{SessionID: d.SessionID, StreamID: "stream-a", StreamSeq: d.StreamSeq, Subject: d.Subject, StoredAt: d.StoredAt, ReceivedAt: at.Add(time.Second)})
				}
			}
			logs := []StoredDiscard{{InstanceID: "r1", At: at.Add(time.Second), MachineID: "m1", ProcessID: "41", SessionID: "s0", StreamID: "stream-a", StreamSeq: 2, Subject: cut.Lost[0].Subject, StoredAt: cut.Lost[0].StoredAt, Delivered: 1, AckSent: true}}
			logs = append(logs, logs[0])
			logs[1].Delivered = 2
			if row.change != nil {
				row.change(&cut, &logs)
			}
			before, _ := json.Marshal(cut)
			e.Faults = &FaultContext{DropBuild: func(int) (any, error) { return []string{dropBuildTag}, nil }, DropStreamID: func(context.Context) (string, error) { return "stream-a", nil }, ReadListenerDiscards: func(context.Context) ([]StoredDiscard, error) { return logs, nil }}
			fault, err := startPlantedFault(e, ScheduledEvent{Name: "drop_after_storage"})
			if err != nil {
				t.Fatal(err)
			}
			if err := fault.arm(context.Background()); err != nil {
				t.Fatal(err)
			}
			err = fault.finalize(context.Background(), cut)
			if (err != nil) != row.bad {
				t.Errorf("finalize = %v; bad=%v", err, row.bad)
			}
			record := fault.record()
			if record.Fields["lost"] != cut.Counts.Lost || record.Fields["matched_lost"] != row.matched {
				t.Errorf("comparison: %+v", record.Fields)
			}
			if len(logs) > 0 && record.Fields["dropped"] != 1 {
				t.Errorf("repeated selected tuple counted as %v distinct drops, want 1", record.Fields["dropped"])
			}
			after, _ := json.Marshal(cut)
			if string(before) != string(after) {
				t.Fatal("injector evidence changed independent accounting")
			}
		})
	}

	t.Run("the full half-open window keeps delayed attempts and excludes ramp and end", func(t *testing.T) {
		e, _, _ := newEventTestContext(t, 1)
		start := e.now()
		end, settled, cutAt := start.Add(time.Minute), start.Add(2*time.Minute), start.Add(3*time.Minute)
		cut := faultCut{StreamID: "stream-a", MeasuredFrom: start, WorkloadStoppedAt: end, SettledAt: settled, ComparisonCutAt: cutAt,
			Counts:   StorageToReceiptSummary{Stored: 2, Eligible: 2, Lost: 2},
			Stored:   []StoredMessage{{StreamSeq: 2, Subject: "notifications.agent.s0", StoredAt: start}, {StreamSeq: 3, Subject: "notifications.agent.s0", StoredAt: end.Add(-time.Nanosecond)}},
			Eligible: []LostDelivery{{SessionID: "s0", StreamSeq: 2, Subject: "notifications.agent.s0", StoredAt: start}, {SessionID: "s0", StreamSeq: 3, Subject: "notifications.agent.s0", StoredAt: end.Add(-time.Nanosecond)}}}
		cut.Lost = slices.Clone(cut.Eligible)
		logs := []StoredDiscard{}
		for i, storedAt := range []time.Time{start.Add(-time.Nanosecond), start, end.Add(-time.Nanosecond), end} {
			logs = append(logs, StoredDiscard{InstanceID: "r0", MachineID: "m0", ProcessID: "41", SessionID: "s0", StreamID: "stream-a", StreamSeq: uint64(i + 1),
				Subject: "notifications.agent.s0", StoredAt: storedAt, At: settled, Delivered: 1, AckSent: true})
		}
		late := logs[1]
		late.Delivered, late.At = 2, cutAt.Add(time.Nanosecond)
		logs = append(logs, late)
		comparison, err := reconcileStoredDiscards(cut, logs)
		if err != nil || comparison.Dropped != 2 || comparison.DiscardedAttempts != 2 || comparison.MatchedLost != 2 || len(comparison.OutsideWindow) != 2 || len(comparison.AfterCut) != 1 {
			t.Fatalf("half-open storage window: %+v (%v)", comparison, err)
		}
	})
}

func TestDropFaultRefusesMissingEvidenceBeforeArming(t *testing.T) {
	t.Parallel()
	for _, faults := range []*FaultContext{nil, {DropBuild: func(int) (any, error) { return nil, errors.New("missing envoyharnessdrop") }, DropStreamID: func(context.Context) (string, error) { return "a", nil }, ReadListenerDiscards: func(context.Context) ([]StoredDiscard, error) { return nil, nil }}} {
		e, _, _ := newEventTestContext(t, 1)
		e.Faults = faults
		f, err := startPlantedFault(e, ScheduledEvent{Name: "drop_after_storage"})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.arm(context.Background()); err == nil {
			t.Fatal("armed without tagged build evidence")
		}
		if f.record().Fields["boundaries"].(faultBoundaries).ArmedAt != nil {
			t.Fatal("failed build check armed fault")
		}
	}
}
