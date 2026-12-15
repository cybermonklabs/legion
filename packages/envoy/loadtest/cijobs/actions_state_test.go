package cijobs

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// actionsStateFixture holds owner-a's repositories in the Actions-history cache format. Its spans
// cover the synthetic window and its discovery for repo-0001 and repo-0003, and end on
// 2026-12-05 for repo-0002. Runs 101 and 102 have only no-job attempts, run 103 has a job,
// run 104's second attempt is still going, and run 105 was created on a day it holds no job file of.
const actionsStateFixture = "testdata/actions-state"

func openActionsState(t *testing.T, dir string) *ActionsState {
	t.Helper()
	h, err := OpenActionsState(dir)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// actionsStateRuns are the fixture's runs as GitHub answers them.
func actionsStateRuns() []synthRun {
	return []synthRun{
		{id: 101, attempt: 1, created: "2026-12-02T10:00:00Z", started: "2026-12-02T10:00:01Z", updated: "2026-12-02T10:00:05Z", status: "completed", sha: "sha-101"},
		{id: 102, attempt: 2, created: "2026-12-03T10:00:00Z", started: "2026-12-03T11:00:00Z", updated: "2026-12-03T11:00:05Z", status: "completed", sha: "sha-102",
			attempts: map[int]synthAttempt{1: {"2026-12-03T10:00:01Z", "2026-12-03T10:00:05Z", "completed"}}},
		{id: 103, attempt: 1, created: "2026-12-04T08:00:00Z", started: "2026-12-04T08:00:01Z", updated: "2026-12-04T08:10:00Z", status: "completed", sha: "sha-103",
			jobs: []synthJob{{1031, 1, "2026-12-04T08:00:30Z", "2026-12-04T08:01:00Z", "2026-12-04T08:09:00Z", "success"}}},
		{id: 104, attempt: 2, created: "2026-12-06T09:00:00Z", started: "2026-12-06T09:30:00Z", updated: "2026-12-06T10:00:00Z", status: "in_progress", sha: "sha-104",
			attempts: map[int]synthAttempt{1: {"2026-12-06T09:00:01Z", "2026-12-06T09:05:00Z", "completed"}}},
		{id: 105, attempt: 1, created: "2026-11-20T12:00:00Z", started: "2026-11-20T12:00:01Z", updated: "2026-12-02T12:00:00Z", status: "completed", sha: "sha-105"},
	}
}

func actionsStateRunsByID(ids ...int64) []synthRun {
	var out []synthRun
	for _, run := range actionsStateRuns() {
		if slices.Contains(ids, run.id) {
			out = append(out, run)
		}
	}
	return out
}

// actionsStateRig collects world for one owner's installation, through store when it is set, to
// its end, and summarizes it. Its calls are the collection's GitHub reads alone.
type actionsStateRig struct {
	*engineRig
	summary      *Summary
	calls        int
	storeAnswers int
}

func actionsStateCollection(t *testing.T, world []synthRepo, owner string, store *ActionsState) *actionsStateRig {
	t.Helper()
	r := &actionsStateRig{engineRig: newSynthRig(t, world)}
	if _, err := r.engine.Population(t.Context(), r.dir, synthInstallation, synthSnapshot(synthInstallation, owner), "0000000001", nil); err != nil {
		t.Fatal(err)
	}
	r.engineRig.calls = nil
	r.engine.ActionsState = store
	r.engine.Log = func(b Batch) {
		if !b.BatchEnd.IsZero() {
			r.calls += b.Calls
			r.storeAnswers += b.ActionsStateAnswers
		}
	}
	r.finish()
	r.summary = summarizeRig(t, r.engineRig)
	return r
}

// served is the call of each saved answer that the collection took from the store.
func (r *actionsStateRig) served(t *testing.T) []string {
	t.Helper()
	var calls []string
	for _, p := range r.state().Parts {
		if err := walkRawPart(filepath.Join(r.dir, p.Name), func(a Answer) error {
			if a.Source == ActionsStateSource {
				calls = append(calls, a.Call)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	return slices.Sorted(slices.Values(calls))
}

// syntheticCall is the exact call the collector makes in the synthetic window.
func syntheticCall(repo string, q Request) string {
	start, end := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	if q.Purpose == "runs" {
		q.From, q.To = start.AddDate(0, 0, -65), end.Add(-time.Second)
	}
	q.Page = 1
	return requestCall(repo, q, start, end)
}

// assertServed holds a collection through the store to the reads it must answer, want, and to
// the same GitHub reads as the collection without it for every other read.
func assertServed(t *testing.T, github, stored *actionsStateRig, want []string) {
	t.Helper()
	got := stored.served(t)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("the store answered\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
	if len(github.served(t)) != 0 {
		t.Fatal("a collection without the store saved a store answer")
	}
	reached := slices.Sorted(slices.Values(slices.Concat(stored.engineRig.calls, got)))
	all := slices.Sorted(slices.Values(github.engineRig.calls))
	if !slices.Equal(reached, all) {
		t.Fatalf("GitHub reads with the store plus its answers differ from the reads without it:\n only with: %v\n only without: %v", missingFrom(reached, all), missingFrom(all, reached))
	}
	if stored.calls != len(stored.engineRig.calls) || stored.storeAnswers != len(want) || github.storeAnswers != 0 {
		t.Fatalf("batches printed %d GitHub calls and %d store answers; GitHub saw %d calls and the store answered %d", stored.calls, stored.storeAnswers, len(stored.engineRig.calls), len(want))
	}
	gs, ss := github.state(), stored.state()
	for purpose, n := range gs.RequestCounts {
		if ss.RequestCounts[purpose]+ss.ActionsStateCounts[purpose] != n {
			t.Fatalf("%s: %d GitHub requests and %d store answers with the store, %d requests without it", purpose, ss.RequestCounts[purpose], ss.ActionsStateCounts[purpose], n)
		}
	}
	installation := stored.summary.Inventory.Population.Installations[0]
	if total := sumCounts(installation.ActionsStateAnswers); total != len(want) || !maps.Equal(installation.RequestCounts, ss.RequestCounts) {
		t.Fatalf("the inventory counts %v GitHub requests and %v store answers; the state %v and %v", installation.RequestCounts, installation.ActionsStateAnswers, ss.RequestCounts, ss.ActionsStateCounts)
	}
}

// missingFrom is each element of a, as often as it occurs, that b does not hold as often.
func missingFrom(a, b []string) []string {
	left := map[string]int{}
	for _, s := range b {
		left[s]++
	}
	var out []string
	for _, s := range a {
		if left[s] == 0 {
			out = append(out, s)
			continue
		}
		left[s]--
	}
	return out
}

func sumCounts(m map[string]int) int {
	n := 0
	for _, v := range m {
		n += v
	}
	return n
}

// assertSameResults holds two collections of one world to the same counted results: the saved
// cursor, the inventory apart from its evidence identities and request accounting, the
// projection's encoder input records, and a clean verification of the one read through the store.
func assertSameResults(t *testing.T, github, stored *actionsStateRig) {
	t.Helper()
	if a, b := mustJSON(t, github.state().Repositories), mustJSON(t, stored.state().Repositories); a != b {
		t.Fatalf("the saved cursors differ:\nwithout the store %s\nwith it %s", a, b)
	}
	if a, b := countedInventory(t, github.summary), countedInventory(t, stored.summary); a != b {
		t.Fatalf("the inventories differ:\nwithout the store %s\nwith it %s", a, b)
	}
	if a, b := encoderRecords(t, github), encoderRecords(t, stored); a != b {
		t.Fatalf("the encoder input streams differ:\nwithout the store %s\nwith it %s", a, b)
	}
	if f := findings(t, verifyOptions(stored.dir)); len(f) != 0 {
		t.Fatalf("verify refused the collection read through the store: %+v", f)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func countedInventory(t *testing.T, s *Summary) string {
	t.Helper()
	inv := s.Inventory
	inv.Evidence, inv.Command = InventoryEvidence{}, nil
	inv.Axes = maps.Clone(inv.Axes)
	for name, axis := range inv.Axes {
		axis.Command = ""
		inv.Axes[name] = axis
	}
	inv.Population.Installations = slices.Clone(inv.Population.Installations)
	for i := range inv.Population.Installations {
		inv.Population.Installations[i].RequestCounts, inv.Population.Installations[i].ActionsStateAnswers = nil, nil
	}
	return mustJSON(t, inv)
}

func encoderRecords(t *testing.T, r *actionsStateRig) string {
	t.Helper()
	out := t.TempDir()
	m := writeWholeStream(t, streamOptions(r.dir, r.dir, out))
	var lines []EncoderInputLine
	if err := WalkEncoderInputs(out, m, func(l EncoderInputLine) error {
		l.Source.SHA256, l.Repository.Source.SHA256 = "", ""
		lines = append(lines, l)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(lines) == 0 {
		t.Fatal("the encoder input stream holds no line, so it cannot show the collections' records agree")
	}
	return mustJSON(t, lines)
}

func TestActionsStateAnswersTheRecordFreeReadsOfACoveredWindow(t *testing.T) {
	t.Parallel()
	world := []synthRepo{{name: "owner-a/repo-0001", runs: actionsStateRunsByID(101, 102)}, {name: "owner-a/repo-0003"}}
	github := actionsStateCollection(t, world, "owner-a", nil)
	stored := actionsStateCollection(t, world, "owner-a", openActionsState(t, actionsStateFixture))
	repo := "owner-a/repo-0001"
	assertServed(t, github, stored, []string{
		syntheticCall("owner-a/repo-0003", Request{Purpose: "runs"}),
		syntheticCall(repo, Request{Purpose: "jobs", RunID: 101}),
		syntheticCall(repo, Request{Purpose: "attempt-jobs", RunID: 101, Attempt: 1}),
		syntheticCall(repo, Request{Purpose: "jobs", RunID: 102}),
		syntheticCall(repo, Request{Purpose: "attempt-jobs", RunID: 102, Attempt: 1}),
		syntheticCall(repo, Request{Purpose: "attempt-jobs", RunID: 102, Attempt: 2}),
	})
	var actions []string
	for _, call := range stored.engineRig.calls {
		if strings.Contains(call, "/actions/") {
			actions = append(actions, call)
		}
	}
	// The run list carries run records and an earlier attempt's read is its own run record:
	// the counting rules read fields of both that the store does not hold.
	want := []string{syntheticCall(repo, Request{Purpose: "runs"}), syntheticCall(repo, Request{Purpose: "run-attempt", RunID: 102, Attempt: 1})}
	if !slices.Equal(slices.Sorted(slices.Values(actions)), slices.Sorted(slices.Values(want))) {
		t.Fatalf("Actions reads that reached GitHub through the store: %v, want %v", actions, want)
	}
	assertSameResults(t, github, stored)
}

func TestActionsStateLeavesEveryReadItDoesNotHoldToGitHub(t *testing.T) {
	t.Parallel()
	repo := "owner-a/repo-0001"
	t.Run("a mixed window", func(t *testing.T) {
		t.Parallel()
		world := []synthRepo{{name: repo, runs: actionsStateRunsByID(101, 102, 103, 104, 105)}, {name: "owner-a/repo-0002"}}
		github := actionsStateCollection(t, world, "owner-a", nil)
		stored := actionsStateCollection(t, world, "owner-a", openActionsState(t, actionsStateFixture))
		assertServed(t, github, stored, []string{
			syntheticCall(repo, Request{Purpose: "jobs", RunID: 101}),
			syntheticCall(repo, Request{Purpose: "attempt-jobs", RunID: 101, Attempt: 1}),
			syntheticCall(repo, Request{Purpose: "jobs", RunID: 102}),
			syntheticCall(repo, Request{Purpose: "attempt-jobs", RunID: 102, Attempt: 1}),
			syntheticCall(repo, Request{Purpose: "attempt-jobs", RunID: 102, Attempt: 2}),
			syntheticCall(repo, Request{Purpose: "attempt-jobs", RunID: 104, Attempt: 1}),
		})
		for _, call := range []string{
			// The run list of a window that extends past the repository's span.
			syntheticCall("owner-a/repo-0002", Request{Purpose: "runs"}),
			// A run with a job record, and a run whose final attempt the store lacks.
			syntheticCall(repo, Request{Purpose: "jobs", RunID: 103}),
			syntheticCall(repo, Request{Purpose: "jobs", RunID: 104}),
			syntheticCall(repo, Request{Purpose: "attempt-jobs", RunID: 104, Attempt: 2}),
			// A run created on a day the store holds no job file of.
			syntheticCall(repo, Request{Purpose: "jobs", RunID: 105}),
			syntheticCall(repo, Request{Purpose: "attempt-jobs", RunID: 105, Attempt: 1}),
		} {
			if !slices.Contains(stored.engineRig.calls, call) {
				t.Errorf("%s did not reach GitHub", call)
			}
		}
		assertSameResults(t, github, stored)
	})
	t.Run("a window that starts before the span", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		copyTree(t, actionsStateFixture, dir)
		if err := os.Remove(filepath.Join(dir, "jobs", "2026-09-27.tsv")); err != nil {
			t.Fatal(err)
		}
		world := []synthRepo{{name: repo, runs: actionsStateRunsByID(101)}, {name: "owner-a/repo-0003"}}
		github := actionsStateCollection(t, world, "owner-a", nil)
		stored := actionsStateCollection(t, world, "owner-a", openActionsState(t, dir))
		assertServed(t, github, stored, []string{
			syntheticCall(repo, Request{Purpose: "jobs", RunID: 101}),
			syntheticCall(repo, Request{Purpose: "attempt-jobs", RunID: 101, Attempt: 1}),
		})
	})
	t.Run("another owner's repository", func(t *testing.T) {
		t.Parallel()
		world := []synthRepo{{name: "owner-b/repo-0001", runs: actionsStateRunsByID(101, 102)}, {name: "owner-b/repo-0003"}}
		github := actionsStateCollection(t, world, "owner-b", nil)
		stored := actionsStateCollection(t, world, "owner-b", openActionsState(t, actionsStateFixture))
		assertServed(t, github, stored, nil)
	})
}

func copyTree(t *testing.T, from, to string) {
	t.Helper()
	if err := os.CopyFS(to, os.DirFS(from)); err != nil {
		t.Fatal(err)
	}
}

func TestOpenActionsStateRefusesADirectoryOutsideTheFormat(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, file, content, want string }{
		{"a run row of ten columns", "runs.tsv", "repo-0001\t101\t1001\tpath\tcompleted\t2026-12-02T10:00:00Z\t2026-12-02T10:00:05Z\tcancelled\t1\tsha-101\n", "runs.tsv line 1"},
		{"a run's creation time", "runs.tsv", "repo-0001\t101\t1001\tpath\tcompleted\tyesterday\t2026-12-02T10:00:05Z\tcancelled\t1\tsha-101\tpush\n", "runs.tsv line 1"},
		{"a listing end", "listed.tsv", "repo-0001\t1790467200\tsoon\n", "listed.tsv line 1"},
		{"no owner", "owner", "\n", "owner"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			copyTree(t, actionsStateFixture, dir)
			if err := os.WriteFile(filepath.Join(dir, row.file), []byte(row.content), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := OpenActionsState(dir); err == nil || !strings.Contains(err.Error(), row.want) {
				t.Fatalf("OpenActionsState = %v, want a refusal naming %q", err, row.want)
			}
		})
	}
	t.Run("a job line of five columns", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		copyTree(t, actionsStateFixture, dir)
		if err := os.WriteFile(filepath.Join(dir, "jobs", "2026-12-02.tsv"), []byte("101\t1\t-\tnone\textra\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		h := openActionsState(t, dir)
		_, _, err := h.answer("owner-a/repo-0001", Request{Purpose: "attempt-jobs", RunID: 101, Attempt: 1, Page: 1}, 1)
		if err == nil || !strings.Contains(err.Error(), "2026-12-02.tsv line 1") {
			t.Fatalf("answer = %v, want a refusal naming the job file's line", err)
		}
	})
}
