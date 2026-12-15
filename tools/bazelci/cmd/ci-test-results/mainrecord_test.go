package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/bazelci/results"
)

func TestTheRecordProjectsTheEvidence(t *testing.T) {
	t.Parallel()
	ev := run(t, window(
		fakeRun{id: 1, onMain: true, hoursBefore: 100, invocations: []results.Invocation{relabel(shape(t, "remote-hit"), "//:flaky_test", flakyKey, "")}},
		fakeRun{id: 2, hoursBefore: 3, invocations: []results.Invocation{relabel(shape(t, "failure"), "//:flaky_test", flakyKey, "")}},
		fakeRun{id: 3, hoursBefore: 50, invocations: []results.Invocation{relabel(shape(t, "cold"), "//:flaky_test", flakyKey, "")}},
		fakeRun{id: 4, onMain: true, hoursBefore: 10, invocations: []results.Invocation{shape(t, "failure")}},
	))
	published := windowEnd.Add(3 * time.Hour)
	r := project(ev, recordSource{Artifact: 90, CreatedAt: published, Run: 91, Attempt: 2}, nil)
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var generic map[string]json.RawMessage
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatal(err)
	}
	if string(generic["confirmed_cases"]) != "[]" || string(generic["version"]) != "1" {
		t.Errorf("confirmed_cases %s and version %s, want [] and 1", generic["confirmed_cases"], generic["version"])
	}
	if len(r.ConfirmedFlaky) != 1 {
		t.Fatalf("confirmed_flaky %+v, want one row", r.ConfirmedFlaky)
	}
	row := r.ConfirmedFlaky[0]
	if row.Target != "//:flaky_test" || row.InputKey != flakyKey || row.MainCommit != mainSHA || !slices.Equal(row.ExcludedRuns, []int64{1, 2, 3}) ||
		row.Confirmation != (recordConfirmation{At: published, Run: 91, Attempt: 2}) || row.Failed != (recordWitness{2, 1}) || row.Passed != (recordWitness{3, 1}) {
		t.Errorf("row %+v", row)
	}
	want := []recordFailure{{Target: "//:fail_test", InputKey: failKey, SinceRun: 4}, {Target: "//:flaky_test", InputKey: flakyKey, SinceRun: 2}}
	if !slices.Equal(r.FailingOnMain, want) {
		t.Errorf("failing_on_main %+v, want %+v", r.FailingOnMain, want)
	}
	if !r.Complete || !r.ReadThrough.Equal(windowEnd) || !r.ReadFrom.Before(r.ReadThrough) {
		t.Errorf("complete %v, read %s..%s", r.Complete, r.ReadFrom, r.ReadThrough)
	}

	// A row the earlier record held keeps its confirmation, and the runs that confirmation excluded.
	earlier := mainRecord{ConfirmedFlaky: []flakyTarget{{Target: "//:flaky_test", InputKey: flakyKey, ExcludedRuns: []int64{5, 6},
		Confirmation: recordConfirmation{At: published.Add(-24 * time.Hour), Run: 80, Attempt: 1}}, {Target: "//:gone_test", InputKey: otherKey,
		Confirmation: recordConfirmation{At: published.Add(-24 * time.Hour), Run: 80, Attempt: 1}}}}
	kept := project(ev, recordSource{Artifact: 90, CreatedAt: published, Run: 91, Attempt: 2}, &earlier)
	if len(kept.ConfirmedFlaky) != 1 || kept.ConfirmedFlaky[0].Confirmation.Run != 80 || !slices.Equal(kept.ConfirmedFlaky[0].ExcludedRuns, []int64{1, 2, 3, 5, 6}) {
		t.Errorf("with an earlier record: %+v, want run 80's confirmation and runs 1, 2, 3, 5 and 6 excluded, and no row the evidence no longer holds", kept.ConfirmedFlaky)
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

func TestTheNewestPublicationIsTheHighestCutoffAndTiesGoToTheHigherArtifact(t *testing.T) {
	t.Parallel()
	f := newFakeGitHub()
	day := func(n int) time.Time { return windowEnd.Add(time.Duration(n) * 24 * time.Hour) }
	evidenceAt := func(through time.Time) evidence {
		return evidence{Version: 1, Repository: "o/r", ReadFrom: through.Add(-time.Hour), ReadThrough: through}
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
	client := f.serve(t)
	found, err := newestPublication[evidence](context.Background(), client, t.TempDir(), evidenceArtifact, dailyWorkflow, evidenceMember, func(e *evidence) time.Time { return e.ReadThrough })
	if err != nil {
		t.Fatal(err)
	}
	if found.artifact.ID != 22 || found.producer.ID != 3 {
		t.Errorf("selected artifact %d of run %d, want artifact 22 of run 3", found.artifact.ID, found.producer.ID)
	}
	// An artifact whose cutoff is after its upload is refused.
	f.publish(t, 7, 61, dailyWorkflow, "main", "success", evidenceArtifact, evidenceMember, day(3), evidenceAt(day(4)))
	if _, err := newestPublication[evidence](context.Background(), client, t.TempDir(), evidenceArtifact, dailyWorkflow, evidenceMember, func(e *evidence) time.Time { return e.ReadThrough }); err == nil || !strings.Contains(err.Error(), "not before its upload") {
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

func TestPreviousRowsTakeEachUncoveredDayOfTheDailyRunOnMain(t *testing.T) {
	t.Parallel()
	f := newFakeGitHub()
	rows := func(back, days int, complete bool) rowsFile {
		from := windowEnd.Add(-time.Duration(back) * 24 * time.Hour)
		return rowsFile{Version: rowsVersion, Repository: "o/r", From: from, Through: from.Add(time.Duration(days) * 24 * time.Hour), Complete: complete}
	}
	published := windowEnd.Add(time.Hour)
	// Day -2: the later, complete copy wins.
	f.publish(t, 1, 11, dailyWorkflow, "main", "success", rowsArtifact, rowsMember, published.Add(-48*time.Hour), rows(2, 1, false))
	f.publish(t, 2, 12, dailyWorkflow, "main", "success", rowsArtifact, rowsMember, published.Add(-47*time.Hour), rows(2, 1, true))
	// Day -3: read later, but incomplete, so the earlier complete copy wins.
	f.publish(t, 3, 13, dailyWorkflow, "main", "success", rowsArtifact, rowsMember, published.Add(-70*time.Hour), rows(3, 1, true))
	f.publish(t, 4, 14, dailyWorkflow, "main", "success", rowsArtifact, rowsMember, published.Add(-69*time.Hour), rows(3, 1, false))
	// The day the caller holds, a multi-day diagnosis on main and a branch's run: none is taken.
	f.publish(t, 5, 15, dailyWorkflow, "main", "success", rowsArtifact, rowsMember, published, rows(1, 1, true))
	f.publish(t, 6, 16, dailyWorkflow, "main", "success", rowsArtifact, rowsMember, published, rows(7, 7, true))
	f.publish(t, 7, 17, dailyWorkflow, "scratch", "success", rowsArtifact, rowsMember, published, rows(4, 1, true))
	client := f.serve(t)
	have := rows(1, 1, true)
	got, missing := previousRows(context.Background(), client, t.TempDir(), windowEnd.Add(-7*24*time.Hour), windowEnd, []*rowsFile{&have})
	var days []string
	for _, r := range got {
		state := "incomplete"
		if r.Complete {
			state = "complete"
		}
		days = append(days, r.From.Format("01-02")+" "+state)
	}
	slices.Sort(days)
	if want := []string{"12-12 complete", "12-13 complete"}; !slices.Equal(days, want) || len(missing) != 0 {
		t.Errorf("days %v, unread %+v; want %v and nothing unread", days, missing, want)
	}
}
