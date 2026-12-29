package reuse

import (
	"encoding/json"
	"strings"
	"testing"
)

func ranDecision(name string, reason Reason) Decision {
	return Decision{Unit: Unit{Kind: UnitTest, Name: []string{"//pkg:target", "pkg", name}}, Reason: reason}
}

func reusedDecision(name string) Decision {
	unit := Unit{Kind: UnitTest, Name: []string{"//pkg:target", "pkg", name}}
	rec := NewRecord(unit, Result{Kind: ResultPass}, "run-old", "commit-old", "full-suite", nil, true)
	return Decision{Unit: unit, Reuse: true, Record: &rec, Reason: ReasonReused}
}

func testReport() Report {
	return Report{
		Run:    "run-9",
		Commit: "0123456789",
		Decisions: []Decision{
			reusedDecision("TestA"),
			ranDecision("TestB", ReasonNoRecord),
			ranDecision("TestC", ReasonAnswerDiffers),
			ranDecision("TestD", ReasonNoRecord),
		},
		Audited: []Unit{{Kind: UnitTest, Name: []string{"//pkg:target", "pkg", "TestA"}}},
	}
}

func TestReportCountsEachReason(t *testing.T) {
	t.Parallel()
	counts := testReport().Counts()
	for reason, want := range map[Reason]int{
		ReasonReused:        1,
		ReasonNoRecord:      2,
		ReasonAnswerDiffers: 1,
	} {
		if counts[reason] != want {
			t.Fatalf("Counts[%q] = %d, want %d", reason, counts[reason], want)
		}
	}
	if len(counts) != 3 {
		t.Fatalf("Counts holds %d reasons, want 3", len(counts))
	}
}

func TestReportTextNamesEveryUnitThatRanWithItsReason(t *testing.T) {
	t.Parallel()
	text := testReport().Text()
	for _, want := range []string{
		"run run-9 at commit 0123456789",
		"1 unit reused, 3 ran",
		"reused: 1",
		"no record: 2",
		"an answer differs: 1",
		"test|//pkg:target|pkg|TestB: no record",
		"test|//pkg:target|pkg|TestC: an answer differs",
		"audited: 1",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("Text is missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "TestA: ") {
		t.Fatalf("Text names the reused unit among those that ran:\n%s", text)
	}
}

func TestReportSaysWhenItExaminedNoUnit(t *testing.T) {
	t.Parallel()
	const wantNote = "this run examined no unit"
	empty := Report{Run: "run-9", Commit: "0123456789"}
	if !strings.Contains(empty.Text(), wantNote) {
		t.Fatalf("the text of a report with no decision does not say so:\n%s", empty.Text())
	}
	data, err := empty.JSON()
	if err != nil {
		t.Fatalf("JSON: %v", err)
	}
	var got struct {
		Examined int    `json:"examined"`
		Note     string `json:"note"`
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("JSON does not parse: %v", err)
	}
	if got.Examined != 0 || got.Note != wantNote {
		t.Fatalf("JSON of a report with no decision = %+v, want examined 0 and the note %q", got, wantNote)
	}
}

func TestReportJSONHoldsTheRunTheCountsAndEachDecision(t *testing.T) {
	t.Parallel()
	report := testReport()
	data, err := report.JSON()
	if err != nil {
		t.Fatalf("JSON: %v", err)
	}
	var got struct {
		Run       string         `json:"run"`
		Commit    string         `json:"commit"`
		Examined  int            `json:"examined"`
		Reused    int            `json:"reused"`
		Ran       int            `json:"ran"`
		Counts    map[Reason]int `json:"counts"`
		Decisions []Decision     `json:"decisions"`
		Audited   []Unit         `json:"audited"`
		Note      string         `json:"note"`
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("JSON does not parse: %v", err)
	}
	if got.Run != "run-9" || got.Commit != "0123456789" {
		t.Fatalf("JSON names run %q commit %q", got.Run, got.Commit)
	}
	if got.Examined != 4 || got.Reused != 1 || got.Ran != 3 {
		t.Fatalf("JSON counts examined=%d reused=%d ran=%d, want 4, 1 and 3", got.Examined, got.Reused, got.Ran)
	}
	if got.Counts[ReasonNoRecord] != 2 {
		t.Fatalf("JSON counts %q %d times, want 2", ReasonNoRecord, got.Counts[ReasonNoRecord])
	}
	if len(got.Decisions) != 4 || got.Decisions[0].Record == nil || got.Decisions[0].Record.Run != "run-old" {
		t.Fatalf("JSON holds %d decisions, the first %+v", len(got.Decisions), got.Decisions[0])
	}
	if len(got.Audited) != 1 {
		t.Fatalf("JSON holds %d audited units, want 1", len(got.Audited))
	}
	if got.Note != "" {
		t.Fatalf("JSON of a report with decisions holds the note %q", got.Note)
	}
}

func TestReportJSONIsTheSameBytesEachTime(t *testing.T) {
	t.Parallel()
	report := testReport()
	first, err := report.JSON()
	if err != nil {
		t.Fatalf("JSON: %v", err)
	}
	second, err := report.JSON()
	if err != nil {
		t.Fatalf("JSON: %v", err)
	}
	if string(first) != string(second) {
		t.Fatalf("two calls gave different bytes:\n%s\n%s", first, second)
	}
	if !strings.HasPrefix(string(first), `{"run":"run-9","commit":"0123456789","examined":4`) {
		t.Fatalf("JSON does not open with the run, the commit and the count examined:\n%s", first)
	}
}
