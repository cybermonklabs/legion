package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTheVerdictRequiresTheExpectedRow(t *testing.T) {
	t.Parallel()
	read := fixture(t, "fail-marked.json")
	for _, row := range []string{"another row", "the sample's named", ""} {
		if got := judge(read, "TestSampleFailsNamed", expectation{Row: row}); got == "" {
			t.Errorf("accepted the sample marker for the different row %q", row)
		}
	}
}

// outcomeEvents writes structured events through the same reader as a captured go test run.
func outcomeEvents(t *testing.T, events []event) *reading {
	t.Helper()
	path := filepath.Join(t.TempDir(), "events.json")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	encoder := json.NewEncoder(file)
	for _, ev := range events {
		if err := encoder.Encode(ev); err != nil {
			_ = file.Close()
			t.Fatal(err)
		}
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	read, err := readReading(path)
	if err != nil {
		t.Fatal(err)
	}
	return read
}

func TestTheVerdictJudgesEachSubtest(t *testing.T) {
	t.Parallel()
	const parent = "TestTheRoomSpliceBesideVerbatimTextEqualsTheWholeRender"
	want := expect(parent, "base", "acceptance")
	baseEvents := func() []event {
		events := []event{{Action: "run", Test: parent}}
		for _, row := range want.Subtests {
			name := parent + "/" + strings.ReplaceAll(row, " ", "_")
			events = append(events,
				event{Action: "run", Test: name},
				event{Action: "output", Test: name, Output: "    edit_cost_test.go:1: EDITCOST-EXPECTED c-same-answers " + parent + "/" + row + ": expected failure\n"},
				event{Action: "fail", Test: name})
		}
		return append(events, event{Action: "pass", Test: parent + "/another_shape"}, event{Action: "fail", Test: parent})
	}
	for _, row := range []struct {
		name   string
		change func([]event) []event
		pass   bool
	}{
		{"only the named failures", func(events []event) []event { return events }, true},
		{"an unexpected failure", func(events []event) []event { events[len(events)-2].Action = "fail"; return events }, false},
		{"an unexpected skip", func(events []event) []event { events[len(events)-2].Action = "skip"; return events }, false},
		{"an expected child passes", func(events []event) []event { events[3].Action = "pass"; return events }, false},
		{"an expected child skips", func(events []event) []event { events[3].Action = "skip"; return events }, false},
		{"a missing marker", func(events []event) []event { events[2].Output = "unrelated failure\n"; return events }, false},
		{"a wrong marker row", func(events []event) []event {
			events[2].Output = "EDITCOST-EXPECTED c-same-answers another row\n"
			return events
		}, false},
		{"a missing child", func(events []event) []event { return append(events[:1], events[4:]...) }, false},
		{"a child panic", func(events []event) []event { events[2].Output = "panic: child failed\n"; return events }, false},
		{"the parent passes", func(events []event) []event { events[len(events)-1].Action = "pass"; return events }, false},
		{"the parent panics", func(events []event) []event {
			return append(events, event{Action: "output", Test: parent, Output: "panic: parent failed\n"})
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			read := outcomeEvents(t, row.change(baseEvents()))
			if got := judge(read, parent, want); (got == "") != row.pass {
				t.Fatalf("judge = %q, want accepted = %t", got, row.pass)
			}
		})
	}
	t.Run("a row name holding ': ' is matched whole", func(t *testing.T) {
		t.Parallel()
		const row = "folded labels: one definition deleted"
		colon := expectation{Row: parent, Subtests: []string{row}}
		events := func(marked string) []event {
			name := parent + "/" + strings.ReplaceAll(row, " ", "_")
			return []event{
				{Action: "run", Test: parent},
				{Action: "run", Test: name},
				{Action: "output", Test: name, Output: "    edit_cost_test.go:1: EDITCOST-EXPECTED c-same-answers " + parent + "/" + marked + ": Layout.Splice spliced \"a: b\"\n"},
				{Action: "fail", Test: name},
				{Action: "fail", Test: parent},
			}
		}
		if got := judge(outcomeEvents(t, events(row)), parent, colon); got != "" {
			t.Fatalf("judge = %q for the marker of the row %q", got, row)
		}
		for _, other := range []string{"folded labels", "folded labels: the two definitions reversed", "one definition deleted"} {
			if got := judge(outcomeEvents(t, events(other)), parent, colon); got == "" {
				t.Errorf("accepted the marker of the row %q for the row %q", other, row)
			}
		}
	})
	t.Run("the acceptance head and all its children pass", func(t *testing.T) {
		t.Parallel()
		events := baseEvents()
		for at := range events {
			if events[at].Action == "fail" {
				events[at].Action = "pass"
			}
		}
		headWant := expect(parent, "head", "acceptance")
		if got := judge(outcomeEvents(t, events), parent, headWant); got != "" {
			t.Fatal(got)
		}
		events[3].Action = "fail"
		if got := judge(outcomeEvents(t, events), parent, headWant); got == "" {
			t.Fatal("accepted a failing head subtest beneath a passing parent")
		}
	})
}

func TestTheReplayComparesTaskProgress(t *testing.T) {
	t.Parallel()
	for _, column := range []string{"tasks_done", "tasks_total", "tasks_version"} {
		t.Run(column, func(t *testing.T) {
			t.Parallel()
			for _, missing := range []bool{false, true} {
				base := replayRows("edmint-00000001", "edmint-00000002", seededCallout)
				head := replayRows("edmint-00000007", "edmint-00000008", seededCallout)
				one, two := 1, 2
				base[0].TasksDone, base[0].TasksTotal, base[0].TasksVersion = &one, &two, &one
				head[0].TasksDone, head[0].TasksTotal, head[0].TasksVersion = &one, &two, &one
				if err := replayCompare(io.Discard, replayFile(t, "base.jsonl", base...), replayFile(t, "equal.jsonl", head...)); err != nil {
					t.Fatalf("equal task progress: %v", err)
				}
				changed := &two
				if missing {
					changed = nil
				}
				switch column {
				case "tasks_done":
					head[0].TasksDone = changed
				case "tasks_total":
					changed = &one
					if missing {
						changed = nil
					}
					head[0].TasksTotal = changed
				case "tasks_version":
					head[0].TasksVersion = changed
				}
				err := replayCompare(io.Discard, replayFile(t, "base.jsonl", base...), replayFile(t, "head.jsonl", head...))
				if err == nil || !strings.Contains(err.Error(), "differ in "+column) {
					t.Fatalf("changed %s (missing=%t): got %v", column, missing, err)
				}
			}
		})
	}
}
