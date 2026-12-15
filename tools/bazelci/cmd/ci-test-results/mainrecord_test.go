package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/bazelci/results"
)

func TestTheRecordPublishesFailuresOnMainAndPermitsNoRetry(t *testing.T) {
	t.Parallel()
	ev := run(t, window(
		fakeRun{id: 1, onMain: true, hoursBefore: 100, invocations: []results.Invocation{relabel(shape(t, "remote-hit"), "//:flaky_test", flakyKey, "")}},
		fakeRun{id: 2, hoursBefore: 3, invocations: []results.Invocation{relabel(shape(t, "failure"), "//:flaky_test", flakyKey, "")}},
		fakeRun{id: 3, hoursBefore: 50, invocations: []results.Invocation{relabel(shape(t, "cold"), "//:flaky_test", flakyKey, "")}},
		fakeRun{id: 4, onMain: true, hoursBefore: 10, invocations: []results.Invocation{shape(t, "failure")}},
	))
	if len(ev.Entries) != 1 {
		t.Fatalf("evidence entries %+v, want the confirmation of //:flaky_test", ev.Entries)
	}
	ev.Skipped = []unread{{Run: 5, Reason: "cancelled"}, {Run: 6, Reason: "cancelled"}}
	ev.Foreign = []unread{{Run: 7, Reason: "uncached"}}
	r := project(ev, recordSource{Artifact: 90, CreatedAt: windowEnd.Add(3 * time.Hour), Run: 91, Attempt: 2})
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var generic map[string]json.RawMessage
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatal(err)
	}
	// A confirmation the evidence holds permits no retry: no owner is named for it.
	if string(generic["confirmed_flaky"]) != "[]" || string(generic["confirmed_cases"]) != "[]" || string(generic["version"]) != "1" {
		t.Errorf("confirmed_flaky %s, confirmed_cases %s and version %s, want [], [] and 1", generic["confirmed_flaky"], generic["confirmed_cases"], generic["version"])
	}
	// The record shows what complete did not wait for, beside what was read.
	if string(generic["invocations"]) != "4" || string(generic["skipped"]) != "2" || string(generic["foreign"]) != "1" {
		t.Errorf("invocations %s, skipped %s, foreign %s; want 4, 2 and 1", generic["invocations"], generic["skipped"], generic["foreign"])
	}
	want := []recordFailure{{Target: "//:fail_test", InputKey: failKey, SinceRun: 4}, {Target: "//:flaky_test", InputKey: flakyKey, SinceRun: 2}}
	if !slices.Equal(r.FailingOnMain, want) {
		t.Errorf("failing_on_main %+v, want %+v", r.FailingOnMain, want)
	}
	if !r.Complete || !r.ReadThrough.Equal(windowEnd) || !r.ReadFrom.Before(r.ReadThrough) || r.Evidence.Artifact != 90 {
		t.Errorf("complete %v, read %s..%s, evidence %+v", r.Complete, r.ReadFrom, r.ReadThrough, r.Evidence)
	}
}

// publish adds a run of workflow on branch and one artifact of it holding member as v.
func (f *fakeGitHub) publish(t *testing.T, run, artifact int64, workflow, branch, conclusion, name, member string, created time.Time, v any) {
	t.Helper()
	f.runs[run] = map[string]any{"id": run, "run_attempt": 1, "path": workflow, "event": "schedule", "head_branch": branch, "head_sha": strings.Repeat("a", 40),
		"status": "completed", "conclusion": conclusion, "created_at": created.Format(time.RFC3339),
		"repository": map[string]any{"id": 1, "full_name": "o/r"}, "head_repository": map[string]any{"id": 1, "full_name": "o/r"}}
	content, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	w, err := z.Create(member)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	f.archives[artifact] = buf.Bytes()
	f.artifacts[run] = append(f.artifacts[run], map[string]any{"id": artifact, "name": name, "size_in_bytes": buf.Len(), "expired": false,
		"created_at": created.Format(time.RFC3339), "workflow_run": map[string]any{"id": run, "head_branch": branch, "repository_id": 1, "head_repository_id": 1}})
}

func TestTheNewestEvidenceIsTheHighestPublishableCutoffAndTiesGoToTheHigherArtifact(t *testing.T) {
	t.Parallel()
	f := newFakeGitHub()
	day := func(n int) time.Time { return windowEnd.Add(time.Duration(n) * 24 * time.Hour) }
	evidenceAt := func(through time.Time) evidence {
		return evidence{Version: 1, Repository: "o/r", ReadFrom: through.Add(-7 * 24 * time.Hour), ReadThrough: through, FailuresFrom: through.Add(-24 * time.Hour)}
	}
	f.publish(t, 1, 11, dailyWorkflow, "main", "success", evidenceArtifact, evidenceMember, day(0).Add(time.Hour), evidenceAt(day(0)))
	// Two publications of one cutoff: the higher artifact id wins.
	f.publish(t, 2, 21, dailyWorkflow, "main", "success", evidenceArtifact, evidenceMember, day(1).Add(time.Hour), evidenceAt(day(1)))
	f.publish(t, 3, 22, dailyWorkflow, "main", "success", evidenceArtifact, evidenceMember, day(1).Add(2*time.Hour), evidenceAt(day(1)))
	// A later upload of an older cutoff does not displace it.
	f.publish(t, 4, 31, dailyWorkflow, "main", "success", evidenceArtifact, evidenceMember, day(1).Add(3*time.Hour), evidenceAt(day(0)))
	// Another branch's and another workflow's uploads are no publication.
	f.publish(t, 5, 41, dailyWorkflow, "scratch", "success", evidenceArtifact, evidenceMember, day(2).Add(time.Hour), evidenceAt(day(2)))
	f.publish(t, 6, 51, ".github/workflows/other.yaml", "main", "success", evidenceArtifact, evidenceMember, day(2).Add(time.Hour), evidenceAt(day(2)))
	// Evidence a record cannot be made from is passed over: a diagnosis's wider failure window, a
	// rehearsal's, a control's, and a run's that failed.
	diagnosis := evidenceAt(day(2))
	diagnosis.FailuresFrom = diagnosis.ReadFrom
	f.publish(t, 7, 71, dailyWorkflow, "main", "success", evidenceArtifact, evidenceMember, day(2).Add(time.Hour), diagnosis)
	rehearsed := evidenceAt(day(2))
	rehearsed.Rehearsal = &rehearsal{AssumedOnMain: []string{mainSHA}}
	f.publish(t, 8, 72, dailyWorkflow, "main", "success", evidenceArtifact, evidenceMember, day(2).Add(time.Hour), rehearsed)
	control := evidenceAt(day(2))
	control.Control = "target-only-join"
	f.publish(t, 9, 73, dailyWorkflow, "main", "success", evidenceArtifact, evidenceMember, day(2).Add(time.Hour), control)
	f.publish(t, 10, 74, dailyWorkflow, "main", "failure", evidenceArtifact, evidenceMember, day(2).Add(time.Hour), evidenceAt(day(2)))
	client := f.serve(t)
	found, err := newestEvidence(context.Background(), client, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if found.artifact.ID != 22 || found.producer.ID != 3 {
		t.Errorf("selected artifact %d of run %d, want artifact 22 of run 3", found.artifact.ID, found.producer.ID)
	}
	// An artifact whose cutoff is after its upload is refused.
	f.publish(t, 11, 81, dailyWorkflow, "main", "success", evidenceArtifact, evidenceMember, day(3), evidenceAt(day(4)))
	if _, err := newestEvidence(context.Background(), client, t.TempDir()); err == nil || !strings.Contains(err.Error(), "not before its upload") {
		t.Errorf("a cutoff after its upload: error %v", err)
	}
}

func TestThePublisherRefusesARunOffMainAndADryRunTakesARehearsal(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GITHUB_REF", "refs/heads/scratch")
	t.Setenv("GITHUB_WORKFLOW_REF", "o/r/"+recordWorkflow+"@refs/heads/scratch")
	if status, err := mainRecordCommand(context.Background(), []string{"--repository", "o/r", "--out", dir}); status != 2 || err == nil {
		t.Errorf("off main: status %d, error %v; want a refusal", status, err)
	}
	ev := evidence{Version: 1, Repository: "o/r", ReadFrom: windowEnd.Add(-time.Hour), ReadThrough: windowEnd, Complete: true, Rehearsal: &rehearsal{AssumedOnMain: []string{mainSHA}}}
	name := filepath.Join(dir, "evidence.json")
	if err := writeJSON(name, ev); err != nil {
		t.Fatal(err)
	}
	args := []string{"--repository", "o/r", "--out", dir, "--evidence", name, "--evidence-created-at", windowEnd.Add(time.Hour).Format(time.RFC3339), "--evidence-run", "5", "--evidence-attempt", "1"}
	if status, err := mainRecordCommand(context.Background(), args); status != 0 || err != nil {
		t.Fatalf("dry run: status %d, error %v", status, err)
	}
	var r mainRecord
	if err := readJSON(filepath.Join(dir, recordMember), &r); err != nil {
		t.Fatal(err)
	}
	if !r.Evidence.DryRun || r.ConfirmedFlaky == nil || r.FailingOnMain == nil {
		t.Errorf("dry-run record %+v, want it marked as a dry run, with both lists present", r)
	}
	// A cutoff after the publication is refused.
	args[7] = windowEnd.Add(-time.Minute).Format(time.RFC3339)
	if status, _ := mainRecordCommand(context.Background(), args); status != 1 {
		t.Errorf("a cutoff after its publication: status %d, want 1", status)
	}
	if _, err := os.Stat(filepath.Join(dir, "summary.md")); err != nil {
		t.Error(err)
	}
}

func TestPreviousRowsFollowTheReadingsEachContinuedBackOverTheWindow(t *testing.T) {
	t.Parallel()
	at := func(hours int) time.Time { return windowEnd.Add(time.Duration(hours) * time.Hour) }
	rows := func(from, through int, continues int64) rowsFile {
		return rowsFile{Version: rowsVersion, Repository: "o/r", From: at(from), Through: at(through), Complete: true, ContinuesFrom: continues}
	}
	chainOf := func(got []*rowsFile) []string {
		var chain []string
		for _, r := range got {
			chain = append(chain, fmt.Sprintf("%v..%v", r.From.Sub(windowEnd).Hours(), r.Through.Sub(windowEnd).Hours()))
		}
		return chain
	}
	f := newFakeGitHub()
	// The chain: each reading names the one it continued; the earliest starts before the window.
	f.publish(t, 4, 14, dailyWorkflow, "main", "success", rowsArtifact, rowsMember, at(-69), rows(-200, -70, 0))
	f.publish(t, 3, 13, dailyWorkflow, "main", "success", rowsArtifact, rowsMember, at(-43), rows(-70, -44, 14))
	f.publish(t, 1, 11, dailyWorkflow, "main", "success", rowsArtifact, rowsMember, at(-19), rows(-44, -20, 13))
	// A later reading of main with the chain's end, which no reading continued, is not taken.
	f.publish(t, 2, 12, dailyWorkflow, "main", "success", rowsArtifact, rowsMember, at(-18), rows(-30, -20, 0))
	client := f.serve(t)
	have := rows(-20, 0, 11)
	got, missing := previousRows(context.Background(), client, t.TempDir(), at(-168), windowEnd, []*rowsFile{&have})
	if want := []string{"-44..-20", "-70..-44", "-200..-70"}; !slices.Equal(chainOf(got), want) || len(missing) != 0 {
		t.Errorf("chain %v, unread %+v; want %v and nothing unread", chainOf(got), missing, want)
	}
	// analyze takes the chain for coverage: the window is covered with no gap.
	files := append([]*rowsFile{&have}, got...)
	ev, err := analyze(files, analyzeOptions{repository: "o/r", from: at(-168), through: windowEnd, failure: at(-24), join: joinKey})
	if err != nil {
		t.Fatal(err)
	}
	if len(ev.Intervals) != 4 || !ev.Complete {
		t.Errorf("intervals %+v, unread %+v; want all four readings and no gap", ev.Intervals, ev.Unread)
	}
	// A link to a branch's reading breaks the chain, and the break is named.
	f.publish(t, 5, 15, dailyWorkflow, "scratch", "success", rowsArtifact, rowsMember, at(-1), rows(-44, -20, 13))
	broken := rows(-20, 0, 15)
	got, missing = previousRows(context.Background(), client, t.TempDir(), at(-168), windowEnd, []*rowsFile{&broken})
	if len(got) != 0 || len(missing) != 1 || missing[0].Artifact != 15 || !strings.Contains(missing[0].Reason, `branch "scratch"`) {
		t.Errorf("chain %v, unread %+v; want the branch's reading refused and named", chainOf(got), missing)
	}
}

func TestARunALaterReadingReadIsNoLongerUnread(t *testing.T) {
	t.Parallel()
	at := func(hours int) time.Time { return windowEnd.Add(time.Duration(hours) * time.Hour) }
	left := unread{Run: 9, Reason: "the API budget is under the floor this reader keeps; the next reading reads it"}
	first := &rowsFile{Version: rowsVersion, Repository: "o/r", From: at(-48), Through: at(-24), Unread: []unread{left}, Pending: []pendingRun{{ID: 9}}}
	second := &rowsFile{Version: rowsVersion, Repository: "o/r", From: at(-24), Through: windowEnd, Complete: true, Runs: []runFacts{{ID: 9, Read: "none"}}}
	o := analyzeOptions{repository: "o/r", from: at(-48), through: windowEnd, failure: at(-24), join: joinKey}
	ev, err := analyze([]*rowsFile{first, second}, o)
	if err != nil {
		t.Fatal(err)
	}
	if !ev.Complete || len(ev.Unread) != 0 {
		t.Errorf("complete %v, unread %+v; want run 9, read by the later reading, no longer unread", ev.Complete, ev.Unread)
	}
	// The control: while no later reading reads it, it stays unread.
	second.Runs = nil
	if ev, err := analyze([]*rowsFile{first, second}, o); err != nil || ev.Complete || len(ev.Unread) != 1 {
		t.Errorf("complete %v, unread %+v, %v; want run 9 unread", ev.Complete, ev.Unread, err)
	}
}
