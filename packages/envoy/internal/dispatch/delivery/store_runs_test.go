package delivery

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

// TestListRunsStartedInIsHalfOpenAndOrderedByStart seeds four deploy runs started one second
// before from, at from, one second before to and at to, every head commit before from: the
// measures count the middle two, oldest start first. listRuns, which filters on a run's creation
// (its start here, since none carries created_at), would return the three started at or after from.
func TestListRunsStartedInIsHalfOpenAndOrderedByStart(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	from := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 9, 8, 0, 0, 0, 0, time.UTC)
	headCommit := from.Add(-time.Hour)
	// Seeded newest start first, so the order the query returns is its own.
	for i, started := range []time.Time{to, to.Add(-time.Second), from, from.Add(-time.Second)} {
		if err := UpsertRun(ctx, pool, DeliveryRun{
			Repo: "acme/widgets", RunID: int64(900 + i), Kind: DeliveryRunKindDeploy, HeadSHA: "abc",
			HeadCommitAt: headCommit, StartedAt: started, URL: "https://github.com/acme/widgets/actions/runs/900",
		}); err != nil {
			t.Fatalf("seed run %d: %v", 900+i, err)
		}
	}
	// A PR-checks run inside the window and a deploy run of another repository are not this
	// query's.
	prNumber := 7
	if err := UpsertRun(ctx, pool, DeliveryRun{
		Repo: "acme/widgets", RunID: 950, Kind: DeliveryRunKindPRChecks, PRNumber: &prNumber, HeadSHA: "def",
		HeadCommitAt: headCommit, StartedAt: from.Add(time.Hour), URL: "https://github.com/acme/widgets/actions/runs/950",
	}); err != nil {
		t.Fatalf("seed PR-checks run: %v", err)
	}
	if err := UpsertRun(ctx, pool, DeliveryRun{
		Repo: "acme/gadgets", RunID: 951, Kind: DeliveryRunKindDeploy, HeadSHA: "fed",
		HeadCommitAt: headCommit, StartedAt: from.Add(time.Hour), URL: "https://github.com/acme/gadgets/actions/runs/951",
	}); err != nil {
		t.Fatalf("seed other repository's run: %v", err)
	}

	runs, err := listRunsStartedIn(ctx, pool, "acme/widgets", DeliveryRunKindDeploy, "", "", from, to)
	if err != nil {
		t.Fatalf("listRunsStartedIn: %v", err)
	}
	got := make([]time.Time, len(runs))
	for i, run := range runs {
		got[i] = run.StartedAt.UTC()
	}
	want := []time.Time{from, to.Add(-time.Second)}
	if len(got) != len(want) || !got[0].Equal(want[0]) || !got[1].Equal(want[1]) {
		t.Fatalf("started_at of the runs listRunsStartedIn returned = %v, want %v", got, want)
	}
	if runs[0].RunID != 902 || runs[1].RunID != 901 {
		t.Fatalf("run ids = %d, %d, want 902, 901", runs[0].RunID, runs[1].RunID)
	}
}

// TestUpsertRunRoundTripsBranchAndEvent writes runs carrying GitHub's head_branch and event and
// reads them back through listRunsStartedIn's two filters: a non-empty filter matches only that
// value, an empty one matches anything, and a run stored with neither (one the backfill has not
// reached) matches only when both filters are empty.
func TestUpsertRunRoundTripsBranchAndEvent(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	from := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)
	main, push, dispatch := "main", "push", "workflow_dispatch"
	for _, run := range []DeliveryRun{
		{RunID: 960, HeadBranch: &main, Event: &push},
		{RunID: 961, HeadBranch: &main, Event: &dispatch},
		{RunID: 962},
	} {
		run.Repo, run.Kind, run.HeadSHA, run.URL = "acme/widgets", DeliveryRunKindDeploy, "abc", "https://github.com/acme/widgets/actions/runs/960"
		run.HeadCommitAt, run.StartedAt = from, from.Add(time.Duration(run.RunID-959)*time.Minute)
		if err := UpsertRun(ctx, pool, run); err != nil {
			t.Fatalf("seed run %d: %v", run.RunID, err)
		}
	}

	ids := func(branch, event string) []int64 {
		t.Helper()
		runs, err := listRunsStartedIn(ctx, pool, "acme/widgets", DeliveryRunKindDeploy, branch, event, from, to)
		if err != nil {
			t.Fatalf("listRunsStartedIn(%q, %q): %v", branch, event, err)
		}
		got := make([]int64, len(runs))
		for i, run := range runs {
			got[i] = run.RunID
		}
		return got
	}
	for _, c := range []struct {
		branch, event string
		want          []int64
	}{
		{"main", "push", []int64{960}},
		{"main", "", []int64{960, 961}},
		{"", "", []int64{960, 961, 962}},
	} {
		if got := ids(c.branch, c.event); !slices.Equal(got, c.want) {
			t.Errorf("listRunsStartedIn(%q, %q) = %v, want %v", c.branch, c.event, got, c.want)
		}
	}

	runs, err := listRunsStartedIn(ctx, pool, "acme/widgets", DeliveryRunKindDeploy, "main", "push", from, to)
	if err != nil || len(runs) != 1 {
		t.Fatalf("listRunsStartedIn(main, push) = %+v, %v", runs, err)
	}
	if runs[0].HeadBranch == nil || *runs[0].HeadBranch != "main" || runs[0].Event == nil || *runs[0].Event != "push" {
		t.Fatalf("run 960 read back HeadBranch, Event = %v, %v, want main, push", runs[0].HeadBranch, runs[0].Event)
	}
}

// TestListRunsNarrowsContainmentToOneBranch: the creation-time listing containment reads passes
// "main", so a successful deploy on another branch never ships a pull request.
func TestListRunsNarrowsContainmentToOneBranch(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	since := time.Date(2026, 9, 2, 0, 0, 0, 0, time.UTC)
	main, feature, push := "main", "feature/x", "push"
	for _, run := range []DeliveryRun{
		{RunID: 970, HeadBranch: &main, Event: &push},
		{RunID: 971, HeadBranch: &feature, Event: &push},
		{RunID: 972},
	} {
		run.Repo, run.Kind, run.HeadSHA, run.URL = "acme/widgets", DeliveryRunKindDeploy, "abc", "https://github.com/acme/widgets/actions/runs/970"
		run.HeadCommitAt, run.StartedAt = since.Add(time.Duration(run.RunID-969)*time.Minute), since
		if err := UpsertRun(ctx, pool, run); err != nil {
			t.Fatalf("seed run %d: %v", run.RunID, err)
		}
	}
	for _, c := range []struct {
		branch string
		want   []int64
	}{{"main", []int64{970}}, {"", []int64{970, 971, 972}}} {
		runs, err := listRuns(ctx, pool, "acme/widgets", DeliveryRunKindDeploy, c.branch, since)
		if err != nil {
			t.Fatalf("listRuns(%q): %v", c.branch, err)
		}
		var got []int64
		for _, run := range runs {
			if run.RunID >= 970 && run.RunID <= 972 {
				got = append(got, run.RunID)
			}
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("listRuns(%q) = %v, want %v", c.branch, got, c.want)
		}
	}
}

// TestARunWriteNeverMovesTheStoredRunBack: each case writes one run as a first read of GitHub
// answered it and then as a second read answered it, and reads the row back. A second answer that
// names an earlier attempt than the row's, or the row's attempt still running once the row holds it
// completed, was read before the answer the row holds, though it landed after it, and leaves the
// row as it was; so does one naming no attempt over a row that names one, which it cannot be
// ordered against, and a running answer naming no attempt over a completed row that names none. A
// later attempt, and the row's attempt queued, running or completed, replace the row, and so does
// any answer naming an attempt over a row that names none.
// Negative control: an upsert that writes every answer over the row stores the second answers of
// the first two cases, of the answer naming no attempt and of the running answer naming none.
func TestARunWriteNeverMovesTheStoredRunBack(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	type answer struct {
		attempt   *int
		completed bool
		sha       string
	}
	for i, c := range []struct {
		name          string
		first, second answer
		want          string
	}{
		{"an earlier attempt after a later one", answer{new(2), false, "attempt-2"}, answer{new(1), true, "attempt-1"}, "attempt-2"},
		{"the row's attempt running after it completed", answer{new(1), true, "completed"}, answer{new(1), false, "running"}, "completed"},
		{"the row's attempt completed after it ran", answer{new(1), false, "running"}, answer{new(1), true, "completed"}, "completed"},
		{"the row's attempt running after it was queued", answer{new(1), false, "queued"}, answer{new(1), false, "in-progress"}, "in-progress"},
		{"a later attempt after an earlier one completed", answer{new(1), true, "attempt-1"}, answer{new(2), false, "attempt-2"}, "attempt-2"},
		{"an answer naming no attempt", answer{new(2), true, "attempt-2"}, answer{nil, false, "none"}, "attempt-2"},
		{"a row naming no attempt", answer{nil, true, "none"}, answer{new(1), false, "attempt-1"}, "attempt-1"},
		{"a run naming no attempt running after it completed", answer{nil, true, "completed"}, answer{nil, false, "running"}, "completed"},
	} {
		runID := int64(980 + i)
		for _, a := range []answer{c.first, c.second} {
			run := DeliveryRun{
				Repo: "acme/widgets", RunID: runID, Kind: DeliveryRunKindDeploy, HeadSHA: a.sha, HeadCommitAt: started,
				StartedAt: started, URL: "https://github.com/acme/widgets/actions/runs/980", RunAttempt: a.attempt,
			}
			if a.completed {
				run.CompletedAt, run.Conclusion = new(started.Add(10*time.Minute)), new(DeliveryRunConclusionSuccess)
			}
			if err := UpsertRun(ctx, pool, run); err != nil {
				t.Fatalf("%s: write run %d as %s: %v", c.name, runID, a.sha, err)
			}
		}
		stored, err := ScanRun(pool.QueryRow(ctx, `select `+RunColumns+` from delivery_runs where repo = 'acme/widgets' and run_id = $1`, runID))
		if err != nil {
			t.Fatalf("%s: read run %d back: %v", c.name, runID, err)
		}
		if stored.HeadSHA != c.want {
			t.Errorf("%s: run %d holds the answer %s (attempt %s, completed %t), want %s",
				c.name, runID, stored.HeadSHA, attemptText(stored.RunAttempt), stored.CompletedAt != nil, c.want)
		}
	}
}

// TestARunWriteKeepsTheLaterStartOfOneAttempt: attempt 2 of run 990 is stored running from GitHub's
// run_started_at, and then a queued answer of the same attempt, read before it started, lands. A
// queued answer carries no run_started_at, so its start is the run's created_at, earlier. The row
// keeps the later start, since an attempt's start never moves back, while attempt 3's start
// replaces it whatever it is.
// Negative control: a write that takes every answer's start stores the queued answer's earlier one.
func TestARunWriteKeepsTheLaterStartOfOneAttempt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	created := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	started := created.Add(5 * time.Minute)
	write := func(attempt int, start time.Time) {
		t.Helper()
		if err := UpsertRun(ctx, pool, DeliveryRun{
			Repo: "acme/widgets", RunID: 990, Kind: DeliveryRunKindDeploy, HeadSHA: fmt.Sprintf("attempt-%d", attempt), HeadCommitAt: created,
			StartedAt: start, CreatedAt: &created, URL: "https://github.com/acme/widgets/actions/runs/990", RunAttempt: new(attempt),
		}); err != nil {
			t.Fatalf("write attempt %d starting at %s: %v", attempt, start, err)
		}
	}
	stored := func() time.Time {
		t.Helper()
		run, err := ScanRun(pool.QueryRow(ctx, `select `+RunColumns+` from delivery_runs where repo = 'acme/widgets' and run_id = 990`))
		if err != nil {
			t.Fatalf("read run 990 back: %v", err)
		}
		return run.StartedAt
	}

	write(2, started)
	write(2, created)
	if got := stored(); !got.Equal(started) {
		t.Errorf("attempt 2 of run 990 starts at %s after a queued answer of it landed, want %s, the start GitHub reported once it ran", got, started)
	}
	write(3, created)
	if got := stored(); !got.Equal(created) {
		t.Errorf("control: attempt 3 of run 990 starts at %s, want its own %s: a later attempt's start replaces the row's", got, created)
	}
}

// TestEveryOrderOfTwoAnswersStoresTheLater: for every ordered pair of two answers of one run, and of
// one job, written in turn, the stored row is the later of the two by the version rule: for a run,
// its attempt, where a run naming none comes first, then completed over running; for a job, the
// attempt GitHub named on it, then finished over unfinished. Each pair is written in both orders, so
// a row that takes whichever answer lands last fails one of them.
// Negative controls: a run write that takes every answer stores the earlier of a pair written
// second; a jobs write ordered by completion alone stores attempt 1's finished job over attempt 2's
// unfinished one.
func TestEveryOrderOfTwoAnswersStoresTheLater(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	ended := started.Add(time.Hour)
	type answer struct {
		attempt   *int
		completed bool
	}
	label := func(a answer) string {
		return fmt.Sprintf("attempt %s, completed %t", attemptText(a.attempt), a.completed)
	}
	runID := int64(1000)

	runs := []answer{{nil, false}, {nil, true}, {new(1), false}, {new(1), true}, {new(2), false}, {new(2), true}}
	for i, a := range runs {
		for j, b := range runs {
			if i == j {
				continue
			}
			runID++
			for _, o := range []answer{a, b} {
				run := DeliveryRun{Repo: "acme/widgets", RunID: runID, Kind: DeliveryRunKindDeploy, HeadSHA: label(o), HeadCommitAt: started,
					StartedAt: started, URL: fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", runID), RunAttempt: o.attempt}
				if o.completed {
					run.CompletedAt, run.Conclusion = &ended, new(DeliveryRunConclusionSuccess)
				}
				if err := UpsertRun(ctx, pool, run); err != nil {
					t.Fatalf("write run %d as %s: %v", runID, label(o), err)
				}
			}
			stored, err := ScanRun(pool.QueryRow(ctx, `select `+RunColumns+` from delivery_runs where repo = 'acme/widgets' and run_id = $1`, runID))
			if err != nil {
				t.Fatalf("read run %d back: %v", runID, err)
			}
			if want := label(runs[max(i, j)]); stored.HeadSHA != want {
				t.Errorf("a run written as %s, then as %s, holds the answer %s, want %s", label(a), label(b), stored.HeadSHA, want)
			}
		}
	}

	jobs := []answer{{new(1), false}, {new(1), true}, {new(2), false}, {new(2), true}}
	for i, a := range jobs {
		for j, b := range jobs {
			if i == j {
				continue
			}
			runID++
			if err := UpsertRun(ctx, pool, DeliveryRun{Repo: "acme/widgets", RunID: runID, Kind: DeliveryRunKindDeploy, HeadSHA: "run",
				HeadCommitAt: started, StartedAt: started, CompletedAt: &ended, Conclusion: new(DeliveryRunConclusionSuccess),
				URL: fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", runID), RunAttempt: new(2)}); err != nil {
				t.Fatalf("store run %d: %v", runID, err)
			}
			for _, k := range []int{i, j} {
				o := jobs[k]
				job := DeliveryRunJob{Repo: "acme/widgets", RunID: runID, Name: "production", StartedAt: new(started.Add(time.Duration(k) * time.Minute)), RunAttempt: o.attempt}
				if o.completed {
					job.CompletedAt, job.Conclusion = &ended, new(DeliveryJobConclusionSuccess)
				}
				if _, err := upsertRunJobs(ctx, pool, "acme/widgets", runID, []DeliveryRunJob{job}, false, nil, ""); err != nil && !errors.Is(err, errJobsSuperseded) {
					t.Fatalf("write run %d's job as %s: %v", runID, label(o), err)
				}
			}
			var start time.Time
			if err := pool.QueryRow(ctx, `select started_at from delivery_run_jobs where repo = 'acme/widgets' and run_id = $1 and name = 'production'`, runID).Scan(&start); err != nil {
				t.Fatalf("read run %d's job back: %v", runID, err)
			}
			if want := max(i, j); !start.Equal(started.Add(time.Duration(want) * time.Minute)) {
				t.Errorf("a job written as %s, then as %s, holds the answer started %s, want %s", label(a), label(b), start, label(jobs[want]))
			}
		}
	}
}
