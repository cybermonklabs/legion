package main

import (
	"context"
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
	judge := func(args ...string) error {
		err := judgeCommand(context.Background(), append([]string{"-step", absent}, args...), nil, loggingPacing{})
		var exit exitStatusError
		if !errors.As(err, &exit) || exit.status != exitJudgeUsage {
			t.Errorf("judge %v ends with %v, want exit %d for a flag it refused", args, err, exitJudgeUsage)
		}
		return err
	}
	for _, c := range []struct {
		command       string
		run           func(...string) error
		flag, subject string
	}{
		{"restore", restore, "-accept-dump", "2026-12-19T03:00:00Z"},
		{"copy", copyDump, "-accept-dump", "2026-12-19T03:00:00Z"},
		{"judge", judge, "-accept-copy-age", "copy-1"},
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

// TestAnAcceptedExceptionIsNeitherAPassNorTheRunsFailure holds a run whose dump was 61.5 hours old
// at the build's start and whose copy was ready 30 hours before the run, and which meets every other
// line, to the ten-times floors. Each exception takes its own line alone out of the run's fails, for
// the snapshot or the copy id it names and no other, and marks it as an exception at its true value;
// a line that fails with no exception still fails the run.
func TestAnAcceptedExceptionIsNeitherAPassNorTheRunsFailure(t *testing.T) {
	t.Parallel()
	const dumpReason, copyReason = "no newer dump exists", "the copy took two days to prove"
	aged := func() judgeInput {
		in := tenfoldLoad()
		ready := winStart.Add(-30 * time.Hour)
		built := ready.Add(-6 * time.Hour)
		snapshot := built.Add(-61*time.Hour - 30*time.Minute)
		in.Copy = &copyFacts{CopyID: "copy-1", Multiple: 10, SourceKind: copySourceDump, SnapshotTime: &snapshot, BuildStartedAt: &built, ReadyAt: &ready}
		return in
	}
	acceptDump := func(in *judgeInput, off time.Duration) {
		in.Copy.AcceptedDump = &acceptedDump{SnapshotTime: in.Copy.SnapshotTime.Add(off), AgeHours: 61.5, Reason: dumpReason}
	}
	dumpLine, copyLine := measureCopySnapshotToBuild, measureRunReadyToStart
	for _, c := range []struct {
		name     string
		change   func(*judgeInput)
		accepted []string
		failed   []string
	}{
		{"no exception", func(*judgeInput) {}, nil, []string{dumpLine, copyLine}},
		{"the dump's", func(in *judgeInput) { acceptDump(in, 0) }, []string{dumpLine}, []string{copyLine}},
		{"another snapshot's", func(in *judgeInput) { acceptDump(in, time.Second) }, nil, []string{dumpLine, copyLine}},
		{"the copy's", func(in *judgeInput) { in.AcceptCopyAge = &acceptedCopyAge{"copy-1", copyReason} }, []string{copyLine}, []string{dumpLine}},
		{"another copy's", func(in *judgeInput) { in.AcceptCopyAge = &acceptedCopyAge{"copy-2", copyReason} }, nil, []string{dumpLine, copyLine}},
		{"both", func(in *judgeInput) {
			acceptDump(in, 0)
			in.AcceptCopyAge = &acceptedCopyAge{"copy-1", copyReason}
		}, []string{dumpLine, copyLine}, nil},
		{"both, and a short send", func(in *judgeInput) {
			acceptDump(in, 0)
			in.AcceptCopyAge = &acceptedCopyAge{"copy-1", copyReason}
			in.Load.Sent = in.Load.Offered * 94 / 100
		}, []string{dumpLine, copyLine}, []string{measureLoadSentOverOffered}},
	} {
		in := aged()
		c.change(&in)
		ms := loadMeasures(in)
		wantCode := exitAllPass
		if len(c.failed) > 0 {
			wantCode = exitFailed
		}
		if code, named := reportExit(ms); code != wantCode || !slices.Equal(named, c.failed) {
			t.Errorf("%s: the run exits %d naming %v, want %d naming %v", c.name, code, named, wantCode, c.failed)
		}
		for id, want := range map[string]struct {
			hours  float64
			reason string
		}{dumpLine: {61.5, dumpReason}, copyLine: {30, copyReason}} {
			m := measureByID(t, ms, id)
			state := measureFail
			if slices.Contains(c.accepted, id) {
				state = measureAcceptedException
			}
			if m.State != state || !m.Gated || m.Value == nil || *m.Value != want.hours || strings.Contains(m.Reason, want.reason) != (state == measureAcceptedException) {
				t.Errorf("%s: %s is %+v, want a gated %s at %g h, giving the exception's reason only where it is taken", c.name, id, m, state, want.hours)
			}
		}
	}

	in := tenfoldLoad()
	in.Copy.CopyID = "copy-1"
	acceptDump(&in, 0)
	in.AcceptCopyAge = &acceptedCopyAge{"copy-1", copyReason}
	for _, id := range []string{dumpLine, copyLine} {
		if m := measureByID(t, loadMeasures(in), id); m.State != measurePass {
			t.Errorf("within its limit %s is %+v, want the pass it is without the exception", id, m)
		}
	}
}

// TestTheJudgeWritesAnAcceptedExceptionIntoItsReport assembles and judges a step whose copy.json
// records an accepted dump, naming that copy's id for its age. REPORT.md and report.json give both
// lines as accepted exceptions with their true hours and reasons, and the judge's refusal names
// neither line. Judged with another copy's id, the copy's age fails and is named.
func TestTheJudgeWritesAnAcceptedExceptionIntoItsReport(t *testing.T) {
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
	judge := func(copyID string) (string, report, string) {
		t.Helper()
		out := t.TempDir()
		err := runJudge([]string{"-step", dir, "-out", out, "-floors", floorsTenfold, "-accept-copy-age", copyID, "-accept-copy-age-reason", "the copy took two days to prove"})
		var exit exitStatusError
		if !errors.As(err, &exit) || exit.status != exitFailed {
			t.Fatalf("judge answered %v, want exit 1 for the fixture's load below the floors", err)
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
		return string(md), rep, err.Error()
	}
	md, rep, refusal := judge("copy-1")
	for _, want := range []struct {
		id, row, reason string
		hours           float64
	}{
		{measureCopySnapshotToBuild, "| copy.snapshot_to_build_hours | accepted_exception | 61.5 h | <= 24 |", "no newer dump exists", 61.5},
		{measureRunReadyToStart, "| run.ready_to_start_hours | accepted_exception | 30 h | <= 24 |", "the copy took two days to prove", 30},
	} {
		at := strings.Index(md, want.row)
		if at < 0 {
			t.Errorf("REPORT.md holds no row %q", want.row)
		} else if row, _, _ := strings.Cut(md[at:], "\n"); !strings.Contains(row, want.reason) {
			t.Errorf("REPORT.md's row %q does not give the reason %q", row, want.reason)
		}
		if m := measureByID(t, rep.Measures, want.id); m.State != measureAcceptedException || *m.Value != want.hours {
			t.Errorf("report.json gives %s as %+v, want an accepted exception at %g h", want.id, m, want.hours)
		}
		if strings.Contains(refusal, want.id) {
			t.Errorf("the judge's refusal %q names %s, which an exception accepts", refusal, want.id)
		}
	}
	md, _, refusal = judge("copy-2")
	if !strings.Contains(md, "| run.ready_to_start_hours | fail | 30 h |") || !strings.Contains(refusal, measureRunReadyToStart) {
		t.Errorf("with another copy's id the judge's refusal is %q, want %s failed and named", refusal, measureRunReadyToStart)
	}
}

// TestACopyOfAScrubbedDumpIsAsOldAsItsOwnRestore judges a copy restored, ten days after production's
// snapshot, from the dump of a copy that was itself restored two hours after that snapshot. Its age is
// the ten days, an accepted exception with the restore's reason. Every copy of that dump holds one copy_id,
// so -accept-copy-age takes this one by its copy_id and its restore's start, and by neither its copy_id
// alone nor another restore's start.
func TestACopyOfAScrubbedDumpIsAsOldAsItsOwnRestore(t *testing.T) {
	t.Parallel()
	const dumpReason, copyReason = "the month's one dump", "the copy took two days to prove"
	dir := judgeInputFixture(t)
	writeJudgeStepJSON(t, dir, "meta.json", metaFile{Step: "tenfold", Start: winStart, WindowStart: winStart, WindowEnd: winStart.Add(30 * time.Minute)})
	ready := winStart.Add(-30 * time.Hour)
	built := ready.Add(-36*time.Hour + 475791*time.Microsecond)
	snapshot := built.Add(-240 * time.Hour)
	first := snapshot.Add(2 * time.Hour)
	writeJudgeStepJSON(t, dir, copyRecordFile, copyRecord{Schema: copySchema, CopyID: "copy-1", Multiple: 10, ReadyAt: &ready, Source: copySource{
		Kind: copySourceDump, SnapshotTime: snapshot, BuildStartedAt: built,
		AcceptedDump: &acceptedDump{SnapshotTime: snapshot, AgeHours: 240, Reason: dumpReason},
		ScrubbedDump: &scrubbedDump{DumpPrefix: "scrubbed-1", ManifestSHA256: "aa", DumpedAt: first.Add(6 * time.Hour), FirstBuildStartedAt: first},
	}})
	if err := runJudgeInput([]string{"-step", dir}); err != nil {
		t.Fatalf("judge-input: %v", err)
	}
	own := "copy-1@" + built.UTC().Format(time.RFC3339Nano)
	for _, c := range []struct {
		accept string
		state  measureState
	}{
		{own, measureAcceptedException},
		{"copy-1", measureFail},
		{"copy-1@" + first.UTC().Format(time.RFC3339Nano), measureFail},
	} {
		out := t.TempDir()
		err := runJudge([]string{"-step", dir, "-out", out, "-floors", floorsTenfold, "-accept-copy-age", c.accept, "-accept-copy-age-reason", copyReason})
		if exit := (exitStatusError{}); !errors.As(err, &exit) || exit.status != exitFailed {
			t.Fatalf("judge answered %v, want exit 1 for the fixture's load below the floors", err)
		}
		raw, err := os.ReadFile(filepath.Join(out, reportFile))
		if err != nil {
			t.Fatal(err)
		}
		var rep report
		if err := json.Unmarshal(raw, &rep); err != nil {
			t.Fatal(err)
		}
		if m := measureByID(t, rep.Measures, measureCopySnapshotToBuild); m.State != measureAcceptedException || m.Value == nil || *m.Value != 240 || !strings.Contains(m.Reason, dumpReason) {
			t.Errorf("-accept-copy-age %s: the copy's age at its build is %+v, want an accepted exception at its own restore's 240 h with the restore's reason", c.accept, m)
		}
		m := measureByID(t, rep.Measures, measureRunReadyToStart)
		if m.State != c.state || m.Value == nil || *m.Value != 30 {
			t.Errorf("-accept-copy-age %s: the copy's age at the run is %+v, want %s at 30 h", c.accept, m, c.state)
		}
		if c.state == measureFail && !strings.Contains(m.Reason, own) {
			t.Errorf("-accept-copy-age %s: the refused exception's reason %q does not name the copy as %s", c.accept, m.Reason, own)
		}
	}
}
