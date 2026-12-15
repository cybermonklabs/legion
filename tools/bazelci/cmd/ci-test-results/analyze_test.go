package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/bazelci/results"
)

// The keys of tools/bazelci/execlog's TestInputKeyGolden for the captured shapes these tests read.
const (
	flakyKey = "6b1078504f71446c82182b64936a87aa4194d1c685dcd528c4d0858c97d35d19"
	failKey  = "869d302189cca94bcc86fdff996cda67892c41be43472481f93599d1946f008c"
	passKey  = "4c61ed773506cf981b7a22d2be97be76dafed1bd13c0e6fc747cc80df79f31ba"
	otherKey = "0000000000000000000000000000000000000000000000000000000000000001"
	mainSHA  = "1111111111111111111111111111111111111111"
)

var windowEnd = time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)

// shape reads a captured shape of tools/bazelci/testdata/bazel into its invocation's rows.
func shape(t *testing.T, name string) results.Invocation {
	t.Helper()
	dir := filepath.Join("..", "..", "testdata", "bazel", name)
	events, err := os.Open(filepath.Join(dir, "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer events.Close()
	compact, err := os.Open(filepath.Join(dir, "execution-log.binpb.zst"))
	if err != nil {
		t.Fatal(err)
	}
	defer compact.Close()
	inv, err := results.Read(events, compact)
	if err != nil {
		t.Fatal(err)
	}
	return *inv
}

// relabel is inv with every row's label and key replaced, and its status where status is set.
func relabel(inv results.Invocation, label, key, status string) results.Invocation {
	inv.Rows = slices.Clone(inv.Rows)
	for i := range inv.Rows {
		inv.Rows[i].Result.Label, inv.Rows[i].Key = label, key
		if status != "" {
			inv.Rows[i].Status = status
		}
	}
	return inv
}

// window builds one rows file over the whole window from runs, each with its invocations.
type fakeRun struct {
	id          int64
	onMain      bool
	hoursBefore int
	// startsHoursBefore places the run's attempts that many hours before the window's end, where it
	// is not zero; they start a minute after the run's creation otherwise.
	startsHoursBefore int
	invocations       []results.Invocation
}

func window(runs ...fakeRun) *rowsFile {
	f := &rowsFile{Version: rowsVersion, Repository: "o/r", From: windowEnd.Add(-7 * 24 * time.Hour), Through: windowEnd, Complete: true, Unread: []unread{}}
	for _, r := range runs {
		facts := runFacts{ID: r.id, Attempt: 1, Event: "pull_request", HeadSHA: strings.Repeat("2", 40), CreatedAt: windowEnd.Add(-time.Duration(r.hoursBefore) * time.Hour), Read: "failed-jobs"}
		if r.onMain {
			facts.Event, facts.HeadSHA, facts.MainCommit, facts.MainBy, facts.Read = "schedule", mainSHA, mainSHA, "head", "whole"
		}
		starts := facts.CreatedAt.Add(time.Minute)
		if r.startsHoursBefore != 0 {
			starts = windowEnd.Add(-time.Duration(r.startsHoursBefore) * time.Hour)
		}
		f.Runs = append(f.Runs, facts)
		for i, inv := range r.invocations {
			// The captured shapes' attempts keep their order and spacing, moved to starts.
			inv.Rows = slices.Clone(inv.Rows)
			if len(inv.Rows) > 0 {
				first := slices.MinFunc(inv.Rows, func(a, b results.Row) int { return a.Start.Compare(b.Start) }).Start
				for j := range inv.Rows {
					inv.Rows[j].Start = starts.Add(inv.Rows[j].Start.Sub(first))
				}
			}
			f.Invocations = append(f.Invocations, invocationRows{Run: r.id, RunAttempt: 1, Artifact: r.id*100 + int64(i), ArtifactName: "bazel-bep-x-y-1", Invocation: inv})
		}
	}
	return f
}

func run(t *testing.T, files ...*rowsFile) *evidence {
	t.Helper()
	return runJoin(t, joinKey, files...)
}

func runJoin(t *testing.T, join string, files ...*rowsFile) *evidence {
	t.Helper()
	ev, err := analyze(files, analyzeOptions{repository: "o/r", from: windowEnd.Add(-7 * 24 * time.Hour), through: windowEnd, failure: windowEnd.Add(-24 * time.Hour), join: join})
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

func reasons(ev *evidence, target string) []string {
	var out []string
	for _, d := range ev.Diagnosis {
		if d.Target == target {
			out = append(out, d.Reason)
		}
	}
	return out
}

func failing(ev *evidence, target string) []mainFailure {
	var out []mainFailure
	for _, f := range ev.FailingOnMain {
		if f.Target == target {
			out = append(out, f)
		}
	}
	return out
}

func TestAFailAndAPassAtOneKeyOnMainIsOneEntry(t *testing.T) {
	t.Parallel()
	// The evidence attempt's pair: the flaky shape failed on its first attempt and passed on its
	// second, in one run on main.
	ev := run(t, window(fakeRun{id: 7, onMain: true, hoursBefore: 2, invocations: []results.Invocation{shape(t, "flaky")}}))
	if len(ev.Entries) != 1 {
		t.Fatalf("%d entries, want 1: %+v", len(ev.Entries), ev.Entries)
	}
	e := ev.Entries[0]
	if e.Target != "//:flaky_test" || e.InputKey != flakyKey || e.MainCommit != mainSHA || e.Failed.Result.Attempt != 1 || e.Passed.Result.Attempt != 2 ||
		e.Failed.Run != 7 || e.Passed.Run != 7 || !slices.Equal(e.ExcludedRuns, []int64{7}) || e.EvidenceEnd.IsZero() {
		t.Errorf("entry %+v, want //:flaky_test at its key, failed attempt 1 and passed attempt 2 of run 7, run 7 excluded", e)
	}
	if f := failing(ev, "//:flaky_test"); len(f) != 1 || f[0].InputKey != flakyKey || f[0].SinceRun != 7 {
		t.Errorf("failing on main: %+v, want //:flaky_test at its key since run 7 (a FLAKY target's failed attempt is a failure)", f)
	}
	if !ev.Complete || len(ev.Unread) != 0 {
		t.Errorf("complete %v, unread %v: a whole window read whole is complete", ev.Complete, ev.Unread)
	}
}

func TestAFailAtOneKeyAndAPassAtAnotherIsNoEntry(t *testing.T) {
	t.Parallel()
	files := window(
		// Main shows the failing key: the failure is on main.
		fakeRun{id: 1, onMain: true, hoursBefore: 30, invocations: []results.Invocation{shape(t, "failure")}},
		// The target passed, at another key.
		fakeRun{id: 2, onMain: true, hoursBefore: 20, invocations: []results.Invocation{relabel(shape(t, "cold"), "//:fail_test", otherKey, "")}},
		fakeRun{id: 3, hoursBefore: 5, invocations: []results.Invocation{shape(t, "failure")}},
	)
	ev := run(t, split(files, nil)...)
	if len(ev.Entries) != 0 {
		t.Errorf("entries %+v, want none: no pass at the failing key", ev.Entries)
	}
	if r := reasons(ev, "//:fail_test"); !slices.Equal(r, []string{"no executed pass at this key in the window"}) {
		t.Errorf("reasons %q, want one: no executed pass at this key", r)
	}
	if f := failing(ev, "//:fail_test"); len(f) != 1 || f[0].InputKey != failKey || f[0].SinceRun != 1 {
		t.Errorf("failing on main %+v, want //:fail_test at its key since run 1, the earliest", f)
	}
	// The control: a join by target alone lists the target, which is how a reader that ignored
	// keys would admit a real defect.
	control := runJoin(t, joinTarget, files)
	if len(control.Entries) != 1 || control.Entries[0].Target != "//:fail_test" || control.Control != "target-only-join" {
		t.Errorf("the target-only join gave %+v, want //:fail_test, marked as a control", control.Entries)
	}
}

func TestAFailAtAKeyNoRunOnMainShowsIsNoEntryAndNoFailureOnMain(t *testing.T) {
	t.Parallel()
	ev := run(t, window(
		fakeRun{id: 3, hoursBefore: 5, invocations: []results.Invocation{shape(t, "failure")}},
		// A pass at the key, off main.
		fakeRun{id: 4, hoursBefore: 4, invocations: []results.Invocation{relabel(shape(t, "cold"), "//:fail_test", failKey, "")}},
	))
	if len(ev.Entries) != 0 || len(failing(ev, "//:fail_test")) != 0 {
		t.Errorf("entries %+v, failing %+v; want neither: main never showed the key", ev.Entries, ev.FailingOnMain)
	}
	if r := reasons(ev, "//:fail_test"); !slices.Equal(r, []string{"no run on main shows this key"}) {
		t.Errorf("reasons %q", r)
	}
}

func TestAPassOfACutInvocationIsNoWitness(t *testing.T) {
	t.Parallel()
	cut := relabel(shape(t, "cold"), "//:fail_test", failKey, "")
	cut.Whole = false
	files := func(pass results.Invocation) *rowsFile {
		return window(
			fakeRun{id: 1, onMain: true, hoursBefore: 30, invocations: []results.Invocation{shape(t, "failure")}},
			fakeRun{id: 2, onMain: true, hoursBefore: 3, invocations: []results.Invocation{pass}},
			fakeRun{id: 3, hoursBefore: 2, invocations: []results.Invocation{shape(t, "failure")}},
		)
	}
	if ev := run(t, files(cut)); len(ev.Entries) != 0 {
		t.Errorf("entries %+v, want none: the only pass is of an invocation cut before BuildFinished", ev.Entries)
	}
	// The control: the same pass, of a whole invocation, is a witness.
	if ev := run(t, files(relabel(shape(t, "cold"), "//:fail_test", failKey, ""))); len(ev.Entries) != 1 {
		t.Errorf("entries %+v, want the confirmation the whole invocation's pass makes", ev.Entries)
	}
}

func TestACacheServedPassIsNoWitness(t *testing.T) {
	t.Parallel()
	served := relabel(shape(t, "remote-hit"), "//:fail_test", failKey, "")
	ev := run(t, window(
		fakeRun{id: 1, onMain: true, hoursBefore: 30, invocations: []results.Invocation{shape(t, "failure")}},
		fakeRun{id: 2, onMain: true, hoursBefore: 3, invocations: []results.Invocation{served}},
		fakeRun{id: 3, hoursBefore: 2, invocations: []results.Invocation{shape(t, "failure")}},
	))
	if len(ev.Entries) != 0 {
		t.Errorf("entries %+v, want none: the remote cache served the only pass", ev.Entries)
	}
}

func TestAResultWithAnUnknownKeyIsNoWitness(t *testing.T) {
	t.Parallel()
	unknown := shape(t, "flaky")
	for i := range unknown.Rows {
		unknown.Rows[i].Key, unknown.Rows[i].KeyReason = results.KeyUnknown, "its 2 candidate spawns give different keys"
	}
	ev := run(t, window(fakeRun{id: 7, onMain: true, hoursBefore: 2, invocations: []results.Invocation{unknown}}))
	if len(ev.Entries) != 0 || len(ev.FailingOnMain) != 0 {
		t.Errorf("entries %+v, failing %+v; want neither", ev.Entries, ev.FailingOnMain)
	}
	if r := reasons(ev, "//:flaky_test"); len(r) != 1 || !strings.HasPrefix(r[0], "its key is unknown: its 2 candidate spawns") {
		t.Errorf("reasons %q", r)
	}
}

func TestAFailureOfAnInvocationWhereMostActionsFailedIsNoWitness(t *testing.T) {
	t.Parallel()
	collapsed := shape(t, "flaky")
	collapsed.Executed, collapsed.Failed = 10, 9
	ev := run(t, window(fakeRun{id: 7, onMain: true, hoursBefore: 2, invocations: []results.Invocation{collapsed}}))
	if len(ev.Entries) != 0 || len(ev.FailingOnMain) != 0 {
		t.Errorf("entries %+v, failing %+v; want neither", ev.Entries, ev.FailingOnMain)
	}
	if r := reasons(ev, "//:flaky_test"); len(r) != 1 || r[0] != "9 of the 10 test actions its invocation executed did not pass (the 80% rule)" {
		t.Errorf("reasons %q", r)
	}
	// 8 of 10 is not more than 80%.
	collapsed.Failed = 8
	if ev := run(t, window(fakeRun{id: 7, onMain: true, hoursBefore: 2, invocations: []results.Invocation{collapsed}})); len(ev.Entries) != 1 {
		t.Errorf("8 of 10 failed: %d entries, want 1", len(ev.Entries))
	}
}

func TestTwoConfirmationsOfOneTargetAndKeyAreOneRow(t *testing.T) {
	t.Parallel()
	ev := run(t, window(
		fakeRun{id: 7, onMain: true, hoursBefore: 20, invocations: []results.Invocation{shape(t, "flaky")}},
		fakeRun{id: 8, onMain: true, hoursBefore: 2, invocations: []results.Invocation{shape(t, "flaky")}},
	))
	if len(ev.Entries) != 1 || len(ev.FailingOnMain) != 1 || ev.FailingOnMain[0].SinceRun != 7 {
		t.Errorf("entries %+v, failing %+v; want one of each, since run 7", ev.Entries, ev.FailingOnMain)
	}
	if n := len(reasons(ev, "//:flaky_test")); n != 2 {
		t.Errorf("%d diagnosed failures, want both", n)
	}
}

func TestTheKeyRowsRunIsExcluded(t *testing.T) {
	t.Parallel()
	ev := run(t, window(
		// Main shows the key in run 1, which neither failed nor passed in the window's last day.
		fakeRun{id: 1, onMain: true, hoursBefore: 100, invocations: []results.Invocation{relabel(shape(t, "remote-hit"), "//:flaky_test", flakyKey, "")}},
		fakeRun{id: 2, hoursBefore: 3, invocations: []results.Invocation{relabel(shape(t, "failure"), "//:flaky_test", flakyKey, "")}},
		fakeRun{id: 3, hoursBefore: 50, invocations: []results.Invocation{relabel(shape(t, "cold"), "//:flaky_test", flakyKey, "")}},
	))
	if len(ev.Entries) != 1 {
		t.Fatalf("entries %+v, want 1", ev.Entries)
	}
	if e := ev.Entries[0]; !slices.Equal(e.ExcludedRuns, []int64{1, 2, 3}) || e.KeyRow.Run != 1 || e.Failed.Run != 2 || e.Passed.Run != 3 {
		t.Errorf("entry %+v, want the key row's run 1 excluded beside the witnesses' runs 2 and 3", e)
	}
}

func TestSkippedAndForeignSourcesAreNamedAndLeaveTheEvidenceComplete(t *testing.T) {
	t.Parallel()
	f := window()
	f.Skipped = []unread{{Run: 5, Artifact: 51, Name: "bazel-bep-x-y-1", Reason: "its invocation: run 5 was cancelled, which stopped it, so it is no evidence"}}
	f.Foreign = []unread{{Run: 6, Artifact: 61, Name: "bazel-bep-x-y-2", Reason: `its directory "uncached" holds build events another tool wrote`}}
	ev := run(t, f)
	if !ev.Complete || len(ev.Unread) != 0 || len(ev.Skipped) != 1 || ev.Skipped[0].Artifact != 51 || len(ev.Foreign) != 1 || ev.Foreign[0].Artifact != 61 {
		t.Errorf("complete %v, unread %+v, skipped %+v, foreign %+v; want both named and the evidence complete", ev.Complete, ev.Unread, ev.Skipped, ev.Foreign)
	}
}

// split divides a window's rows into two readings at 24 hours before its end: the runs created
// before then, except those carried, in the reading before, and the rest in the newest reading.
func split(f *rowsFile, carried []int64) []*rowsFile {
	cut := windowEnd.Add(-24 * time.Hour)
	older := &rowsFile{Version: f.Version, Repository: f.Repository, From: f.From, Through: cut, Complete: true, Unread: []unread{}}
	newest := &rowsFile{Version: f.Version, Repository: f.Repository, From: cut, Through: f.Through, Complete: true, Unread: []unread{}}
	in := map[int64]*rowsFile{}
	for _, r := range f.Runs {
		to := newest
		if r.CreatedAt.Before(cut) && !slices.Contains(carried, r.ID) {
			to = older
		}
		to.Runs = append(to.Runs, r)
		in[r.ID] = to
	}
	for _, inv := range f.Invocations {
		in[inv.Run].Invocations = append(in[inv.Run].Invocations, inv)
	}
	return []*rowsFile{older, newest}
}

func TestTheFailureWindowIsTheFailedAttemptsOwnAndTheNewestReadingsRuns(t *testing.T) {
	t.Parallel()
	// A run created 30 hours before the end, which the reading before left pending, whose attempts
	// ran 2 hours before the end: its failure and the evidence attempt's pass confirm.
	late := run(t, split(window(fakeRun{id: 7, onMain: true, hoursBefore: 30, startsHoursBefore: 2, invocations: []results.Invocation{shape(t, "flaky")}}), []int64{7})...)
	if len(late.Entries) != 1 || len(late.Diagnosis) != 1 || !late.Diagnosis[0].Confirmed {
		t.Errorf("entries %+v, diagnosis %+v; want the carried run's failure confirmed", late.Entries, late.Diagnosis)
	}
	// Its attempts ran 26 hours before the end, before the reading before ended: the newest
	// reading read the run, so it judges them, and the failure confirms.
	carried := run(t, split(window(fakeRun{id: 7, onMain: true, hoursBefore: 30, startsHoursBefore: 26, invocations: []results.Invocation{shape(t, "flaky")}}), []int64{7})...)
	if len(carried.Entries) != 1 || len(carried.Diagnosis) != 1 || !carried.Diagnosis[0].Confirmed {
		t.Errorf("entries %+v, diagnosis %+v; want the carried run's early failure judged and confirmed", carried.Entries, carried.Diagnosis)
	}
	// The control: the same run read by the reading before is not judged again.
	if early := run(t, split(window(fakeRun{id: 7, onMain: true, hoursBefore: 30, startsHoursBefore: 26, invocations: []results.Invocation{shape(t, "flaky")}}), nil)...); len(early.Diagnosis) != 0 {
		t.Errorf("diagnosis %+v, want none for a run the reading before read", early.Diagnosis)
	}
}

func TestAnAttemptBeforeTheWindowGivesNoObservation(t *testing.T) {
	t.Parallel()
	// The earliest reading starts before the window: it covers the window's start, and its runs
	// created before the window are no part of the evidence.
	files := func(passHours int) *rowsFile {
		f := window(
			fakeRun{id: 1, onMain: true, hoursBefore: 100, invocations: []results.Invocation{relabel(shape(t, "remote-hit"), "//:fail_test", failKey, "")}},
			fakeRun{id: 2, onMain: true, hoursBefore: passHours, invocations: []results.Invocation{relabel(shape(t, "cold"), "//:fail_test", failKey, "")}},
			fakeRun{id: 3, hoursBefore: 3, invocations: []results.Invocation{shape(t, "failure")}},
			fakeRun{id: 4, onMain: true, hoursBefore: 180, invocations: []results.Invocation{relabel(shape(t, "failure"), "//:old_test", failKey, "")}},
		)
		f.From = windowEnd.Add(-200 * time.Hour)
		return f
	}
	old := run(t, files(180))
	if len(old.Entries) != 0 || len(failing(old, "//:old_test")) != 0 || !old.Complete {
		t.Errorf("entries %+v, failing %+v, complete %v; want no confirmation from a pass 180 hours old, no failure 180 hours old on main, and the window covered",
			old.Entries, old.FailingOnMain, old.Complete)
	}
	// The control: the same pass 160 hours before the end, inside the window, confirms.
	if inside := run(t, files(160)); len(inside.Entries) != 1 || inside.Entries[0].Passed.Run != 2 {
		t.Errorf("entries %+v, want the confirmation run 2's pass makes", inside.Entries)
	}
}

func TestAFailureBeforeTheLastDayIsOnMainButConfirmsNothing(t *testing.T) {
	t.Parallel()
	ev := run(t, split(window(fakeRun{id: 7, onMain: true, hoursBefore: 30, invocations: []results.Invocation{shape(t, "flaky")}}), nil)...)
	if len(ev.Entries) != 0 || len(ev.Diagnosis) != 0 || len(ev.FailingOnMain) != 1 {
		t.Errorf("entries %+v, diagnosis %+v, failing %+v; want only the failure on main", ev.Entries, ev.Diagnosis, ev.FailingOnMain)
	}
}

func TestAGapOrAnUnreadSourceMakesTheReadingIncomplete(t *testing.T) {
	t.Parallel()
	day := func(back int) *rowsFile {
		return &rowsFile{Version: rowsVersion, Repository: "o/r", From: windowEnd.Add(-time.Duration(back) * 24 * time.Hour), Through: windowEnd.Add(-time.Duration(back-1) * 24 * time.Hour), Complete: true}
	}
	var days []*rowsFile
	for back := 7; back >= 1; back-- {
		if back != 3 {
			days = append(days, day(back))
		}
	}
	ev := run(t, days...)
	if ev.Complete || len(ev.Unread) != 1 || !strings.HasPrefix(ev.Unread[0].Reason, "no rows of 2026-12-12T00:00:00Z..2026-12-13T00:00:00Z") {
		t.Errorf("complete %v, unread %+v; want the missing day named", ev.Complete, ev.Unread)
	}
	whole := append(days, day(3))
	whole[0].Unread = []unread{{Run: 5, Artifact: 6, Name: "bazel-bep-a-b-1", Reason: "expired"}}
	whole[0].Complete = false
	if ev := run(t, whole...); ev.Complete || len(ev.Unread) != 1 || ev.Unread[0].Artifact != 6 {
		t.Errorf("complete %v, unread %+v; want the interval's unread artifact", ev.Complete, ev.Unread)
	}
	overlap := append(slices.Clone(whole), day(3))
	if _, err := analyze(overlap, analyzeOptions{repository: "o/r", from: windowEnd.Add(-7 * 24 * time.Hour), through: windowEnd, failure: windowEnd.Add(-24 * time.Hour), join: joinKey}); err == nil {
		t.Error("two rows files of one day: no error")
	}
}

func TestARehearsalTakesItsCommitAsMains(t *testing.T) {
	t.Parallel()
	off := window(fakeRun{id: 7, hoursBefore: 2, invocations: []results.Invocation{shape(t, "flaky")}})
	if ev := run(t, off); len(ev.Entries) != 0 {
		t.Fatalf("off main: entries %+v, want none", ev.Entries)
	}
	ev, err := analyze([]*rowsFile{off}, analyzeOptions{repository: "o/r", from: windowEnd.Add(-7 * 24 * time.Hour), through: windowEnd,
		failure: windowEnd.Add(-24 * time.Hour), join: joinKey, assumed: []string{strings.Repeat("2", 40)}})
	if err != nil {
		t.Fatal(err)
	}
	if len(ev.Entries) != 1 || ev.Rehearsal == nil || ev.Entries[0].MainCommit != strings.Repeat("2", 40) {
		t.Errorf("entries %+v, rehearsal %+v; want one entry, marked as a rehearsal", ev.Entries, ev.Rehearsal)
	}
}
