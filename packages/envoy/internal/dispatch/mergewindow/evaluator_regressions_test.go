package mergewindow_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestForeignAppRepairLogsTheForgottenRun(t *testing.T) {
	t.Parallel()
	x := newPair(t)
	h := x.h
	h.Pass()
	first := x.w.require(t, "initial run", create(x.p, "success", freeTitle(1)))[0]
	h.GitHub.SetRunApp(first.ID, 2)
	h.GitHub.RefuseWritesWithBody(http.MethodPatch, http.StatusForbidden, 1,
		"{\"message\":\"Invalid app_id `2` - check run can only be modified by the GitHub App that created it.\"}")
	var logged logtest.Buffer
	h.Evaluator.Log = slog.New(slog.NewJSONHandler(&logged, nil))
	h.Issue("ACME-1", "ACME", 3, "M")
	h.Pass()
	for line := range strings.Lines(logged.String()) {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		if record["msg"] == "dispatch: merge window: forget a run owned by another App" &&
			record["repository"] == mergewindowtest.Repo && record["head"] == x.p &&
			record["check_run"] == float64(first.ID) && record["run_app_id"] == float64(2) {
			return
		}
	}
	t.Fatalf("no foreign-run repair log with repository, head, run and App id:\n%s", logged.String())
}

// A pass-state read failure keeps the snapshot's give-way deadline, so recovery before the
// bound lets the next pass post the give-way there. Negative control: replacing that deadline
// with the minute retry schedules the next pass 58 seconds after the bound.
func TestEvaluatorGivesWayAtTheBoundAfterAPassStateReadFails(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	g := newGapWindow(t, 15*time.Minute-3*time.Second)
	h := g.h
	h.Pass()
	requireHeads(t, "before the read gap bound", g.w, g.held+" action_required")
	h.Clock.Advance(time.Second)
	var logged logtest.Buffer
	h.Evaluator.Log = slog.New(slog.NewJSONHandler(&logged, nil))
	publicationSQL(t, h, `alter table merge_window_passes rename to reviewer_pass_rows;
		create function reviewer_unread_pass() returns text language plpgsql volatile as $$
		begin raise exception 'reviewer injected pass-state read failure'; end $$;
		create view merge_window_passes as
		select repo, reviewer_unread_pass() as completed, pending, retry_at, failures,
		       watched_at, mint_retry_at, mint_give_way_since, not_read_since
		from reviewer_pass_rows`)
	next := h.Pass()
	publicationSQL(t, h, `drop view merge_window_passes;
		drop function reviewer_unread_pass();
		alter table reviewer_pass_rows rename to merge_window_passes`)
	if !strings.Contains(logged.String(), "reviewer injected pass-state read failure") {
		t.Fatalf("the pass did not reach the injected pass-state read failure:\n%s", logged.String())
	}
	requireHeads(t, "the pass whose pass-state read failed", g.w)
	if next.After(g.bound) {
		t.Fatalf("recovered Postgres before bound, but next pass is %s after give-way bound %s", next.Format(time.RFC3339Nano), g.bound.Format(time.RFC3339Nano))
	}
	h.Clock.Set(g.bound)
	h.Pass()
	requireReadGapWrites(t, g.w, "the recovered pass at the bound", http.MethodPatch, g.read, g.held)
}

// A read of published runs under a queue cap keeps the snapshot's give-way deadline even
// when PostgreSQL refuses it. Negative control: replacing that deadline with the minute retry
// schedules the next pass 58 seconds after the bound, although the read has recovered.
func TestEvaluatorGivesWayAtTheBoundAfterAPublishedReadFails(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	g := newGapWindow(t, 15*time.Minute-3*time.Second)
	h := g.h
	h.Evaluator.QueueCaps = mergewindow.QueueCaps{mergewindowtest.Repo: 1}
	// The window's rules come from Load here, which makes the window check required, as a queue
	// cap needs: no rules read replaces them (Evaluator.Rules).
	h.Evaluator.Rules = nil
	load := h.Evaluator.Load
	h.Evaluator.Load = func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
		s, err := load(ctx, repo, now)
		s.RequiredChecks = append(s.RequiredChecks, checknames.MergeWindowCheck)
		return s, err
	}
	h.Pass()
	requireHeads(t, "before the read gap bound", g.w, g.held+" action_required")
	g.recordEarlierSuccess(t)
	g.prs[0].Unread = []string{mergewindow.UnreadQueue}
	release := refuseVerdictReads(t, h, mergewindowtest.Repo)
	var logged logtest.Buffer
	h.Evaluator.Log = slog.New(slog.NewJSONHandler(&logged, nil))
	h.Clock.Advance(time.Second)
	next := h.Pass()
	release()
	if !strings.Contains(logged.String(), "read the runs published at heads whose queue move waits") {
		t.Fatalf("the pass did not reach the injected published-run read failure:\n%s", logged.String())
	}
	requireHeads(t, "the pass whose published-run read failed", g.w)
	if next.After(g.bound) {
		t.Fatalf("recovered Postgres before bound, but next pass is %s after give-way bound %s", next.Format(time.RFC3339Nano), g.bound.Format(time.RFC3339Nano))
	}
	h.Clock.Set(g.bound)
	h.Pass()
	requireReadGapWrites(t, g.w, "the recovered pass at the bound", http.MethodPost, g.read, g.held)
}

// A pass counts as deferred every post the installation's hourly cap leaves, beside a repository it
// cannot plan: o/r's check-token mint fails, so o/r is held, and o/q's success and failure both
// meet the spent hour, so o/q's pass line logs deferred=2.
// Negative control: counting only the post the cap refused, and not the one left behind it, logs
// deferred=1, and the test fails.
func TestEvaluatorPostOrderCountsCappedPostsAsDeferred(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	// These heads are not commits of the origin, so the git worker's answer that each merges
	// with main stands in for the real worker's, which cannot fetch them.
	h.AnswerGitForEveryHead(conflicts.VerdictClean)
	h.Clock = clocktest.New(time.Now().UTC().Truncate(time.Second))
	h.Evaluator.Clock = h.Clock
	w := &writes{h: h}
	base := h.Origin.SHA("main")
	held, free, failure := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	prs := map[string][]mergewindow.PullRequest{
		"o/r": {pull(1, mergewindow.DeliveryRank{}, atHead(held), failedChecks)},
	}
	h.Evaluator.Repos = []string{"o/r", "o/q"}
	h.Evaluator.Load = func(_ context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
		return liveWindow(repo, base, now, prs[repo]...), nil
	}
	h.GitHub.RefuseCheckMints("o/r", http.StatusBadGateway, 1)
	h.Pass()
	requireHeads(t, "the pass that could not mint o/r's check token", w)
	prs["o/q"] = []mergewindow.PullRequest{
		pull(1, issueAt("ACME", 10), atHead(free), failedChecks),
		pull(2, mergewindow.DeliveryRank{}, atHead(failure), failedChecks),
	}
	if _, err := h.Store.Pool.Exec(t.Context(), `insert into merge_window_post_attempts (installation, attempted_at)
		select 'installation:1', $1 from generate_series(1, $2)`, h.Clock.Now().Add(-30*time.Minute), mergewindow.PostsPerHour); err != nil {
		t.Fatalf("spend the installation's hourly posts: %v", err)
	}
	var logged logtest.Buffer
	h.Evaluator.Log = slog.New(slog.NewJSONHandler(&logged, nil))
	h.Clock.Advance(time.Second)
	h.Pass()
	requireHeads(t, "the pass whose hour is spent", w)
	if got := h.GitHub.CheckMints("o/r"); got != 1 {
		t.Fatalf("the held repository made %d check-token mints, want only its first refused mint", got)
	}
	passes := 0
	for _, record := range logtest.JSONLines(t, logged.String()) {
		if record["msg"] != "dispatch: merge window pass" || record["repository"] != "o/q" {
			continue
		}
		passes++
		if record["deferred"] != float64(2) {
			t.Fatalf("o/q's pass logged deferred=%v, want 2: the success the cap refused and the failure behind it:\n%s", record["deferred"], logged.String())
		}
	}
	if passes != 1 {
		t.Fatalf("logged %d pass lines for o/q, want one:\n%s", passes, logged.String())
	}
}
