package cijobs

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// actionsStateFixture holds owner-a's repositories in the Actions-history cache format. Its
// listings cover the synthetic window and its discovery for repo-0001 and repo-0003, and end on
// 2026-12-05 for repo-0002. Runs 101 and 102 have only no-job attempts, run 103 has a job,
// run 104's second attempt is still going, and run 105 was created on a day it holds no job file of.
// Its job files are of 12-02 to 12-04 and of 12-06, so its spans start on 12-06;
// actionsStateWithJobDays fills the days that carry them back.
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
// its end, from a GitHub that orders and pages its lists as GitHub does, and summarizes it. Its
// calls are the collection's GitHub reads alone.
type actionsStateRig struct {
	*engineRig
	summary      *Summary
	calls        int
	storeAnswers int
}

func actionsStateCollection(t *testing.T, world []synthRepo, owner string, store *ActionsState) *actionsStateRig {
	t.Helper()
	r := &actionsStateRig{engineRig: newSynthRig(t, world)}
	r.reply = pagedReply(world)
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
	for call, a := range r.answers(t) {
		if a.Source == ActionsStateSource {
			calls = append(calls, call)
		}
	}
	return slices.Sorted(slices.Values(calls))
}

// answers is the saved answer of each call the collection made.
func (r *actionsStateRig) answers(t *testing.T) map[string]Answer {
	t.Helper()
	answers := map[string]Answer{}
	for _, p := range r.state().Parts {
		if err := walkRawPart(filepath.Join(r.dir, p.Name), func(a Answer) error {
			answers[a.Call] = a
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	return answers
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

// assertServed holds a collection through the store to the reads it must answer, want, each with
// the bytes the collection without it got for the same call, and to the same GitHub reads as that
// collection for every other read.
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
	fromGitHub, fromStore := github.answers(t), stored.answers(t)
	for _, call := range got {
		if !bytes.Equal(fromStore[call].Body, fromGitHub[call].Body) {
			t.Fatalf("the store answered %s with\n  %s\nand GitHub with\n  %s", call, fromStore[call].Body, fromGitHub[call].Body)
		}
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
	stored := actionsStateCollection(t, world, "owner-a", openActionsState(t, actionsStateWithJobDays(t, december(1, 0).AddDate(0, 0, -65), december(5, 0))))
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
		// The job files run back to the day after the discovery range starts.
		dir := actionsStateWithJobDays(t, december(1, 0).AddDate(0, 0, -64), december(5, 0))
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

// The charge ledger holds each GitHub answer's sequence and rate-limit reading before the cursor
// checkpoint after it, so a checkpoint that fails loses neither. An answer from the store is no
// charge, and the ledger stays as it was.
func TestCollectSavesTheChargeLedgerWithEachGitHubAnswerAndNotWithAStoreAnswer(t *testing.T) {
	t.Parallel()
	world := []synthRepo{{name: "owner-a/repo-0001", runs: actionsStateRunsByID(101, 102)}, {name: "owner-a/repo-0003"}}
	r := newSynthRig(t, world)
	if _, err := r.engine.Population(t.Context(), r.dir, synthInstallation, synthSnapshot(synthInstallation, "owner-a"), "0000000001", nil); err != nil {
		t.Fatal(err)
	}
	r.engine.ActionsState = openActionsState(t, actionsStateFixture)
	github, remaining := r.engine.Transport, 12000
	r.engine.Transport = transportFunc(func(ctx context.Context, call string) (Answer, error) {
		a, err := github.Get(ctx, call)
		remaining--
		a.Header.Set("X-RateLimit-Remaining", strconv.Itoa(remaining))
		return a, err
	})
	var seq uint64
	var githubAnswers, storeAnswers int
	r.engine.Save = func(path string, v any) error {
		if s, ok := v.(*State); ok && s.Seq > seq {
			seq = s.Seq
			var ledger requestCharges
			raw, err := os.ReadFile(filepath.Join(r.dir, "ci-request-charges-"+synthInstallation+".json"))
			if err == nil {
				err = json.Unmarshal(raw, &ledger)
			}
			if err != nil {
				t.Fatal(err)
			}
			switch {
			case sumCounts(s.RequestCounts) > githubAnswers:
				githubAnswers++
				if ledger.Seq != s.Seq || ledger.Pace.Remaining != remaining {
					t.Errorf("at the checkpoint after GitHub answer %d, which read %d remaining, the ledger holds answer %d and %d remaining", s.Seq, remaining, ledger.Seq, ledger.Pace.Remaining)
				}
			case sumCounts(s.ActionsStateCounts) > storeAnswers:
				storeAnswers++
				if ledger.Seq >= s.Seq {
					t.Errorf("at the checkpoint after store answer %d, the ledger holds answer %d", s.Seq, ledger.Seq)
				}
			}
		}
		return atomicJSON(path, v)
	}
	r.finish()
	if githubAnswers == 0 || storeAnswers == 0 {
		t.Fatalf("the collection checked %d GitHub answers and %d store answers; each kind needs at least one", githubAnswers, storeAnswers)
	}
}

// writeActionsState writes an Actions-history directory of owner-a whose files hold texts, keyed
// by their path under it.
func writeActionsState(t *testing.T, texts map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "owner"), []byte("owner-a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, text := range texts {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// actionsStateWithJobDays is a copy of the fixture with a job file for each day from first through
// last that has none, as the loader keeps one for each day: a run of another repository, created
// that day, that ran no job.
func actionsStateWithJobDays(t *testing.T, first, last time.Time) string {
	t.Helper()
	dir := t.TempDir()
	copyTree(t, actionsStateFixture, dir)
	var runs strings.Builder
	for day, id := first, int64(900); !day.After(last); day = day.AddDate(0, 0, 1) {
		name := filepath.Join(dir, "jobs", day.Format(time.DateOnly)+".tsv")
		if _, err := os.Stat(name); err == nil {
			continue
		}
		id++
		runs.WriteString(runRow("repo-other", id, day.Add(12*time.Hour).Format(time.RFC3339), "success", 1))
		if err := os.WriteFile(name, fmt.Appendf(nil, "%d\t1\t-\tnone\n", id), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "runs.tsv")
	held, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(held, runs.String()...), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// runRow is the runs.tsv line of a completed run whose latest attempt has the conclusion given.
func runRow(repo string, id int64, created, conclusion string, attempt int) string {
	return fmt.Sprintf("%s\t%d\t1\tci.yaml\tcompleted\t%s\t%s\t%s\t%d\tsha-%d\tpush\n", repo, id, created, created, conclusion, attempt, id)
}

func listedRow(repo string, start, end time.Time) string {
	return fmt.Sprintf("%s\t%d\t%d\n", repo, start.Unix(), end.Unix())
}

func december(day, hour int) time.Time {
	return time.Date(2026, time.December, day, hour, 0, 0, 0, time.UTC)
}

// answered is whether the store answers the first page of q of repo, whose run list gave attempts.
func answered(t *testing.T, h *ActionsState, repo string, q Request, attempts int) bool {
	t.Helper()
	q.Page = 1
	_, ok, err := h.answer(repo, q, attempts)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func runList(from, to time.Time) Request {
	return Request{Purpose: "runs", From: from, To: to}
}

func TestActionsStateSpanStartsWhereRunsTSVHoldsEveryRun(t *testing.T) {
	t.Parallel()
	t.Run("a repository listed late", func(t *testing.T) {
		t.Parallel()
		// new-name, renamed from old-name, was first listed on 12-11: its run 201 of 12-08 is held under old-name.
		h := openActionsState(t, writeActionsState(t, map[string]string{
			"listed.tsv":          listedRow("old-name", december(7, 0), december(11, 0)) + listedRow("new-name", december(11, 0), december(15, 3)),
			"runs.tsv":            runRow("old-name", 200, "2026-12-07T10:00:00Z", "success", 1) + runRow("old-name", 201, "2026-12-08T10:00:00Z", "success", 1),
			"jobs/2026-12-07.tsv": "200\t1\t-\tnone\n",
			"jobs/2026-12-08.tsv": "201\t1\t-\tnone\n",
		}))
		if answered(t, h, "owner-a/new-name", runList(december(8, 0), december(9, 0).Add(-time.Second)), 0) {
			t.Error("the store answered new-name's run list of 12-08, before its listing start, which GitHub holds run 201 in")
		}
		if !answered(t, h, "owner-a/new-name", runList(december(11, 1), december(11, 2)), 0) {
			t.Error("the store did not answer an empty range inside new-name's listing span")
		}
	})
	t.Run("a cut day whose job file the expiry left", func(t *testing.T) {
		t.Parallel()
		// The hourly run of 12-15 cut runs.tsv at 12-07 and listed repo from 12-11, then stopped
		// before it deleted jobs/2026-12-06.tsv, so runs.tsv no longer holds run 300 of 12-06.
		h := openActionsState(t, writeActionsState(t, map[string]string{
			"listed.tsv":          listedRow("repo", december(11, 0), december(15, 0).Add(40*time.Minute)),
			"runs.tsv":            runRow("repo", 301, "2026-12-07T10:00:00Z", "success", 1),
			"jobs/2026-12-06.tsv": "300\t1\t3001\tcompleted\t2026-12-06T10:00:10Z\t2026-12-06T10:01:00Z\tubuntu\tr\tg\tsuccess\tbuild\n",
			"jobs/2026-12-07.tsv": "301\t1\t-\tnone\n",
		}))
		if answered(t, h, "owner-a/repo", runList(december(6, 9), december(6, 11)), 0) {
			t.Error("the store answered a range of the cut day 12-06, which GitHub holds run 300 in")
		}
		if !answered(t, h, "owner-a/repo", runList(december(11, 1), december(11, 2)), 0) {
			t.Error("the store did not answer an empty range inside repo's listing span")
		}
	})
	t.Run("a repository not listed for more than four days", func(t *testing.T) {
		t.Parallel()
		// From 12-10 on, each hourly run listed repo-a, failed to list repo-b, cut runs.tsv at eight
		// days back and stopped before the expiry. repo-b keeps its listing of 12-09, from 12-05,
		// but runs.tsv no longer holds its runs 401 and 402 of 12-05 and 12-06.
		h := openActionsState(t, writeActionsState(t, map[string]string{
			"listed.tsv": listedRow("repo-a", december(11, 0), december(15, 0).Add(40*time.Minute)) + listedRow("repo-b", december(5, 0), december(9, 23).Add(40*time.Minute)),
			"runs.tsv": runRow("repo-b", 403, "2026-12-07T10:00:00Z", "success", 1) + runRow("repo-a", 405, "2026-12-08T10:00:00Z", "success", 1) +
				runRow("repo-a", 406, "2026-12-09T10:00:00Z", "success", 1) + runRow("repo-a", 407, "2026-12-10T10:00:00Z", "success", 1) +
				runRow("repo-a", 408, "2026-12-11T10:00:00Z", "success", 1) + runRow("repo-a", 404, "2026-12-12T10:00:00Z", "success", 1),
			"jobs/2026-12-05.tsv": "401\t1\t-\tnone\n",
			"jobs/2026-12-06.tsv": "402\t1\t-\tnone\n",
			"jobs/2026-12-07.tsv": "403\t1\t-\tnone\n",
			"jobs/2026-12-08.tsv": "405\t1\t-\tnone\n",
			"jobs/2026-12-09.tsv": "406\t1\t-\tnone\n",
			"jobs/2026-12-10.tsv": "407\t1\t-\tnone\n",
			"jobs/2026-12-11.tsv": "408\t1\t-\tnone\n",
			"jobs/2026-12-12.tsv": "404\t1\t-\tnone\n",
		}))
		for day, run := range map[int]int{5: 401, 6: 402} {
			if answered(t, h, "owner-a/repo-b", runList(december(day, 9), december(day, 11)), 0) {
				t.Errorf("the store answered repo-b's run list of 12-%02d, a day cut from runs.tsv since, which GitHub holds run %d in", day, run)
			}
		}
		if !answered(t, h, "owner-a/repo-b", runList(december(8, 9), december(8, 11)), 0) {
			t.Error("the store did not answer an empty range of repo-b after the cut, inside its listing span")
		}
	})
	t.Run("an old job file from a past window", func(t *testing.T) {
		t.Parallel()
		// A run with a past window wrote jobs/2026-11-28.tsv, of run 400, and deleted no file. The
		// hourly runs keep the job files of 12-07 to 12-12, and runs.tsv holds no run of the days
		// before. repo-b is listed no more, and its listing of 11-25 to 12-03 stays in listed.tsv,
		// but runs.tsv no longer holds its run 409 of 12-01.
		h := openActionsState(t, writeActionsState(t, map[string]string{
			"listed.tsv": listedRow("repo-a", december(7, 0), december(15, 0).Add(40*time.Minute)) + listedRow("repo-b", time.Date(2026, time.November, 25, 0, 0, 0, 0, time.UTC), december(3, 0)),
			"runs.tsv": runRow("repo-a", 410, "2026-12-07T10:00:00Z", "success", 1) + runRow("repo-a", 411, "2026-12-08T10:00:00Z", "success", 1) +
				runRow("repo-a", 412, "2026-12-09T10:00:00Z", "success", 1) + runRow("repo-a", 413, "2026-12-10T10:00:00Z", "success", 1) +
				runRow("repo-a", 414, "2026-12-11T10:00:00Z", "success", 1) + runRow("repo-a", 415, "2026-12-12T10:00:00Z", "success", 1),
			"jobs/2026-11-28.tsv": "400\t1\t-\tnone\n",
			"jobs/2026-12-07.tsv": "410\t1\t-\tnone\n",
			"jobs/2026-12-08.tsv": "411\t1\t-\tnone\n",
			"jobs/2026-12-09.tsv": "412\t1\t-\tnone\n",
			"jobs/2026-12-10.tsv": "413\t1\t-\tnone\n",
			"jobs/2026-12-11.tsv": "414\t1\t-\tnone\n",
			"jobs/2026-12-12.tsv": "415\t1\t-\tnone\n",
		}))
		if answered(t, h, "owner-a/repo-b", runList(december(1, 9), december(1, 11)), 0) {
			t.Error("the store answered repo-b's run list of 12-01, a day before the job files of 12-07 on, which GitHub holds run 409 in")
		}
		if !answered(t, h, "owner-a/repo-a", runList(december(8, 12), december(8, 13)), 0) {
			t.Error("the store did not answer an empty range of repo-a on 12-08, inside the job files of 12-07 to 12-12")
		}
	})
	t.Run("an empty job file", func(t *testing.T) {
		t.Parallel()
		// runs.tsv is cut at 12-07, and the hourly runs keep the job files of 12-07 to 12-12. repo-b is
		// listed no more, its listing of 12-02 to 12-07 stays, and runs.tsv no longer holds its run 416
		// of 12-06. The loader writes no empty job file, so an empty jobs/2026-12-06.tsv is outside the
		// format, and must not start a span on 12-06.
		open := func(day6 string) *ActionsState {
			return openActionsState(t, writeActionsState(t, map[string]string{
				"listed.tsv": listedRow("repo-a", december(7, 0), december(15, 0).Add(40*time.Minute)) + listedRow("repo-b", december(2, 0), december(7, 0)),
				"runs.tsv": runRow("repo-a", 417, "2026-12-07T10:00:00Z", "success", 1) + runRow("repo-a", 418, "2026-12-08T10:00:00Z", "success", 1) +
					runRow("repo-a", 419, "2026-12-09T10:00:00Z", "success", 1) + runRow("repo-a", 420, "2026-12-10T10:00:00Z", "success", 1) +
					runRow("repo-a", 421, "2026-12-11T10:00:00Z", "success", 1) + runRow("repo-a", 422, "2026-12-12T10:00:00Z", "success", 1),
				"jobs/2026-12-06.tsv": day6,
				"jobs/2026-12-07.tsv": "417\t1\t-\tnone\n",
				"jobs/2026-12-08.tsv": "418\t1\t-\tnone\n",
				"jobs/2026-12-09.tsv": "419\t1\t-\tnone\n",
				"jobs/2026-12-10.tsv": "420\t1\t-\tnone\n",
				"jobs/2026-12-11.tsv": "421\t1\t-\tnone\n",
				"jobs/2026-12-12.tsv": "422\t1\t-\tnone\n",
			}))
		}
		_, ok, err := open("").answer("owner-a/repo-b", Request{Purpose: "runs", From: december(6, 9), To: december(6, 11), Page: 1}, 0)
		if ok || err == nil || !strings.Contains(err.Error(), "jobs/2026-12-06.tsv") {
			t.Errorf("with an empty jobs/2026-12-06.tsv, the store answered repo-b's run list of 12-06: %t, error %v; want a refusal that names the file", ok, err)
		}
		// Control: a 12-06 file with the line of its cut run starts the span on 12-07.
		h := open("416\t1\t-\tnone\n")
		if answered(t, h, "owner-a/repo-b", runList(december(6, 9), december(6, 11)), 0) {
			t.Error("the store answered repo-b's run list of 12-06, whose job file holds run 416, which runs.tsv lacks")
		}
		if !answered(t, h, "owner-a/repo-a", runList(december(8, 12), december(8, 13)), 0) {
			t.Error("the store did not answer an empty range of repo-a on 12-08, inside the job files of 12-07 to 12-12")
		}
	})
}

// GitHub holds a fork's run for a maintainer's approval as a completed attempt with the conclusion
// action_required and no job; approval gives the same run its next attempt. So the held attempt's
// marker answers that attempt's jobs, and no read of the run's attempts up to its latest.
func TestActionsStateLeavesTheJobsOfARunHeldForApprovalToGitHub(t *testing.T) {
	t.Parallel()
	h := openActionsState(t, writeActionsState(t, map[string]string{
		"listed.tsv":          listedRow("repo", december(1, 0), december(15, 0)),
		"runs.tsv":            runRow("repo", 501, "2026-12-08T10:00:00Z", "action_required", 1) + runRow("repo", 502, "2026-12-08T11:00:00Z", "cancelled", 1),
		"jobs/2026-12-08.tsv": "501\t1\t-\tnone\n502\t1\t-\tnone\n",
	}))
	jobs := func(run int64) Request { return Request{Purpose: "jobs", RunID: run} }
	attempt := func(run int64, n int) Request { return Request{Purpose: "attempt-jobs", RunID: run, Attempt: n} }
	if answered(t, h, "owner-a/repo", jobs(501), 1) {
		t.Error("the store answered the jobs of run 501, held for approval, whose approval adds an attempt with jobs")
	}
	if !answered(t, h, "owner-a/repo", attempt(501, 1), 1) {
		t.Error("the store did not answer the jobs of run 501's held attempt, which never has a job")
	}
	if !answered(t, h, "owner-a/repo", jobs(502), 1) {
		t.Error("the store did not answer the jobs of run 502, whose only attempt is final and ran no job")
	}
	if answered(t, h, "owner-a/repo", jobs(501), 2) || answered(t, h, "owner-a/repo", attempt(501, 2), 2) {
		t.Error("the store answered a read of run 501's attempt after approval, which it holds no line of")
	}
}

// GitHub's created=<from>..<to> holds a run created at either end.
func TestActionsStateRunListRangeHoldsBothEnds(t *testing.T) {
	t.Parallel()
	h := openActionsState(t, writeActionsState(t, map[string]string{
		"listed.tsv":          listedRow("repo", december(1, 0), december(15, 0)),
		"runs.tsv":            runRow("repo", 601, "2026-12-08T10:00:00Z", "success", 1),
		"jobs/2026-12-08.tsv": "601\t1\t-\tnone\n",
	}))
	at := december(8, 10)
	for _, q := range []Request{runList(at.Add(-time.Hour), at), runList(at, at.Add(time.Hour))} {
		if answered(t, h, "owner-a/repo", q, 0) {
			t.Errorf("the store answered the range %s..%s, which run 601 created at %s ends", q.From, q.To, at)
		}
	}
	for _, q := range []Request{runList(at.Add(-time.Hour), at.Add(-time.Second)), runList(at.Add(time.Second), at.Add(time.Hour))} {
		if !answered(t, h, "owner-a/repo", q, 0) {
			t.Errorf("the store did not answer the empty range %s..%s beside run 601", q.From, q.To)
		}
	}
}

// An attempt with a job line ran a job, whatever the order of its lines in the job file.
func TestActionsStateTakesAnAttemptWithAJobLineAsHavingRunAJob(t *testing.T) {
	t.Parallel()
	h := openActionsState(t, writeActionsState(t, map[string]string{
		"listed.tsv": listedRow("repo", december(1, 0), december(15, 0)),
		"runs.tsv":   runRow("repo", 602, "2026-12-08T10:00:00Z", "success", 1) + runRow("repo", 603, "2026-12-08T11:00:00Z", "cancelled", 1),
		"jobs/2026-12-08.tsv": "602\t1\t6021\tcompleted\t2026-12-08T10:00:10Z\t2026-12-08T10:01:00Z\tubuntu\tr\tg\tsuccess\tbuild\n" +
			"602\t1\t-\tnone\n603\t1\t-\tnone\n",
	}))
	if answered(t, h, "owner-a/repo", Request{Purpose: "attempt-jobs", RunID: 602, Attempt: 1}, 1) || answered(t, h, "owner-a/repo", Request{Purpose: "jobs", RunID: 602}, 1) {
		t.Error("the store answered a jobs read of run 602, whose attempt has a job line before its marker")
	}
	if !answered(t, h, "owner-a/repo", Request{Purpose: "attempt-jobs", RunID: 603, Attempt: 1}, 1) {
		t.Error("the store did not answer the jobs of run 603's attempt, which has only its marker")
	}
}

// GitHub's owner and repository names match in any case, and the loader and the collector can
// spell one name differently.
func TestActionsStateFoldsTheCaseOfNames(t *testing.T) {
	t.Parallel()
	h := openActionsState(t, writeActionsState(t, map[string]string{
		"listed.tsv":          listedRow("Repo-Mixed", december(1, 0), december(15, 0)),
		"runs.tsv":            runRow("Repo-Mixed", 604, "2026-12-08T10:00:00Z", "success", 1),
		"jobs/2026-12-08.tsv": "604\t1\t-\tnone\n",
	}))
	repo := "Owner-A/REPO-mixed"
	if answered(t, h, repo, runList(december(8, 9), december(8, 11)), 0) {
		t.Errorf("the store answered %s's run list of a range that holds its run 604", repo)
	}
	if !answered(t, h, repo, runList(december(8, 12), december(8, 13)), 0) {
		t.Errorf("the store did not answer %s's run list of an empty range in its span", repo)
	}
	if !answered(t, h, repo, Request{Purpose: "attempt-jobs", RunID: 604, Attempt: 1}, 1) {
		t.Errorf("the store did not answer the jobs of %s's run 604, which has only its marker", repo)
	}
}

// copyTree copies each file under from into to as a regular file. os.CopyFS would keep a symbolic
// link a link.
func copyTree(t *testing.T, from, to string) {
	t.Helper()
	src := os.DirFS(from)
	if err := fs.WalkDir(src, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		dst := filepath.Join(to, filepath.FromSlash(path))
		if d.IsDir() {
			return os.MkdirAll(dst, 0o700)
		}
		b, err := fs.ReadFile(src, path)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, b, 0o600)
	}); err != nil {
		t.Fatal(err)
	}
}

// Under Bazel each fixture file is a symbolic link into the runfiles, so a test's write to its copy
// must not reach the file behind the link, which every other test reads.
func TestCopyTreeCopiesTheFilesBehindSymbolicLinks(t *testing.T) {
	t.Parallel()
	src, links, dst := t.TempDir(), t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "owner"), []byte("owner-a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(src, "owner"), filepath.Join(links, "owner")); err != nil {
		t.Fatal(err)
	}
	copyTree(t, links, dst)
	if err := os.WriteFile(filepath.Join(dst, "owner"), []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(src, "owner")); err != nil || string(b) != "owner-a\n" {
		t.Fatalf("a write to the copy reached the linked file, which now holds %q (%v)", b, err)
	}
}

func TestOpenActionsStateRefusesADirectoryOutsideTheFormat(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, file, content, want string }{
		{"a run row of ten columns", "runs.tsv", "repo-0001\t101\t1001\tpath\tcompleted\t2026-12-02T10:00:00Z\t2026-12-02T10:00:05Z\tcancelled\t1\tsha-101\n", "runs.tsv line 1"},
		{"a run's creation time", "runs.tsv", "repo-0001\t101\t1001\tpath\tcompleted\tyesterday\t2026-12-02T10:00:05Z\tcancelled\t1\tsha-101\tpush\n", "runs.tsv line 1"},
		{"a listing start", "listed.tsv", "repo-0001\tearly\t1796688000\n", "listed.tsv line 1"},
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
