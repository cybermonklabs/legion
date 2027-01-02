package mergewindow_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

func TestTheWindowKeepsARunOfNoNamedApp(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	t.Run("the configuration names the App", func(t *testing.T) { requireTheRunOfNoNamedAppKept(t, 1) })
	t.Run("the configuration has the client id alone", func(t *testing.T) { requireTheRunOfNoNamedAppKept(t, 0) })
}

func requireTheRunOfNoNamedAppKept(t *testing.T, configured int64) {
	t.Helper()
	t.Parallel()
	x := newPair(t)
	h, w := x.h, x.w
	h.Evaluator.GitHub = h.GitHubClientWithID(configured)
	h.Pass()
	first := w.require(t, "initial run", create(x.p, "success", freeTitle(1)))[0]
	h.Exec(`update check_run_verdicts set app_id = 0`)
	h.Exec(`insert into check_run_verdicts (repo, head_sha, check_name, check_run_id, conclusion, title, summary_sha256, posted_at)
		values ($1, $2, 'Merge order', 42, 'failure', 'another check', '', $3)`, mergewindowtest.Repo, x.p, h.Clock.Now())
	app := func(check string) (run, app int64) {
		t.Helper()
		if err := h.Store.Pool.QueryRow(t.Context(), `select check_run_id, app_id from check_run_verdicts where repo = $1 and head_sha = $2 and check_name = $3`,
			mergewindowtest.Repo, x.p, check).Scan(&run, &app); err != nil {
			t.Fatal(err)
		}
		return run, app
	}
	if run, id := app("merge-window"); run != first.ID || id != 0 {
		t.Fatalf("the journal holds run %d of App %d, want run %d of no named App", run, id, first.ID)
	}
	h.Evaluator = replica(h.Evaluator)
	h.Pass()
	w.require(t, "the same facts")

	h.Issue("ACME-1", "ACME", 3, "M")
	h.Pass()
	changed := w.since()
	if len(changed) != 1 || changed[0].Method != http.MethodPatch || changed[0].ID != first.ID {
		t.Fatalf("changed facts wrote %+v, want one change of run %d", changed, first.ID)
	}
	if run, id := app("merge-window"); run != first.ID || id != 1 {
		t.Errorf("the change left run %d of App %d, want run %d of the server's App 1", run, id, first.ID)
	}
	if run, _ := app("Merge order"); run != 42 {
		t.Errorf("the window left run %d of the other check, want its run 42", run)
	}
}

func TestARunKeepsItsAppWhereTheWriterCannotNameOne(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	x := newPair(t)
	h, w := x.h, x.w
	h.Evaluator.GitHub = h.GitHubClientWithID(0)
	h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: x.p, Conclusion: "success", LoseResponse: true})
	h.Pass()
	w.require(t, "the first run, whose answer is lost", create(x.p, "success", freeTitle(1)))
	lost := requireLatestPublication(t, h, x.p, "success", freeTitle(1))
	stored := func(step string) {
		t.Helper()
		var run, app int64
		if err := h.Store.Pool.QueryRow(t.Context(), `select check_run_id, app_id from check_run_verdicts where repo = $1 and head_sha = $2 and check_name = 'merge-window'`,
			mergewindowtest.Repo, x.p).Scan(&run, &app); err != nil || run != lost.ID || app != 1 {
			t.Fatalf("%s: the window holds run %d of App %d (%v), want run %d of App 1", step, run, app, err, lost.ID)
		}
	}
	h.Clock.Advance(time.Minute)
	h.Pass()
	w.require(t, "the lost run is found")
	stored("after the recovery")
	if asked := h.GitHub.PublicationRequests() - h.GitHub.PublicationReads(); asked != 1 {
		t.Errorf("the window asked GitHub %d times for the App that it is, want once for both passes", asked)
	}

	h.Evaluator = replica(h.Evaluator)
	h.GitHub.RefuseAppRead(http.StatusBadGateway)
	h.Issue("ACME-1", "ACME", 3, "M")
	h.Pass()
	if changed := w.since(); len(changed) != 1 || changed[0].Method != http.MethodPatch || changed[0].ID != lost.ID {
		t.Fatalf("changed facts wrote %+v, want one change of run %d", changed, lost.ID)
	}
	stored("after a change by a process that GitHub does not name")
}

func TestTheWindowPrunesItsOwnRowsOfClosedHeads(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	x := newPair(t)
	h := x.h
	now := h.Clock.Now()
	for _, row := range []struct {
		head, check string
		at          time.Time
	}{
		{"old", "merge-window", now.Add(-8 * 24 * time.Hour)},
		{"young", "merge-window", now.Add(-6 * 24 * time.Hour)},
		{"old", "Merge order", now.Add(-8 * 24 * time.Hour)},
	} {
		h.Exec(`insert into check_run_verdicts (repo, head_sha, check_name, check_run_id, conclusion, title, summary_sha256, posted_at)
			values ($1, $2, $3, 1, 'success', '', '', $4)`, mergewindowtest.Repo, row.head, row.check, row.at)
		h.Exec(`insert into check_run_post_attempts (installation, attempted_at, repo, head_sha, check_name, unresolved, creates_run, observe_after)
			values ('installation:9', $4, $1, $2, $3, true, true, 'infinity')`, mergewindowtest.Repo, row.head, row.check, row.at)
	}
	h.Pass()
	for _, kept := range []struct{ name, query, want string }{
		{"check_run_verdicts", `select string_agg(head_sha || ' ' || check_name, ', ' order by head_sha) from check_run_verdicts where head_sha in ('old', 'young')`, "old Merge order, young merge-window"},
		{"check_run_post_attempts", `select string_agg(head_sha || ' ' || check_name, ', ' order by head_sha) from check_run_post_attempts where head_sha in ('old', 'young')`, "old Merge order, young merge-window"},
	} {
		var got string
		if err := h.Store.Pool.QueryRow(t.Context(), kept.query).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != kept.want {
			t.Errorf("after the pass %s holds %q, want %q", kept.name, got, kept.want)
		}
	}
}

func TestTheWindowLeavesTheRowsOfAnotherCheck(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	x := newPair(t)
	h, w := x.h, x.w
	now := h.Clock.Now()
	h.Exec(`insert into check_run_verdicts (repo, head_sha, check_name, check_run_id, conclusion, title, summary_sha256, posted_at)
		values ($1, $2, 'Merge order', 42, 'failure', 'another check', '', $4), ($1, $3, 'Merge order', 43, 'failure', 'another check', '', $4)`, mergewindowtest.Repo, x.p, x.q, now)
	for _, attempt := range []struct {
		head     string
		at       time.Time
		received int64
	}{{x.p, now, 0}, {x.q, now, 1 << 40}, {"closed", now.Add(-8 * 24 * time.Hour), 0}} {
		h.Exec(`insert into check_run_post_attempts (installation, attempted_at, repo, head_sha, check_name, unresolved, creates_run, received_run_id, success_held_until)
			values ('installation:9', $3, $1, $2, 'Merge order', true, true, $4, $5)`, mergewindowtest.Repo, attempt.head, attempt.at, attempt.received, now.Add(time.Hour))
	}
	others := func() string {
		t.Helper()
		var rows string
		if err := h.Store.Pool.QueryRow(t.Context(), `select string_agg(r, E'\n' order by r) from (
			select to_jsonb(v)::text r from check_run_verdicts v where check_name = 'Merge order'
			union all select to_jsonb(a)::text from check_run_post_attempts a where check_name = 'Merge order') other`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	planted := others()
	pass := func(step string, want ...write) {
		t.Helper()
		h.Pass()
		w.require(t, step, want...)
		if got := others(); got != planted {
			t.Errorf("%s: the other check's rows are\n%s\nwant\n%s", step, got, planted)
		}
	}

	h.Approve(2, x.q)
	pass("P held by Q", create(x.p, "failure", "Held by #2"), create(x.q, "success", freeTitle(2)))
	if n := h.GitHub.PublicationReads(); n != 0 {
		t.Errorf("the window read GitHub %d times for the other check's attempt", n)
	}
	h.Settle(2, x.q, "ci-ok")
	pass("P free", create(x.p, "success", freeTitle(1)), patch(x.q))
	h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: x.p, Conclusion: "failure", LoseResponse: true})
	h.Settle(2, x.q)
	pass("Q holds P again, and the answer is lost", create(x.p, "failure", "Held by #2"), patch(x.q))
	lost := requireLatestPublication(t, h, x.p, "failure", "Held by #2")
	logged := logJSON(h.Evaluator)
	judged := 0
	h.Evaluator.OnEvaluation = func(context.Context, string, mergewindow.Snapshot, mergewindow.Evaluation) { judged++ }
	h.Clock.Advance(time.Minute)
	pass("the lost run is found")
	requireFoundLines(t, logged, foundLine(lost, true))
	var run int64
	var confirmed bool
	if err := h.Store.Pool.QueryRow(t.Context(), `select check_run_id, confirmed from check_run_verdicts where repo = $1 and head_sha = $2 and check_name = 'merge-window'`,
		mergewindowtest.Repo, x.p).Scan(&run, &confirmed); err != nil || run != lost.ID || !confirmed {
		t.Fatalf("the window holds run %d confirmed %t (%v), want its lost run %d confirmed", run, confirmed, err, lost.ID)
	}
	h.Clock.Advance(mergewindow.PassInterval)
	pass("nothing has changed")
	if judged != 1 {
		t.Errorf("the window judged %d times, want once: the other check's attempt makes no pass of the window due", judged)
	}
	h.Exec(`update check_run_verdicts set confirmed = false where check_name = 'Merge order'`)
	planted = others()
	h.GitHub.RefuseWrites(http.MethodPost, http.StatusUnprocessableEntity, 1)
	h.Settle(2, x.q, "ci-ok")
	sent := h.GitHub.Attempts()
	pass("P is free, and GitHub refuses its new run", patch(x.q))
	if n := h.GitHub.Attempts() - sent; n != 2 {
		t.Errorf("the window sent GitHub %d writes, want 2: the refused run of P and the patch of Q", n)
	}
	h.Settle(2, x.q)
	pass("Q holds P as its run still says", patch(x.q))
	h.GitHub.RefuseWrites(http.MethodPatch, http.StatusNotFound, 1)
	h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: x.p, Conclusion: "success", LoseResponse: true})
	h.Settle(2, x.q, "ci-ok")
	pass("P is free and the answer is lost, and GitHub has no run to patch at Q", create(x.p, "success", freeTitle(1)))
	h.GitHub.RefusePublicationReads(http.StatusBadGateway, 1)
	h.Clock.Advance(time.Minute)
	reads := h.GitHub.PublicationReads()
	pass("GitHub does not answer the read of the lost run", create(x.q, "success", freeTitle(2)))
	if n := h.GitHub.PublicationReads() - reads; n != 1 {
		t.Errorf("the window read GitHub %d times for its lost run, want once", n)
	}
}

func TestTheQueueCountsOnlyTheWindowsOwnSuccess(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h, w, heads, setting := newCapHarness(t)
	setting("o/r=1")
	h.Reconcile()
	h.Pass()
	w.require(t, "an empty queue at a cap of 1", create(heads[2], "success", freeTitle(2)), create(heads[1], "failure", capTitle(1, 1)), create(heads[3], "failure", capTitle(3, 1)))
	now := h.Clock.Now()
	h.Exec(`insert into check_run_verdicts (repo, head_sha, check_name, check_run_id, conclusion, title, summary_sha256, posted_at, confirmed)
		values ($1, $2, 'Merge order', 42, 'success', 'another check', '', $3, true)`, mergewindowtest.Repo, heads[1], now)
	h.Exec(`insert into check_run_post_attempts (installation, attempted_at, repo, head_sha, check_name, unresolved, creates_run)
		values ('installation:9', $3, $1, $2, 'Merge order', true, true)`, mergewindowtest.Repo, heads[2], now)
	h.MoveUnread(1, true)
	h.MoveUnread(2, true)
	var published []string
	h.Evaluator.OnEvaluation = func(_ context.Context, _ string, s mergewindow.Snapshot, _ mergewindow.Evaluation) {
		published = s.Published
	}
	h.Pass()
	if want := []string{heads[2]}; !slices.Equal(published, want) {
		t.Errorf("the queue counts the successes at %v, want the window's own at %v alone; the other check's is at %s", published, want, heads[1])
	}
}
