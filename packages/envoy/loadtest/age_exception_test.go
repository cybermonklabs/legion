package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestAnExceptionNeedsItsSubjectAndItsReason gives each command that takes an exception half of its
// pair, an empty reason and a reason of two lines: each is refused, naming the flag at fault,
// before the command reads its other inputs.
func TestAnExceptionNeedsItsSubjectAndItsReason(t *testing.T) {
	t.Parallel()
	absent := filepath.Join(t.TempDir(), "absent")
	dsnFile := credentialFileAt(t, "dsn", "postgres://dispatch@postgres.ns.svc:5432/dispatch")
	restore := func(args ...string) error {
		return runRestore(append([]string{"-dsn-file", absent, "-dump", absent, "-dump-prefix", "dumps/test/"}, args...))
	}
	copyDump := func(args ...string) error {
		_, _, err := parseCopyCLI(append([]string{"-dsn-file", dsnFile, "-target", "incluster", "-namespace", "ns", "-private-projects", "none", "-out", absent, "-multiple", "1"}, args...))
		return err
	}
	for _, c := range []struct {
		command       string
		run           func(...string) error
		flag, subject string
	}{
		{"restore", restore, "-accept-dump", "2026-12-19T03:00:00Z"},
		{"copy", copyDump, "-accept-dump", "2026-12-19T03:00:00Z"},
	} {
		for _, bad := range []struct {
			args  []string
			names string
		}{
			{[]string{c.flag, c.subject}, c.flag + "-reason"},
			{[]string{c.flag + "-reason", "why"}, "without " + c.flag},
			{[]string{c.flag, c.subject, c.flag + "-reason", " "}, c.flag + "-reason is empty"},
			{[]string{c.flag, "", c.flag + "-reason", "why"}, c.flag + " is empty"},
			{[]string{c.flag, c.subject, c.flag + "-reason", "one\ntwo"}, c.flag + "-reason is one line"},
		} {
			if err := c.run(bad.args...); err == nil || !strings.Contains(err.Error(), bad.names) {
				t.Errorf("%s %q answered %v, want a refusal saying %q", c.command, bad.args, err, bad.names)
			}
		}
	}
	if err := copyDump("-accept-dump", "yesterday", "-accept-dump-reason", "why"); err == nil || !strings.Contains(err.Error(), "-accept-dump") {
		t.Errorf("a snapshot that is no time answered %v, want a refusal naming -accept-dump", err)
	}
	if err := copyDump("-accept-dump", "2026-12-19T03:00:00Z", "-accept-dump-reason", "why"); err != nil {
		t.Errorf("a whole pair was refused: %v", err)
	}
}

// TestNoAgeOfADumpOrACopyChangesTheJudgesExit judges one load at ages of an hour and at ages of 61.5
// and 30 hours, with and without the ten-times floors: each age is a plain number, and the exit and
// the lines it names are the same. An accepted dump's reason stands beside the dump's age alone, and
// only where it was given for the copy's own snapshot.
func TestNoAgeOfADumpOrACopyChangesTheJudgesExit(t *testing.T) {
	t.Parallel()
	const reason = "no newer dump exists"
	aged := func(floors string, dump, copied time.Duration, accepted *time.Duration) []measure {
		in := tenfoldLoad()
		ready := winStart.Add(-copied)
		built := ready.Add(-6 * time.Hour)
		snapshot := built.Add(-dump)
		in.Floors = floors
		in.Copy = &copyFacts{CopyID: "copy-1", Multiple: 10, SourceKind: copySourceDump, SnapshotTime: &snapshot, BuildStartedAt: &built, ReadyAt: &ready}
		if accepted != nil {
			in.Copy.AcceptedDump = &acceptedDump{SnapshotTime: snapshot.Add(*accepted), AgeHours: dump.Hours(), Reason: reason}
		}
		return runJudgeMeasures(in)
	}
	for _, floors := range []string{"", floorsTenfold} {
		wantCode, wantNamed := reportExit(aged(floors, time.Hour, time.Hour, nil))
		for _, c := range []struct {
			name     string
			accepted *time.Duration
			reasoned bool
		}{{"no accepted dump", nil, false}, {"the copy's own snapshot accepted", new(time.Duration(0)), true}, {"another snapshot accepted", new(time.Second), false}} {
			ms := aged(floors, 61*time.Hour+30*time.Minute, 30*time.Hour, c.accepted)
			if code, named := reportExit(ms); code != wantCode || !slices.Equal(named, wantNamed) {
				t.Errorf("-floors %q, %s: the run exits %d naming %v, want %d naming %v as at ages of an hour", floors, c.name, code, named, wantCode, wantNamed)
			}
			ungatedValue(t, ms, measureCopySnapshotToBuild, 61.5)
			ungatedValue(t, ms, measureRunReadyToStart, 30)
			dump, copied := measureByID(t, ms, measureCopySnapshotToBuild), measureByID(t, ms, measureRunReadyToStart)
			if dump.Limit != nil || copied.Limit != nil || strings.Contains(dump.Reason, reason) != c.reasoned || strings.Contains(copied.Reason, reason) {
				t.Errorf("-floors %q, %s: the ages are %+v and %+v, want no limit, and the dump's reason beside its age alone: %t", floors, c.name, dump, copied, c.reasoned)
			}
		}
	}
}

// TestTheReportGivesBothAgesAndTheAcceptedDumpsReason assembles and judges a step whose copy.json
// records an accepted dump: REPORT.md and report.json give both ages with no limit, the dump's with
// its reason, and the judge's refusal names neither.
func TestTheReportGivesBothAgesAndTheAcceptedDumpsReason(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	writeJudgeStepJSON(t, dir, "meta.json", metaFile{Step: "tenfold", Start: winStart, WindowStart: winStart, WindowEnd: winStart.Add(30 * time.Minute)})
	ready := winStart.Add(-30 * time.Hour)
	built := ready.Add(-6 * time.Hour)
	snapshot := built.Add(-61*time.Hour - 30*time.Minute)
	writeJudgeStepJSON(t, dir, copyRecordFile, copyRecord{Schema: copySchema, CopyID: "copy-1", Multiple: 10, ReadyAt: &ready, Source: copySource{
		Kind: copySourceDump, SnapshotTime: snapshot, BuildStartedAt: built,
		AcceptedDump: &acceptedDump{SnapshotTime: snapshot, AgeHours: 61.5, Reason: "no newer dump exists"},
	}})
	if err := runJudgeInput([]string{"-step", dir}); err != nil {
		t.Fatalf("judge-input: %v", err)
	}
	out := t.TempDir()
	refusal := runJudge([]string{"-step", dir, "-out", out, "-floors", floorsTenfold})
	var exit exitStatusError
	if !errors.As(refusal, &exit) || exit.status != exitFailed {
		t.Fatalf("judge answered %v, want exit 1 for the fixture's load below the floors", refusal)
	}
	md, merr := os.ReadFile(filepath.Join(out, reportMarkdownFile))
	raw, rerr := os.ReadFile(filepath.Join(out, reportFile))
	if err := errors.Join(merr, rerr); err != nil {
		t.Fatal(err)
	}
	var rep report
	if err := json.Unmarshal(raw, &rep); err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct {
		id, row, reason string
		hours           float64
	}{
		{measureCopySnapshotToBuild, "| copy.snapshot_to_build_hours | pass (reported) | 61.5 h | — |", "no newer dump exists", 61.5},
		{measureRunReadyToStart, "| run.ready_to_start_hours | pass (reported) | 30 h | — |", "the copy ready at", 30},
	} {
		if _, rest, ok := strings.Cut(string(md), want.row); !ok {
			t.Errorf("REPORT.md holds no row %q", want.row)
		} else if row, _, _ := strings.Cut(rest, "\n"); !strings.Contains(row, want.reason) {
			t.Errorf("REPORT.md's row of %s ends %q, want it to say %q", want.id, row, want.reason)
		}
		ungatedValue(t, rep.Measures, want.id, want.hours)
		if strings.Contains(refusal.Error(), want.id) {
			t.Errorf("the judge's refusal %q names %s, which fails nothing", refusal, want.id)
		}
	}
}
