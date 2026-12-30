package delivery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// The tests of this file hold the rule that recordWindowTaskBase states: a push stores its commit,
// and for ten minutes a read that names another commit is not believed.

func (f *pushCensusFixture) tipOf(t *testing.T, branch string) string {
	t.Helper()
	var sha string
	if err := f.r.pool.QueryRow(t.Context(), `select coalesce((select sha from workflow_task_readiness_base_tips
		where repo = $1 and base_ref = $2), '')`, pushCensusRepo, branch).Scan(&sha); err != nil {
		t.Fatalf("read the tip of %s: %v", branch, err)
	}
	return sha
}

// pullAt is the answer GitHub gives for pull request number on branch at commit base.
func pullAt(number int, branch, base, review string) map[string]any {
	pull := windowTestPull(number, branch)
	pull["reviewDecision"], pull["mergeable"] = review, "MERGEABLE"
	pull["baseRefOid"] = base
	pull["baseRef"] = map[string]any{"target": map[string]any{"oid": base}}
	pull["potentialMergeCommit"] = map[string]any{"oid": fmt.Sprintf("merge-%d-%s", number, base), "parents": map[string]any{
		"nodes": []any{map[string]any{"oid": base}, map[string]any{"oid": pull["headRefOid"]}},
	}}
	return pull
}

// A landing pull request is read by number at once after a push. While GitHub still answers with
// the commit before the push, that answer is not believed: the old reading never becomes current,
// and the pull request is read again after 15 s and 45 s, so it is read at the pushed commit within
// a minute. This holds for an in-order push and for one whose before-commit Dispatch never saw.
func TestGitHubReadinessLandingPullReadAtPushedCommitAfterOldAnswers(t *testing.T) {
	t.Parallel()
	for _, branch := range []string{"main", "release"} {
		for _, order := range []struct{ name, before string }{{"in order", "base"}, {"out of order", "unseen-intermediate"}} {
			for _, behind := range []time.Duration{0, 10 * time.Second, 30 * time.Second} {
				t.Run(fmt.Sprintf("%s/%s/GitHub behind %s", branch, order.name, behind), func(t *testing.T) {
					t.Parallel()
					f := newPushCensusFixture(t, branch, 1)
					if err := ConfigureTaskReadinessRepositories(t.Context(), f.r.pool, []string{pushCensusRepo}); err != nil {
						t.Fatal(err)
					}
					seedLandingReadinessPull(t, f.r)
					if behind == 0 {
						f.answer("branch-new")
					}
					pushed, before := f.clock.Now(), f.named.Load()
					f.push(t, branch, order.before, "branch-new")
					if got := f.tipOf(t, branch); got != "branch-new" {
						t.Fatalf("control: the push left the %s tip at %q, want the pushed commit", branch, got)
					}
					for f.evidenceBase(t, 7) != "branch-new" {
						waited := f.clock.Now().Sub(pushed)
						if waited > 2*time.Minute {
							t.Fatalf("pull #7 was not read at the pushed commit %s after the push", waited)
						}
						if behind > 0 && waited >= behind {
							f.answer("branch-new")
						}
						f.runTargeted(t)
						f.runDue(t)
						if got := f.tipOf(t, branch); got != "branch-new" {
							t.Fatalf("%s after the push the %s tip is %q: an old answer was believed", waited, branch, got)
						}
						if f.evidenceBase(t, 7) == "branch-new" {
							break
						}
						f.advanceTo(t, f.clock.Now().Add(5*time.Second))
					}
					waited, reads := f.clock.Now().Sub(pushed), f.named.Load()-before
					t.Logf("pull #7 was read at the pushed commit %s after the push, with %d reads by number", waited, reads)
					if waited > time.Minute {
						t.Errorf("pull #7 waited %s for a read at the pushed commit, want at most a minute", waited)
					}
					if reads > 4 {
						t.Errorf("pull #7 took %d reads by number, want at most 4: the old answers must not be read every pass", reads)
					}
				})
			}
		}
	}
}

// A pull request opened just after an out-of-order push to a branch that no open pull request
// targeted is read against the pushed commit: the push stored it, though no listing was owed.
func TestGitHubReadinessPullOpenedAfterOutOfOrderPushIsCurrentAtOnce(t *testing.T) {
	t.Parallel()
	f := newPushCensusFixture(t, "main", 1)
	if err := ConfigureTaskReadinessRepositories(t.Context(), f.r.pool, []string{pushCensusRepo}); err != nil {
		t.Fatal(err)
	}
	f.advanceTo(t, f.clock.Now().Add(6*time.Minute))
	f.fake.mu.Lock()
	opened := pullAt(20, "release", "release-new", "REVIEW_REQUIRED")
	f.fake.direct[20] = opened
	f.fake.pulls = append(f.fake.pulls, opened)
	f.fake.mu.Unlock()
	pushed := f.clock.Now()
	f.push(t, "release", "unseen-intermediate", "release-new")
	if _, err := f.r.pool.Exec(t.Context(), `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, checked_at)
		values ($1, 20, 'head-20', 'branch-20', 'release', 'open', clock_timestamp())`, pushCensusRepo); err != nil {
		t.Fatal(err)
	}
	for f.evidenceBase(t, 20) == "" || f.evidenceBase(t, 20) != f.tipOf(t, "release") {
		if waited := f.clock.Now().Sub(pushed); waited > 10*time.Minute {
			t.Fatalf("pull #20 is not current %s after the push: evidence %q, tip %q", waited, f.evidenceBase(t, 20), f.tipOf(t, "release"))
		}
		f.runTargeted(t)
		f.runDue(t)
		if f.evidenceBase(t, 20) != "" && f.evidenceBase(t, 20) == f.tipOf(t, "release") {
			break
		}
		f.advanceTo(t, f.clock.Now().Add(5*time.Second))
	}
	if waited := f.clock.Now().Sub(pushed); waited > time.Minute {
		t.Errorf("pull #20 became current %s after the push, want within a minute", waited)
	}
	if got := f.tipOf(t, "release"); got != "release-new" {
		t.Errorf("the release tip is %q, want the pushed commit", got)
	}
}

// A head write that makes a window repository's row an open pull request, or moves an open one's
// head or base, wakes the window's reader. A delivery whose window part ran before its head row
// was stored then still wakes it. A write that changes nothing, and a repository that the window
// does not watch, wake nobody.
func TestGitHubReadinessHeadRowWakesWindowReader(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, _ := newReadinessTestReconcile(t)
	seedWindowRepository(t, ctx, r.pool)
	if _, err := r.pool.Exec(ctx, `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ('acme/gadgets', 'main', 'base', '{}', now()) on conflict do nothing`); err != nil {
		t.Fatal(err)
	}
	listener, err := r.pool.Listener(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close(context.Background()) })
	if _, err := listener.Exec(ctx, "listen "+MergeWindowRefreshChannel); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Second)
	write := func(repo string, number int, head, base string, event time.Time) {
		t.Helper()
		if err := UpsertPullRequestHead(ctx, r.pool, nil, PullRequestHead{Repo: repo, Number: number, HeadSHA: head,
			HeadRef: "feature", BaseRef: base, State: "open", EventAt: &event}); err != nil {
			t.Fatal(err)
		}
	}
	next := func(step string) string {
		t.Helper()
		notification, err := listener.WaitForNotification(testwait.Context(t))
		if err != nil {
			t.Fatalf("%s: no wake: %v", step, err)
		}
		return notification.Payload
	}
	write("acme/other", 3, "h1", "main", at)
	write("acme/widgets", 7, "h1", "main", at)
	if got := next("a new open row"); got != "acme/widgets" {
		t.Fatalf("the first wake names %q, want acme/widgets: a repository the window does not watch woke it", got)
	}
	write("acme/widgets", 7, "h1", "main", at)
	write("acme/gadgets", 8, "h1", "main", at)
	if got := next("a write that changes nothing, then a new row"); got != "acme/gadgets" {
		t.Fatalf("the wake names %q, want acme/gadgets: a write that changed nothing woke the reader", got)
	}
	write("acme/widgets", 7, "h2", "main", at.Add(time.Second))
	if got := next("a new head"); got != "acme/widgets" {
		t.Fatalf("the wake for a new head names %q, want acme/widgets", got)
	}
	write("acme/widgets", 7, "h2", "release", at.Add(2*time.Second))
	if got := next("a new base"); got != "acme/widgets" {
		t.Fatalf("the wake for a new base names %q, want acme/widgets", got)
	}
}

// An opened delivery whose attribution is complete stores its head row through
// insertHeadForAttribution before upsertHeadRow, so the row is already open when the upsert runs.
// That delivery still wakes the window's reader.
func TestGitHubReadinessAttributedOpenedHeadWakesWindowReader(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, _ := newReadinessTestReconcile(t)
	seedWindowRepository(t, ctx, r.pool)
	issue := seedHeadIssue(t, ctx, r.pool, 84)
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, req *http.Request) {
		t.Errorf("#%s's commit messages were paged; a cut envelope reads none", req.PathValue("number"))
		mustEncode(t, w, []any{})
	})
	intake := newIntake(tuningFor(t), nil, r.pool, nil, fake.newTestClient(), nil, nil, NewAttributor())
	listener, err := r.pool.Listener(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close(context.Background()) })
	if _, err := listener.Exec(ctx, "listen "+MergeWindowRefreshChannel); err != nil {
		t.Fatal(err)
	}
	if _, err := intake.recordPullRequestHead(ctx, map[string]string{
		"kind": "pr", "action": "opened", "merged": "false", "repo": "acme/widgets",
		"number": "185", "title": issue + " the work",
		"body": "The work, described at length.", "body_truncated": "true",
		"head_ref": "legion/" + issue, "head_repo": "stranger/widgets",
		"head_sha": "8484848484848484848484848484848484848484", "base_ref": "main",
		"url": "https://github.com/acme/widgets/pull/185", "updated_at": "2026-03-01T00:00:00Z",
	}, 185); err != nil {
		t.Fatalf("record the opened delivery of #185: %v", err)
	}
	var complete bool
	var state string
	if err := r.pool.QueryRow(ctx, `select attribution_complete, state from pull_request_heads
		where repo = 'acme/widgets' and number = 185`).Scan(&complete, &state); err != nil || !complete || state != "open" {
		t.Fatalf("control: #185 should be stored open with complete attribution, the path that writes the row first: complete=%t state=%q: %v",
			complete, state, err)
	}
	notification, err := listener.WaitForNotification(testwait.Context(t))
	if err != nil || notification.Payload != "acme/widgets" {
		t.Fatalf("the opened delivery did not wake the window's reader for acme/widgets: %v, %v", notification, err)
	}
}

// Recorded gaps list at most once in five minutes from the start of the last listing, however
// often they are recorded: an hour asks no more listings than main's five-minute listing.
func TestGitHubReadinessGapsListAtMostEveryFiveMinutes(t *testing.T) {
	t.Parallel()
	for _, branch := range []string{"main", "release"} {
		for _, every := range []time.Duration{time.Minute, 2 * time.Minute} {
			t.Run(fmt.Sprintf("%s/gap every %s", branch, every), func(t *testing.T) {
				t.Parallel()
				f := newPushCensusFixture(t, branch, 3)
				start, listings := f.clock.Now(), f.listings.Load()
				for at := start; at.Sub(start) < time.Hour; at = at.Add(every) {
					f.advanceTo(t, at)
					if _, err := f.r.pool.Exec(t.Context(), `insert into merge_window_event_gaps (repo, reason, recorded_at)
						values ($1, 'test gap', clock_timestamp())`, pushCensusRepo); err != nil {
						t.Fatal(err)
					}
					f.runDue(t)
					f.runTargeted(t)
				}
				got := f.listings.Load() - listings
				t.Logf("gaps every %s made %d listings in an hour", every, got)
				if got > 12 {
					t.Errorf("gaps every %s made %d listings in an hour, want at most 12, one each five minutes", every, got)
				}
				// Gaps every two minutes are seen at 6, 12, ..., 54 minutes: nine listings.
				if got < 9 {
					t.Errorf("control: gaps every %s made only %d listings in an hour, want a listing about every five minutes", every, got)
				}
			})
		}
	}
}

// An approved pull request whose detailed read alone still answers the commit before a push is
// read at the pushed commit soon after GitHub moves on: the old detailed answer is not believed,
// the push stays owed and the listing comes again after five minutes. The fake answers no checks,
// so the approved pull's evidence stays incomplete, and each pass may report that.
func TestGitHubReadinessOldDetailedAnswerDoesNotHideAPush(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newPushCensusFixture(t, "main", 1)
	if err := ConfigureTaskReadinessRepositories(ctx, f.r.pool, []string{pushCensusRepo}); err != nil {
		t.Fatal(err)
	}
	pass := func() {
		t.Helper()
		start := f.clock.Now()
		if _, err := f.r.readOwedGitHubReadiness(ctx); err != nil && !errors.Is(err, errReadinessIncomplete) {
			t.Fatal(err)
		}
		f.age(t, f.clock.Now().Sub(start))
		for range 3 {
			more, err := f.r.refreshGitHubReadiness(ctx)
			if err != nil && !errors.Is(err, errReadinessIncomplete) {
				t.Fatal(err)
			}
			if !more {
				return
			}
		}
		t.Fatal("targeted repair did not finish after three passes")
	}
	approved := func(base string) map[string]any { return pullAt(7, "main", base, "APPROVED") }
	f.fake.mu.Lock()
	f.fake.pulls, f.fake.direct[7] = []map[string]any{approved("base")}, approved("base")
	f.fake.mu.Unlock()
	f.advanceTo(t, f.clock.Now().Add(6*time.Minute))
	pass()
	if got := f.evidenceBase(t, 7); got != "base" {
		t.Fatalf("control: approved #7 read at %q before the push, want base", got)
	}
	f.fake.mu.Lock()
	f.fake.base, f.fake.pulls = "main-new", []map[string]any{approved("main-new")}
	f.fake.mu.Unlock()
	pushed := f.clock.Now()
	f.push(t, "main", "base", "main-new")
	oldUntil := pushed.Add(5*time.Minute + 30*time.Second)
	for f.evidenceBase(t, 7) != "main-new" {
		if waited := f.clock.Now().Sub(pushed); waited > time.Hour+5*time.Minute {
			t.Fatalf("approved #7 was not read at the pushed commit %s after the push", waited)
		}
		if !f.clock.Now().Before(oldUntil) {
			f.fake.mu.Lock()
			f.fake.direct[7] = approved("main-new")
			f.fake.mu.Unlock()
		}
		pass()
		if f.evidenceBase(t, 7) == "main-new" {
			break
		}
		f.advanceTo(t, f.clock.Now().Add(10*time.Second))
	}
	waited := f.clock.Now().Sub(pushed)
	t.Logf("approved #7 was read at the pushed commit %s after the push", waited)
	if limit := oldUntil.Sub(pushed) + windowReadinessRetry + 30*time.Second; waited > limit {
		t.Errorf("approved #7 waited %s for a read at the pushed commit, want at most %s: five minutes after the detailed answer moves", waited, limit)
	}
}
