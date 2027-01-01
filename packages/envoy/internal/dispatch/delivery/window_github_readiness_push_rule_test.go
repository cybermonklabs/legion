package delivery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (f *pushCensusFixture) tipOf(t *testing.T, branch string) string {
	t.Helper()
	var sha string
	if err := f.r.pool.QueryRow(t.Context(), `select coalesce((select sha from workflow_task_readiness_base_tips
		where repo = $1 and base_ref = $2), '')`, pushCensusRepo, branch).Scan(&sha); err != nil {
		t.Fatalf("read the tip of %s: %v", branch, err)
	}
	return sha
}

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
// head or base, wakes the window's reader while an event's invalidation of that pull request's
// readiness is unread: that delivery's window part ran before its head row was stored, so its own
// wake found no open row to read. Without window facts, or with an invalidation the reader has
// served, the write wakes nobody: a delivery's window part runs after its head row and wakes the
// reader once its invalidation commits. A write that changes nothing, and a repository that the
// window does not watch, wake nobody.
func TestGitHubReadinessHeadRowWakesWindowReader(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, _ := newReadinessTestReconcile(t)
	seedWindowRepository(t, ctx, r.pool)
	if _, err := r.pool.Exec(ctx, `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ('acme/gadgets', 'main', 'base', '{}', now()) on conflict do nothing`); err != nil {
		t.Fatal(err)
	}
	listener := listenConn(t, ctx, r.pool, MergeWindowRefreshChannel)
	at := time.Now().UTC().Truncate(time.Second)
	write := func(repo string, number int, head, base string, event time.Time) {
		t.Helper()
		if err := UpsertPullRequestHead(ctx, r.pool, nil, PullRequestHead{Repo: repo, Number: number, HeadSHA: head,
			HeadRef: "feature", BaseRef: base, State: "open", EventAt: &event}); err != nil {
			t.Fatal(err)
		}
	}
	invalidate := func(repo string, number int, served bool) {
		t.Helper()
		if _, err := r.pool.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha, github_readiness_invalidated_at)
			values ($1, $2, 'h0', clock_timestamp())
			on conflict (repo, number) do update set github_readiness_invalidated_at = excluded.github_readiness_invalidated_at`,
			repo, number); err != nil {
			t.Fatal(err)
		}
		if served {
			if _, err := r.pool.Exec(ctx, `update pull_request_window_facts set github_readiness = jsonb_build_object('read_at', clock_timestamp())
				where repo = $1 and number = $2`, repo, number); err != nil {
				t.Fatal(err)
			}
		}
	}
	wakes := func(step string, want ...string) {
		t.Helper()
		got := []string{}
		for _, notification := range notificationsBeforeMarker(t, ctx, r.pool, listener, MergeWindowRefreshChannel) {
			got = append(got, notification.Payload)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%s woke the reader for %q, want %q", step, got, want)
		}
	}
	write("acme/widgets", 7, "h1", "main", at)
	wakes("a new open row with no window facts")
	invalidate("acme/widgets", 8, true)
	write("acme/widgets", 8, "h1", "main", at)
	wakes("a new open row whose invalidation the reader has served")
	invalidate("acme/other", 3, false)
	invalidate("acme/widgets", 9, false)
	write("acme/other", 3, "h1", "main", at)
	wakes("a new open row with an unread invalidation of a repository the window does not watch")
	write("acme/widgets", 9, "h1", "main", at)
	wakes("a new open row with an unread invalidation, after one of a repository the window does not watch", "")
	write("acme/widgets", 9, "h1", "main", at)
	wakes("a write that changes nothing")
	write("acme/widgets", 9, "h2", "main", at.Add(time.Second))
	wakes("a new head while the invalidation is unread", "")
	write("acme/widgets", 9, "h2", "release", at.Add(2*time.Second))
	wakes("a new base while the invalidation is unread", "")
	invalidate("acme/gadgets", 8, false)
	write("acme/gadgets", 8, "h1", "main", at)
	wakes("a new open row of another watched repository with an unread invalidation", "")
	write("acme/widgets", 7, "h2", "main", at.Add(time.Second))
	wakes("a new head with no window facts")
}

// An opened delivery whose attribution is complete stores its head row through
// insertHeadForAttribution before upsertHeadRow, so the row is already open when the upsert runs.
// That write wakes the window's reader by the same rule: while an event's invalidation of the pull
// request's readiness is unread, and not without one.
func TestGitHubReadinessAttributedOpenedHeadWakesWindowReader(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, _ := newReadinessTestReconcile(t)
	seedWindowRepository(t, ctx, r.pool)
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, req *http.Request) {
		t.Errorf("#%s's commit messages were paged; a cut envelope reads none", req.PathValue("number"))
		mustEncode(t, w, []any{})
	})
	intake := newIntake(tuningFor(t), nil, r.pool, nil, fake.newTestClient(), nil, nil, NewAttributor())
	listener := listenConn(t, ctx, r.pool, MergeWindowRefreshChannel)
	record := func(number int) []*pgconn.Notification {
		t.Helper()
		issue := seedHeadIssue(t, ctx, r.pool, number-100)
		if _, err := intake.recordPullRequestHead(ctx, map[string]string{
			"kind": "pr", "action": "opened", "merged": "false", "repo": "acme/widgets",
			"number": strconv.Itoa(number), "title": issue + " the work",
			"body": "The work, described at length.", "body_truncated": "true",
			"head_ref": "legion/" + issue, "head_repo": "stranger/widgets",
			"head_sha": fmt.Sprintf("%040d", number), "base_ref": "main",
			"url": fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number), "updated_at": "2026-03-01T00:00:00Z",
		}, number); err != nil {
			t.Fatalf("record the opened delivery of #%d: %v", number, err)
		}
		var complete bool
		var state string
		if err := r.pool.QueryRow(ctx, `select attribution_complete, state from pull_request_heads
			where repo = 'acme/widgets' and number = $1`, number).Scan(&complete, &state); err != nil || !complete || state != "open" {
			t.Fatalf("control: #%d should be stored open with complete attribution, the path that writes the row first: complete=%t state=%q: %v",
				number, complete, state, err)
		}
		return notificationsBeforeMarker(t, ctx, r.pool, listener, MergeWindowRefreshChannel)
	}
	if wakes := record(185); len(wakes) != 0 {
		t.Fatalf("the opened delivery of #185, with no window facts, woke the reader for %q, want no wake: its window part wakes it", wakes[0].Payload)
	}
	if _, err := r.pool.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha, github_readiness_invalidated_at)
		values ('acme/widgets', 186, 'h0', clock_timestamp())`); err != nil {
		t.Fatal(err)
	}
	if wakes := record(186); len(wakes) != 1 || wakes[0].Payload != "" {
		t.Fatalf("the opened delivery of #186, whose invalidation is unread, woke the reader %d times, want once, naming no repository", len(wakes))
	}
}

type headWriteGate struct {
	*storetest.StatementGate
	attributionInsert atomic.Bool
}

func (g *headWriteGate) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == insertHeadForAttribution {
		g.attributionInsert.Store(true)
	}
	return g.StatementGate.TraceQueryStart(ctx, conn, data)
}

// One opened or synchronize delivery of a window repository's pull request reads that pull request
// by number once, as main does, though the readiness reader runs between the delivery's head write
// and its window part. A wake at the head write would let the reader read before the window part's
// invalidation commits and then read again for it. The gate holds the delivery after its head write
// has committed and before its window part starts, and runs the reader there if it was woken; the
// reads are counted from before the delivery is routed. The census is more than five minutes old,
// so a new open pull request, and one last read more than five minutes ago, is due at once.
func TestGitHubReadinessAnOpenOrSynchronizeReadsThePullOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, action string
		number       int
		head, before string
		attributed   bool
	}{
		{name: "opened", action: "opened", number: 20, head: "head-20"},
		{name: "opened from another repository, naming an issue", action: "opened", number: 21, head: "head-21", attributed: true},
		{name: "synchronize", action: "synchronize", number: 7, head: "head-7b", before: "head-7"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			f := newPushCensusFixture(t, "main", 1)
			gate := &headWriteGate{StatementGate: storetest.NewStatementGate()}
			f.in.pool = storetest.Traced(t, f.r.pool, gate, nil)
			listener := listenConn(t, ctx, f.r.pool, MergeWindowRefreshChannel)
			title, headRef, headRepo := "a change", fmt.Sprintf("branch-%d", tc.number), pushCensusRepo
			if tc.attributed {
				issue := seedHeadIssue(t, ctx, f.r.pool, tc.number)
				title, headRef, headRepo = issue+" the work", "legion/"+issue, "stranger/widgets"
			}
			f.advanceTo(t, f.clock.Now().Add(6*time.Minute))
			if requests := f.runTargeted(t); requests != 0 {
				t.Fatalf("control: the reader made %d GitHub requests before the delivery, want none due", requests)
			}
			notificationsBeforeMarker(t, ctx, f.r.pool, listener, MergeWindowRefreshChannel)
			pull := pullAt(tc.number, "main", "base", "REVIEW_REQUIRED")
			pull["headRefOid"], pull["headRefName"] = tc.head, headRef
			pull["potentialMergeCommit"] = map[string]any{"oid": "merge-" + tc.head, "parents": map[string]any{
				"nodes": []any{map[string]any{"oid": "base"}, map[string]any{"oid": tc.head}},
			}}
			f.fake.mu.Lock()
			if tc.before == "" {
				f.fake.pulls = append(f.fake.pulls, pull)
			} else {
				f.fake.pulls[0] = pull
			}
			f.fake.direct[tc.number] = pull
			readsBefore := f.fake.initialReads[tc.number]
			f.fake.mu.Unlock()
			now, err := f.r.windowClock(ctx)
			if err != nil {
				t.Fatal(err)
			}
			body := windowPullRequestBody(tc.action, tc.number, tc.head, now.UTC().Format(time.RFC3339Nano), 1, 2, 1)
			event := body["pull_request"].(map[string]any)
			event["id"], event["title"] = testPullRequestID(pushCensusRepo, tc.number), title
			event["head"].(map[string]any)["ref"] = headRef
			event["head"].(map[string]any)["repo"] = map[string]any{"full_name": headRepo}
			event["base"].(map[string]any)["repo"].(map[string]any)["id"] = testRepositoryID(pushCensusRepo)
			if tc.attributed {
				event["body"] = strings.Repeat("The work, described at length. ", 4000)
			}
			if tc.before != "" {
				body["before"], body["after"] = tc.before, tc.head
			}
			delivery := fmt.Sprintf("readiness-once-%s-%d", tc.action, tc.number)
			envelope := contracts.GithubEnvelope(contracts.GithubEnvelopeInput{Event: "pull_request", Delivery: delivery,
				EventID: delivery, TraceID: delivery, Body: body})
			var held, heldWoken bool
			gate.Arm(func(statement pgx.TraceQueryStartData) bool {
				return strings.Contains(statement.SQL, "from applied_deliveries where delivery_id") &&
					len(statement.Args) == 2 && statement.Args[1] == effectMergeWindow
			}, func(context.Context, *pgx.Conn) {
				held = true
				if len(notificationsBeforeMarker(t, ctx, f.r.pool, listener, MergeWindowRefreshChannel)) > 0 {
					heldWoken = true
					f.runTargeted(t)
				}
			})
			named, requests := f.named.Load(), f.requests.Load()
			if _, err := f.in.route(ctx, nil, &envelope); err != nil {
				t.Fatalf("route the %s delivery of #%d: %v", tc.action, tc.number, err)
			}
			if !held {
				t.Fatal("control: the gate did not hold the delivery between its head write and its window part")
			}
			switch {
			case tc.attributed:
				var complete bool
				if err := f.r.pool.QueryRow(ctx, `select attribution_complete from pull_request_heads where repo = $1 and number = $2`,
					pushCensusRepo, tc.number).Scan(&complete); err != nil || !complete || !gate.attributionInsert.Load() {
					t.Fatalf("control: #%d's head row has complete attribution %t (%v), stored through insertHeadForAttribution %t; want both",
						tc.number, complete, err, gate.attributionInsert.Load())
				}
			case tc.before != "":
				if gate.attributionInsert.Load() {
					t.Fatalf("control: the synchronize delivery of #%d stored its row through insertHeadForAttribution, want the upsert of its stored row", tc.number)
				}
			}
			if len(notificationsBeforeMarker(t, ctx, f.r.pool, listener, MergeWindowRefreshChannel)) == 0 {
				t.Fatal("the delivery's window part did not wake the reader")
			}
			f.runTargeted(t)
			f.advanceTo(t, f.clock.Now().Add(30*time.Second))
			if _, err := f.r.pool.Exec(ctx, `update pull_request_window_facts
				set github_readiness_invalidated_at = github_readiness_invalidated_at - interval '30 seconds'
				where repo = $1 and github_readiness_invalidated_at is not null`, pushCensusRepo); err != nil {
				t.Fatal(err)
			}
			f.runTargeted(t)
			f.fake.mu.Lock()
			reads := f.fake.initialReads[tc.number] - readsBefore
			f.fake.mu.Unlock()
			t.Logf("%s of #%d: %d by-number reads of it, %d named GraphQL requests, %d GraphQL requests in all; woken at the gate: %t; stored through insertHeadForAttribution: %t",
				tc.action, tc.number, reads, f.named.Load()-named, f.requests.Load()-requests, heldWoken, gate.attributionInsert.Load())
			if reads != 1 || f.named.Load()-named != 1 {
				t.Errorf("the %s delivery of #%d made %d by-number reads of it in %d named GraphQL requests, want one, as main makes",
					tc.action, tc.number, reads, f.named.Load()-named)
			}
			var head string
			var served bool
			if err := f.r.pool.QueryRow(ctx, `select coalesce(github_readiness->>'head', ''),
				coalesce(github_readiness_invalidated_at < (github_readiness->>'read_at')::timestamptz, false)
				from pull_request_window_facts where repo = $1 and number = $2`, pushCensusRepo, tc.number).Scan(&head, &served); err != nil ||
				head != tc.head || !served {
				t.Errorf("control: #%d's evidence names head %q with its invalidation served %t (%v), want %s, served", tc.number, head, served, err, tc.head)
			}
		})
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
			next, err := f.r.refreshGitHubReadiness(ctx)
			if err != nil && !errors.Is(err, errReadinessIncomplete) {
				t.Fatal(err)
			}
			if next.IsZero() {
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

type statementFailure struct {
	sql     string
	mu      sync.Mutex
	running map[*pgx.Conn]bool
	once    sync.Once
	failed  chan struct{}
}

func (s *statementFailure) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == s.sql {
		s.mu.Lock()
		s.running[conn] = true
		s.mu.Unlock()
	}
	return ctx
}

func (s *statementFailure) TraceQueryEnd(_ context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	s.mu.Lock()
	ran := s.running[conn]
	delete(s.running, conn)
	s.mu.Unlock()
	if ran && data.Err != nil {
		s.once.Do(func() { close(s.failed) })
	}
}

// An opened delivery whose head write fails at the statement that wakes the readiness reader for a
// new open row (attributionHeadOpenWake) is handed back, and its next delivery stores the head row
// once the fault ends. The fault is the merge window's repository table moved away until that
// statement has failed once.
func TestGitHubReadinessAnOpenedDeliveryWhoseWakeFailsStoresItsHeadRowLater(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, title, ref string
		credited         bool
	}{{"naming an issue", " the work", "legion/", true}, {"naming no issue", "plain work", "plain", false}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedDeliverySettings(t, ctx, pool)
			seedWindowRepository(t, ctx, pool)
			issue := seedHeadIssue(t, ctx, pool, 84)
			fake := newFakeGitHub(t)
			fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, req *http.Request) { mustEncode(t, w, []any{}) })
			tuningFor(t).headWriteRedeliverAfter = 50 * time.Millisecond
			tuningFor(t).headWriteMaxDeliveries = 1000
			fault := &statementFailure{sql: attributionHeadOpenWake, running: map[*pgx.Conn]bool{}, failed: make(chan struct{})}
			client := intakeTestClient(t)
			in := newIntake(tuningFor(t), client, storetest.Traced(t, pool, fault, nil), deliveryTestLeases(t, pool), fake.newTestClient(),
				events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
			startIntake(t, in)
			awaitBoundDurable(t, client)
			title, ref := row.title, row.ref
			if row.credited {
				title, ref = issue+title, ref+issue
			}
			if _, err := pool.Exec(ctx, `alter table merge_window_repositories rename to merge_window_repositories_away`); err != nil {
				t.Fatal(err)
			}
			publishPullRequestEnvelope(t, client, "acme", "widgets", 185, map[string]string{"kind": "pr", "repo": "acme/widgets", "number": "185",
				"action": "opened", "merged": "false", "title": title, "body": "The work, described at length.", "body_truncated": "true",
				"head_ref": ref, "head_repo": "stranger/widgets", "head_sha": "8484848484848484848484848484848484848484", "base_ref": "main",
				"url": "https://github.com/acme/widgets/pull/185", "updated_at": "2026-03-01T00:00:00Z"})
			testwait.Receive(t, "the head write's wake for the new open row to fail", fault.failed)
			if _, err := pool.Exec(ctx, `alter table merge_window_repositories_away rename to merge_window_repositories`); err != nil {
				t.Fatal(err)
			}
			testwait.Until(t, "a later delivery of the opened event to store #185's head row", func() (int, bool) {
				var rows int
				if err := pool.QueryRow(ctx, `select count(*) from pull_request_heads where repo = 'acme/widgets' and number = 185`).Scan(&rows); err != nil {
					t.Fatal(err)
				}
				return rows, rows == 1
			})
		})
	}
}
