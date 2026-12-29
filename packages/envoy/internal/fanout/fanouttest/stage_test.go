package fanouttest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

var stageDay = time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)

func at(minutes float64) time.Time {
	return stageDay.Add(time.Duration(minutes * float64(time.Minute)))
}

func writeRows(t *testing.T, path string, rows ...any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	for _, row := range rows {
		line, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

type stageFixture struct {
	dir      string
	inputs   StageInputs
	messages []map[string]any
}

const watched = "notifications.dispatch.issue.INFRA.INFRA-1"

// newStageFixture is a two-hour day with three sessions whose filters all match one subject:
// a listens from before the day under a mark that S later passes, and its unsubscribes narrow
// and then widen its topics; b's mark is older than S but a kept line follows it; c subscribes
// in the day and is reaped.
func newStageFixture(t *testing.T) *stageFixture {
	t.Helper()
	dir := t.TempDir()
	f := &stageFixture{dir: dir, inputs: StageInputs{
		Stream:     filepath.Join(dir, "stream"),
		Prepared:   filepath.Join(dir, "prepared"),
		Logs:       filepath.Join(dir, "logs"),
		Monitoring: filepath.Join(dir, "monitoring"),
		From:       stageDay,
		To:         at(120),
	}}
	for i, minutes := range []float64{5, 15, 25, 35, 45, 70} {
		f.messages = append(f.messages, map[string]any{
			"seq": 100 + i, "time": at(minutes), "subject": watched, "data_bytes": 900 + i,
			"header_names": []string{"Nats-Msg-Id"}, "source": "dispatch", "dead_letter": false, "role_forward": "",
		})
	}
	f.messages = append(f.messages, map[string]any{
		"seq": 106, "time": at(80), "subject": "notifications.github.o.r.pr.1.checks", "data_bytes": 1389,
		"header_names": []string{"Nats-Msg-Id"}, "source": "github", "dead_letter": false, "role_forward": "",
	})
	writeRows(t, filepath.Join(f.inputs.Stream, "stream-00000000000000000100-00000000000000000106.jsonl"), anyRows(f.messages)...)
	writeState(t, f.inputs.Stream, 100, 107)

	topics := func(s string) []string { return []string{"notifications.agent." + s, watched} }
	writeRows(t, filepath.Join(f.inputs.Prepared, "epochs.jsonl"),
		map[string]any{"epoch": 0, "session_id": "a", "topics": topics("a"), "refusal_only": false},
		map[string]any{"epoch": 1, "session_id": "b", "topics": topics("b"), "refusal_only": false},
		map[string]any{"epoch": 2, "session_id": "c", "topics": topics("c"), "refusal_only": false},
	)
	writeRows(t, filepath.Join(f.inputs.Prepared, "matches.jsonl"),
		map[string]any{"epoch": 0, "session_id": "a", "subject": watched},
		map[string]any{"epoch": 1, "session_id": "b", "subject": watched},
		map[string]any{"epoch": 2, "session_id": "c", "subject": watched},
	)
	writeRows(t, filepath.Join(f.inputs.Prepared, "lines.jsonl"),
		map[string]any{"kind": "subscribe", "pod": "p1", "session_id": "a", "timestamp": at(-30)},
		map[string]any{"kind": "subscribe", "pod": "p1", "session_id": "b", "timestamp": at(-180)},
		map[string]any{"kind": "kept", "pod": "p1", "session_id": "b", "timestamp": at(-170)},
		map[string]any{"kind": "subscribe", "pod": "p1", "session_id": "c", "timestamp": at(10)},
		map[string]any{"kind": "reaped", "pod": "p1", "session_id": "c", "timestamp": at(40)},
	)
	writeRows(t, filepath.Join(f.inputs.Prepared, "versions.jsonl"),
		map[string]any{"epoch": 0, "session_id": "a", "since": at(20), "until": at(30), "topics": []string{"notifications.agent.a"}, "subjects": []string{"notifications.agent.a"}},
		map[string]any{"epoch": 0, "session_id": "a", "since": at(30), "until": nil, "topics": topics("a"), "subjects": []string{"notifications.agent.a", watched}},
	)
	writeRows(t, filepath.Join(f.inputs.Prepared, "pods.jsonl"),
		map[string]any{"first_mark": at(-120), "pod": "p1"},
		map[string]any{"first_mark": at(3), "pod": "p2"},
	)
	writeRows(t, filepath.Join(f.inputs.Logs, "lifetime-2026-11-24T00-00-00Z.jsonl"),
		map[string]any{"timestamp": at(-120), "pod": "p1"},
		map[string]any{"timestamp": at(3), "pod": "p2"},
	)
	var entries []any
	for m := -130; m < 120; m++ {
		if m <= 5 {
			entries = append(entries, map[string]any{"minute": at(float64(m)), "pod": "p1", "lines": 10})
		}
		if m >= 3 {
			entries = append(entries, map[string]any{"minute": at(float64(m)), "pod": "p2", "lines": 10})
		}
	}
	writeRows(t, filepath.Join(f.inputs.Monitoring, "entries-2026-12-23T00-00-00Z.jsonl"), entries...)
	writeRows(t, filepath.Join(f.inputs.Monitoring, "gauge-envoy_active_sessions-2026-12-23T00-00-00Z.jsonl"))
	return f
}

func anyRows[T any](rows []T) []any {
	out := make([]any, len(rows))
	for i, row := range rows {
		out[i] = row
	}
	return out
}

func writeState(t *testing.T, dir string, first, end uint64) {
	t.Helper()
	state := map[string]any{"stream": "ENVOY_NOTIFICATIONS", "first_seq": first, "end_seq": end, "next_seq": end, "chunk": 10000}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func stageReplay(t *testing.T, in StageInputs) (StageReport, ReplayHeader, []ReplayRecord) {
	t.Helper()
	var out bytes.Buffer
	report, err := Stage(in, &out)
	if err != nil {
		t.Fatalf("Stage: %v", err)
	}
	var records []ReplayRecord
	header, _, err := ReadReplay(&out, func(r ReplayRecord) error {
		records = append(records, r)
		return nil
	})
	if err != nil {
		t.Fatalf("ReadReplay: %v", err)
	}
	return report, header, records
}

// describe writes each record as one line: a list entry as "list <minute> <session> <kind>
// <topics>", a message as "message <seq> to <sessions>".
func describe(header ReplayHeader, records []ReplayRecord) []string {
	var lines []string
	for _, r := range records {
		switch {
		case r.List != nil:
			lines = append(lines, fmt.Sprintf("list %g %s %s %s", r.List.Time.Sub(stageDay).Minutes(), r.List.Session, r.List.Kind, strings.Join(r.List.Topics, ",")))
		case r.Message != nil:
			var to []string
			for _, i := range r.Message.To {
				to = append(to, header.Sessions[i])
			}
			lines = append(lines, fmt.Sprintf("message %d to %s", r.Message.Seq, strings.Join(to, ",")))
		}
	}
	return lines
}

func TestStageGivesEachMessageTheSessionsTheListenerHadAndEachChangeAsAListEntryBeforeIt(t *testing.T) {
	_, header, records := stageReplay(t, newStageFixture(t).inputs)
	union := "notifications.agent.%s," + watched
	want := []string{
		fmt.Sprintf("list 0 a list "+union, "a"),
		fmt.Sprintf("list 0 b list "+union, "b"),
		"message 100 to a,b",
		fmt.Sprintf("list 10 c list "+union, "c"),
		"message 101 to a,b,c",
		"list 20 a list notifications.agent.a",
		"message 102 to b,c",
		fmt.Sprintf("list 30 a list "+union, "a"),
		"message 103 to a,b,c",
		"list 40 c own_end ",
		"message 104 to a,b",
		"list 66 a own_end ",
		"message 105 to b",
		"message 106 to ",
	}
	if got := describe(header, records); !slices.Equal(got, want) {
		t.Fatalf("replay:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestStageCountsTheCopiesOfTheUnionOfTopicsBesideTheCopiesOfEachVersion(t *testing.T) {
	report, _, _ := stageReplay(t, newStageFixture(t).inputs)
	if report.Messages != 7 || report.Copies != 13 || report.CopiesUnion != 14 || report.Sessions != 3 || report.Lists != 7 {
		t.Fatalf("report %+v: want 7 messages, 13 copies, 14 copies of the topics' union, 3 sessions and 7 list entries", report)
	}
	if report.LogFirstSeq != 100 || report.LogEndSeq != 107 {
		t.Fatalf("report names the log range [%d, %d), want [100, 107)", report.LogFirstSeq, report.LogEndSeq)
	}
	if got := report.CopiesUnionByFamily["dispatch"]; got != 14 {
		t.Fatalf("dispatch's copies of the topics' union: %d, want 14", got)
	}
}

func TestStageRefusesAStreamCopyThatMissesASequenceOfItsRange(t *testing.T) {
	f := newStageFixture(t)
	writeState(t, f.inputs.Stream, 100, 108)
	_, err := Stage(f.inputs, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "107") {
		t.Fatalf("Stage of a copy whose state names 108 sequences past its chunks: %v, want an error naming 107", err)
	}
}

func TestStageRefusesAChunkLineOutsideItsRange(t *testing.T) {
	f := newStageFixture(t)
	f.messages[3]["seq"] = 101
	writeRows(t, filepath.Join(f.inputs.Stream, "stream-00000000000000000100-00000000000000000106.jsonl"), anyRows(f.messages)...)
	_, err := Stage(f.inputs, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "101") {
		t.Fatalf("Stage of a chunk that holds 101 twice: %v, want an error naming 101", err)
	}
}

func TestReadReplayRefusesAFileWhoseEndCountsDiffer(t *testing.T) {
	var out bytes.Buffer
	if _, err := Stage(newStageFixture(t).inputs, &out); err != nil {
		t.Fatal(err)
	}
	dec, err := zstd.NewReader(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	staged, err := dec.DecodeAll(out.Bytes(), nil)
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(bytes.TrimSuffix(staged, []byte("\n")), []byte("\n"))
	cut := bytes.Join(append(slices.Clone(lines[:3]), lines[4:]...), []byte("\n"))
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = ReadReplay(bytes.NewReader(enc.EncodeAll(cut, nil)), func(ReplayRecord) error { return nil })
	if err == nil {
		t.Fatal("ReadReplay took a file that lost a record")
	}
}
