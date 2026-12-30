package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
)

func newReadinessTestReconcile(t *testing.T, repos ...string) (*WindowReconcile, *windowTestGitHub) {
	t.Helper()
	return newReadinessTestReconcileWithClock(t, clocktest.New(windowTestStart), repos...)
}

func newReadinessTestReconcileWithClock(t *testing.T, clock clock.Clock, repos ...string) (*WindowReconcile, *windowTestGitHub) {
	t.Helper()
	r, fake := newWindowTestReconcileWithClock(t, &windowTestCI{}, clock, repos...)
	r.WithGitHubReadiness([]string{"acme/widgets"})
	fake.readinessRepos = map[string]bool{"acme/widgets": true}
	return r, fake
}

func primeReadiness(t *testing.T, r *WindowReconcile) {
	t.Helper()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := r.sweepGitHubReadiness(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestGitHubReadinessKeepsTheConflictPullIdentity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, observedBase string
		wantAuthority      bool
	}{
		{"same base", "base", true},
		{"base moved in the answer", "previous-base", false},
		{"missing observed base", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testGitHubReadinessConflictPullIdentity(t, tc.observedBase, tc.wantAuthority)
		})
	}
}

func testGitHubReadinessConflictPullIdentity(t *testing.T, observedBase string, wantAuthority bool) {
	t.Helper()
	r, fake := newReadinessTestReconcile(t)
	const repositoryID int64 = 3000000017
	const pullID int64 = 9007199254740993
	pull := func(repository, id string) map[string]any {
		p := readinessTestPull("CONFLICTING", "base")
		p["fullDatabaseId"] = id
		p["repository"] = map[string]any{"fullDatabaseId": repository}
		if observedBase != "" {
			p["baseRefOid"] = observedBase
		} else {
			delete(p, "baseRefOid")
		}
		return p
	}
	fake.pulls = []map[string]any{pull("3000000017", "9007199254740993")}
	fake.direct[7] = pull("3000000018", "9007199254740994")
	fake.readinessQueryTime = func(_ string, query string) {
		if strings.Contains(query, "reviewRequests{totalCount}") &&
			(strings.Count(query, "fullDatabaseId") < 2 || !strings.Contains(query, "repository{fullDatabaseId}")) {
			t.Errorf("the GitHub readiness query did not ask for both IDs of its pull: %s", query)
		}
	}
	require := func(label string, wantRepository, wantPull int64) {
		t.Helper()
		if !wantAuthority {
			wantRepository, wantPull = 0, 0
		}
		var repo, pull int64
		var conflict, base string
		err := r.pool.QueryRow(t.Context(), `select
			coalesce((github_readiness->>'repository_id')::bigint, 0),
			coalesce((github_readiness->>'pull_id')::bigint, 0),
			github_readiness->>'conflict', github_readiness->>'base'
			from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&repo, &pull, &conflict, &base)
		if err != nil || conflict != "CONFLICTING" || base != "base" || repo != wantRepository || pull != wantPull {
			t.Errorf("%s stored conflict %q at %q with IDs %d/%d, want CONFLICTING at base with %d/%d: %v",
				label, conflict, base, repo, pull, wantRepository, wantPull, err)
		}
	}
	primeReadiness(t, r)
	require("census", repositoryID, pullID)
	if _, err := r.pool.Exec(t.Context(), `update pull_request_window_facts set github_readiness_invalidated_at = clock_timestamp()
		where repo = 'acme/widgets' and number = 7`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.refreshGitHubReadiness(t.Context()); err != nil {
		t.Fatal(err)
	}
	require("targeted repair", repositoryID+1, pullID+1)
}

func TestNativeConflictReadinessCensusRequiresCurrentPullIdentity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, id                  string
		native, replace, complete bool
	}{
		{"stable native identity", "700", true, false, true},
		{"missing native pull identity", "", true, false, false},
		{"wrong native pull identity", "701", true, false, false},
		{"native pull replaced during confirmation", "700", true, true, false},
		{"legacy conflict without identity", "", false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			const repo = "acme/widgets"
			r, fake := newReadinessTestReconcile(t)
			seedWindowRepository(t, ctx, r.pool)
			if tc.native {
				seedNativeConflictReadinessSubject(t, r, repo)
			}
			pull := func(id string) map[string]any {
				p := readinessTestPull("CONFLICTING", "base")
				p["baseRefOid"] = "base"
				p["repository"] = map[string]any{"fullDatabaseId": "300"}
				if id != "" {
					p["fullDatabaseId"] = id
				}
				return p
			}
			fake.pulls = []map[string]any{pull(tc.id)}
			fake.direct[7] = fake.pulls[0]
			if tc.replace {
				for n := 8; n <= 107; n++ {
					p := windowTestPull(n, "main")
					p["mergeable"], p["reviewDecision"] = "UNKNOWN", "REVIEW_REQUIRED"
					p["baseRef"] = map[string]any{"target": map[string]any{"oid": "base"}}
					fake.pulls = append(fake.pulls, p)
				}
			}
			confirmations := 0
			fake.readinessQueryTime = func(_, query string) {
				if !strings.Contains(query, "pullRequests(states:OPEN") || strings.Contains(query, "potentialMergeCommit") {
					return
				}
				fake.mu.Lock()
				defer fake.mu.Unlock()
				confirmations++
				if tc.replace {
					fake.pulls[0] = pull("701")
				}
			}
			err := r.sweepGitHubReadiness(ctx)
			fake.mu.Lock()
			confirmed := confirmations
			fake.mu.Unlock()
			if tc.replace && confirmed < 2 {
				t.Fatalf("the probe did not cover both confirmation pages: %d", confirmed)
			}
			if (err == nil) != tc.complete {
				t.Errorf("census returned %v, want complete=%t", err, tc.complete)
			}
			var complete bool
			if err := r.pool.QueryRow(ctx, `select github_readiness_complete_at is not null
				from merge_window_repositories where repo=$1`, repo).Scan(&complete); err != nil || complete != tc.complete {
				t.Errorf("the persisted completeness marker = %t, want %t: %v", complete, tc.complete, err)
			}
			if got := readGitHubReadinessTest(t, r)["conflict"]; got != "CONFLICTING" {
				t.Errorf("the same native observation must still block a merge: %v", got)
			}
		})
	}
}

func seedNativeConflictReadinessSubject(t *testing.T, r *WindowReconcile, repo string) {
	t.Helper()
	ctx := t.Context()
	seedLinkIssues(t, ctx, r.pool, 1)
	if err := ConfigureTaskReadinessRepositories(ctx, r.pool, []string{repo}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `
		update pull_request_heads set pull_repository_id = 300, pull_request_id = 700
		where repo = 'acme/widgets' and number = 7;
		insert into workflow_task_slots (issue_key, task_key, task_id) values ('LINK-1', 'default/work', 'work');
		insert into workflow_task_pull_requests (repo, number, issue_key, task_key)
		values ('acme/widgets', 7, 'LINK-1', 'default/work')`); err != nil {
		t.Fatal(err)
	}
	var state, head, base string
	var repositoryID, pullID int64
	if err := r.pool.QueryRow(ctx, `select state, head_sha, base_ref, pull_repository_id, pull_request_id
		from pull_request_heads where repo = $1 and number = 7`, repo).Scan(&state, &head, &base, &repositoryID, &pullID); err != nil ||
		state != "open" || head != "head-7" || base != "main" || repositoryID != 300 || pullID != 700 {
		t.Fatalf("native conflict subject = %s %s %s %d/%d: %v", state, head, base, repositoryID, pullID, err)
	}
}

func TestReadinessCensusRequiresTheExactNativeTerminalPull(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, state, id  string
		native, complete bool
	}{
		{"exact native closed pull", "CLOSED", "700", true, true},
		{"native replacement closed", "CLOSED", "701", true, false},
		{"native merge without pull ID", "MERGED", "", true, false},
		{"legacy closed pull without identity", "CLOSED", "", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			const repo = "acme/widgets"
			r, fake := newReadinessTestReconcile(t)
			seedWindowRepository(t, ctx, r.pool)
			if tc.native {
				seedNativeConflictReadinessSubject(t, r, repo)
			}
			incomplete := readinessTestPull("CONFLICTING", "base")
			delete(incomplete, "baseRef")
			fake.pulls = []map[string]any{incomplete}
			other := func(number int) map[string]any {
				p := windowTestPull(number, "main")
				p["mergeable"], p["reviewDecision"] = "UNKNOWN", "REVIEW_REQUIRED"
				p["baseRef"] = map[string]any{"target": map[string]any{"oid": "base"}}
				return p
			}
			for n := 8; n <= 107; n++ {
				fake.pulls = append(fake.pulls, other(n))
			}
			terminal := windowTestPull(7, "main")
			terminal["state"] = tc.state
			terminal["repository"] = map[string]any{"fullDatabaseId": "300"}
			if tc.id != "" {
				terminal["fullDatabaseId"] = tc.id
			}
			fake.direct[7] = terminal
			confirmations, direct := 0, 0
			fake.readinessQueryTime = func(_, query string) {
				fake.mu.Lock()
				defer fake.mu.Unlock()
				if strings.Contains(query, "pullRequests(states:OPEN") && !strings.Contains(query, "potentialMergeCommit") {
					confirmations++
					fake.pulls[0] = other(108)
				}
				if strings.Contains(query, "p0:pullRequest") {
					direct++
				}
			}
			err := r.sweepGitHubReadiness(ctx)
			fake.mu.Lock()
			confirmed, reread := confirmations, direct
			fake.mu.Unlock()
			if confirmed != 2 || reread != 1 {
				t.Fatalf("wanted two confirmation pages and a direct terminal read, got %d and %d", confirmed, reread)
			}
			if (err == nil) != tc.complete {
				t.Errorf("census returned %v, want complete=%t", err, tc.complete)
			}
			var complete bool
			if err := r.pool.QueryRow(ctx, `select github_readiness_complete_at is not null
				from merge_window_repositories where repo=$1`, repo).Scan(&complete); err != nil || complete != tc.complete {
				t.Errorf("the persisted completeness marker = %t, want %t: %v", complete, tc.complete, err)
			}
		})
	}
}

// TestReadinessCoverageUsesOnlyTheCompletionClock checks the migrated schema
// and the sweep together: a successful sweep records coverage without storing a queue.
func TestReadinessCoverageUsesOnlyTheCompletionClock(t *testing.T) {
	t.Parallel()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	primeReadiness(t, r)
	var covered, hasQueue bool
	if err := r.pool.QueryRow(t.Context(), `select github_readiness_complete_at is not null,
		to_jsonb(r) ? 'github_readiness_queue' from merge_window_repositories r where repo = 'acme/widgets'`).
		Scan(&covered, &hasQueue); err != nil {
		t.Fatal(err)
	}
	if !covered || hasQueue {
		t.Fatalf("coverage clock recorded = %t, unused queue column present = %t; want true, false", covered, hasQueue)
	}
}

// TestReadinessLabelDeliveryOnlyWakesForAChange hears a new label journal row,
// then replays the now-old event under a different delivery ID and hears nothing.
func TestReadinessLabelDeliveryOnlyWakesForAChange(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	const channel = mergewindow.MergeWindowChannel
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	primeReadiness(t, r)
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{repo},
		heldDurable: heldDurable{tuning: tuningFor(t)}}
	apply := func(id, action, at string) {
		t.Helper()
		e := windowBodyEnvelope(t, id, "pr.7", "pull_request", windowPullRequestBody(action, 7, "head-7", at, 1, 2, 1))
		if _, err := in.route(ctx, nil, e); err != nil {
			t.Fatal(err)
		}
	}
	const old = "2026-09-03T12:03:00Z"
	conn := listenConn(t, ctx, r.pool, channel)
	apply("add-label", "labeled", old)
	requireNotifiedBeforeMarker(t, ctx, r.pool, conn, channel, "new label", true)
	apply("remove-label", "unlabeled", "2026-09-03T12:04:00Z")
	conn = listenConn(t, ctx, r.pool, channel)
	apply("another-delivery-of-add-label", "labeled", old)
	requireNotifiedBeforeMarker(t, ctx, r.pool, conn, channel, "old label with no journal or fact change", false)
}

// TestReadinessCheckRunUsesTheSettlementProgressOrder rejects a phase that is
// not ahead and recognizes a later phase regardless of case.
func TestReadinessCheckRunUsesTheSettlementProgressOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		delivered, observed string
		answered            bool
	}{
		{"queued", "In_Progress", true},
		{"requested", "PENDING", false},
		{"queued", "requested", false},
		{"waiting", "queued", true},
	} {
		status := windowReadinessStatus{SHA: "head", Context: "build", App: 7, Run: 23, State: tc.delivered}
		rollup := &mergewindow.GitHubReadinessChecks{Commit: "head", Contexts: []mergewindow.GitHubCheckEvidence{
			{Name: "build", App: 7, Run: 23, State: tc.observed},
		}}
		if got := status.answeredBy(rollup); got != tc.answered {
			t.Errorf("read %q answers delivered %q = %t, want %t", tc.observed, tc.delivered, got, tc.answered)
		}
	}
}

// TestReadinessCheckRunKeepsTheQueuedWatermark refuses later deliveries of
// less-advanced states on the same run.
func TestReadinessCheckRunKeepsTheQueuedWatermark(t *testing.T) {
	t.Parallel()
	queued := windowReadinessStatus{SHA: "head", Context: "build", App: 7, Run: 23, State: "queued", At: windowTestStart}
	for _, state := range []string{"waiting", "requested"} {
		f := windowReadinessFence{}
		f.rememberStatus(queued)
		later := queued
		later.State, later.At = state, queued.At.Add(time.Second)
		f.rememberStatus(later)
		if len(f.Statuses) != 1 || f.Statuses[0] != queued {
			t.Errorf("a later %s delivery replaced the queued watermark: %+v", state, f.Statuses)
		}
	}
	waiting := &mergewindow.GitHubReadinessChecks{Commit: "head", Contexts: []mergewindow.GitHubCheckEvidence{
		{Name: "build", App: 7, Run: 23, State: "WAITING", At: windowTestStart.Add(time.Second)},
	}}
	if queued.answeredBy(waiting) {
		t.Fatal("a later WAITING read answered a QUEUED watermark")
	}
}

// TestReadinessNewerPendingRunMasksAnOlderSuccess holds an old successful
// rollup unread when the next run is pending, regardless of its phase rank.
func TestReadinessNewerPendingRunMasksAnOlderSuccess(t *testing.T) {
	t.Parallel()
	done := windowReadinessStatus{SHA: "head", Context: "build", App: 7, Run: 23, State: "completed", Conclusion: "success", At: windowTestStart}
	pending := done
	pending.Run, pending.State, pending.Conclusion = 24, "pending", ""
	f := windowReadinessFence{}
	f.rememberStatus(done)
	out := &mergewindow.GitHubReadiness{Head: "head", Rules: &mergewindow.GitHubReadinessRules{Required: []string{"build"}},
		HeadChecks: &mergewindow.GitHubReadinessChecks{Commit: "head", Contexts: []mergewindow.GitHubCheckEvidence{
			{Name: "build", App: 7, Run: 23, State: "COMPLETED", Conclusion: "SUCCESS", At: windowTestStart},
		}}}
	f.applyChecks(out, nil)
	if out.HeadChecks == nil {
		t.Fatal("the completed watermark did not accept its successful run")
	}
	f.applyChecks(out, []windowReadinessStatus{pending})
	if out.HeadChecks != nil {
		t.Fatalf("run 23 stayed readable after pending run 24: %+v", out.HeadChecks)
	}
}

// TestReadinessRecordsWhyACheckRollupIsUnread distinguishes a mismatched
// commit from a complete empty rollup, without inventing head check evidence.
func TestReadinessRecordsWhyACheckRollupIsUnread(t *testing.T) {
	t.Parallel()
	const name = "acme/widgets"
	repo, err := settingRepo(name)
	if err != nil {
		t.Fatal(err)
	}
	body := readinessTestPull("MERGEABLE", "base")
	body["readinessHead"] = readinessCheckRollup("wrong-head", "ci", "COMPLETED", "SUCCESS", 23)
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	var pull windowGitHubPull
	if err := json.Unmarshal(raw, &pull); err != nil {
		t.Fatal(err)
	}
	cost := &windowPassCost{}
	cost.rememberReadinessRules(repo, windowRulesRead{branch: "main"}, nil, windowTestStart, time.Time{})
	r := &WindowReconcile{}
	got := r.githubReadiness(t.Context(), windowReadinessRepo{windowRepo: repo, trunk: "main"}, pull, windowTestStart, cost)
	if got.HeadChecks != nil || !strings.Contains(cost.unread[PullRequestKey{Repo: name, Number: 7}]["github_readiness_head_checks"], "wrong-head") {
		t.Fatalf("mismatched commit: checks = %+v, unread causes = %v", got.HeadChecks, cost.unread)
	}
}

// TestGitHubReadinessSweepsDoNotChangeTheCompletedWindowInput advances the two
// observation clocks without changing the evaluator's input fingerprint.
func TestGitHubReadinessSweepsDoNotChangeTheCompletedWindowInput(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.app.permissions["checks"] = "write"
	fake.app.scopedRepositoryID = 7
	fake.app.handle("GET /repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"id": fake.app.scopedRepositoryID, "full_name": repo})
	})
	p := readinessTestPull("MERGEABLE", "base")
	p["isDraft"] = true
	fake.pulls = []map[string]any{p}
	primeReadiness(t, r)
	now, err := r.windowClock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	a := windowAttributor()
	e := &mergewindow.Evaluator{
		Pool: r.pool, GitHub: r.github, Repos: []string{repo}, Clock: clocktest.New(now),
		Load: func(ctx context.Context, repo string, at time.Time) (mergewindow.Snapshot, error) {
			return a.LoadEveryWindowSnapshot(ctx, r.pool, repo, at)
		},
	}
	read := func() (string, time.Time, time.Time) {
		t.Helper()
		s, err := e.Load(ctx, repo, now)
		if err != nil {
			t.Fatal(err)
		}
		if s.GitHubReadinessCompleteAt == nil || len(s.PullRequests) != 1 || s.PullRequests[0].GitHubReadiness == nil {
			t.Fatalf("the snapshot does not carry both readiness clocks: %+v", s)
		}
		e.Pass(ctx)
		var fingerprint string
		if err := r.pool.QueryRow(ctx, `select completed from merge_window_passes where repo = $1`, repo).Scan(&fingerprint); err != nil || fingerprint == "" {
			t.Fatalf("the evaluator did not complete the input: %q (%v)", fingerprint, err)
		}
		return fingerprint, *s.GitHubReadinessCompleteAt, s.PullRequests[0].GitHubReadiness.ReadAt
	}
	before, firstSweep, firstPR := read()
	if err := r.sweepGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	after, secondSweep, secondPR := read()
	if !secondSweep.After(firstSweep) || !secondPR.After(firstPR) {
		t.Fatalf("the second sweep did not advance both readiness clocks: %v to %v, %v to %v", firstSweep, secondSweep, firstPR, secondPR)
	}
	if after != before {
		t.Fatalf("the same GitHub answers changed the completed input from %s to %s", before, after)
	}
}

func readinessTestPull(mergeable, parent string) map[string]any {
	p := windowTestPull(7, "main")
	p["baseRef"] = map[string]any{"target": map[string]any{"oid": "base"}}
	p["reviewDecision"], p["mergeable"] = "APPROVED", mergeable
	p["statusCheckRollup"] = nil
	p["potentialMergeCommit"] = map[string]any{
		"oid": "test-merge", "parents": map[string]any{"nodes": []any{map[string]any{"oid": parent}, map[string]any{"oid": "head-7"}}},
		"statusCheckRollup": nil,
	}
	return p
}

func readGitHubReadinessTest(t *testing.T, r *WindowReconcile) map[string]any {
	t.Helper()
	var raw []byte
	if err := r.pool.QueryRow(t.Context(), `select to_jsonb(f)->'github_readiness' from pull_request_window_facts f
		where repo = 'acme/widgets' and number = 7`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &got) != nil || got == nil {
		t.Fatalf("reconcile did not record a GitHub readiness observation: %s", raw)
	}
	return got
}

// TestGitHubReadinessRepair records both the observed head and the current
// target base and does not accept a test merge built on a stale base.
func TestGitHubReadinessRepair(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, mergeable, parent, conflict string
	}{
		{"scope", "MERGEABLE", "base", "MERGEABLE"},
		{"explicit_unknown", "UNKNOWN", "base", "UNKNOWN"},
		{"stale_base", "MERGEABLE", "previous-base", "UNKNOWN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, fake := newReadinessTestReconcile(t)
			fake.pulls = []map[string]any{readinessTestPull(tc.mergeable, tc.parent)}
			if err := r.Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := r.sweepGitHubReadiness(t.Context()); (err != nil) != (tc.name == "stale_base") {
				t.Fatalf("%s: unexpected sweep result %v", tc.name, err)
			}
			got := readGitHubReadinessTest(t, r)
			if got["head"] != "head-7" || got["base_ref"] != "main" || got["base"] != "base" ||
				got["review"] != "APPROVED" || got["conflict"] != tc.conflict {
				t.Fatalf("wrong observation at head-7 and main@base: %v", got)
			}
			if got["rules"] == nil {
				t.Fatalf("the already-read rules for main were not attached: %v", got)
			}
			if tc.name == "stale_base" && (got["merge_commit"] != nil || got["merge_checks"] != nil || got["head_checks"] == nil) {
				t.Fatalf("a stale test merge supplied evidence, or the current head's checks were lost: %v", got)
			}
		})
	}
}

func newPrimedReadinessIntake(t *testing.T) (*WindowReconcile, *windowTestGitHub, *Intake) {
	t.Helper()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	primeReadiness(t, r)
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(),
		windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	return r, fake, in
}

// TestGitHubReadinessRepairsWhileCensusWaits uses a committed delivery to
// wake the independent repair while the ordinary census is still blocked.
func TestGitHubReadinessRepairsWhileCensusWaits(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"status", "policy", "review_change"} {
		t.Run(kind, func(t *testing.T) {
			r, fake, in := newPrimedReadinessIntake(t)
			var e *contracts.Envelope
			var unread string
			switch kind {
			case "status":
				unread = "head_checks"
				e = readinessDelivery(t, "status", map[string]any{
					"id": 31, "sha": "head-7", "context": "ci-ok", "state": "pending", "created_at": "2026-09-03T12:03:00Z",
					"repository": map[string]any{"full_name": "acme/widgets"},
				})
			case "policy":
				unread = "rules"
				e = readinessPolicy(t, "ci-new")
			case "review_change":
				unread = "review"
				e = windowBodyEnvelope(t, "review", "pr.7.review", "pull_request_review",
					windowReviewBody(7, 701, "bob", "changes_requested", "head-7", "head-7", "2026-09-03T12:03:00Z"))
			}
			testReadinessRepairWhileCensusWaits(t, r, fake, in, e, kind, unread)
		})
	}
}

// TestGitHubReadinessLabelOnlyDeliveryKeepsTheObservation journals a label
// change without invalidating the GitHub review decision.
func TestGitHubReadinessLabelOnlyDeliveryKeepsTheObservation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, _, in := newPrimedReadinessIntake(t)
	e := windowBodyEnvelope(t, "label", "pr.7", "pull_request", windowPullRequestBody("unlabeled", 7, "head-7", "2026-09-03T12:03:00Z", 1, 2, 1))
	if _, err := in.route(ctx, nil, e); err != nil {
		t.Fatal(err)
	}
	var journaled bool
	if err := r.pool.QueryRow(ctx, `select exists(select from merge_window_events
		where repo='acme/widgets' and number=7 and head='head-7' and kind='unlabeled' and source='github')`).Scan(&journaled); err != nil || !journaled {
		t.Fatalf("label-only delivery did not reach the verdict journal: %v", err)
	}
	if got := readGitHubReadinessTest(t, r)["review"]; got != "APPROVED" {
		t.Fatalf("label-only delivery lost the readiness observation: %v", got)
	}
}

// TestGitHubReadinessRejectsAStalePositiveAfterDelivery holds the review
// unread even if a sweep that started after the change reads the old decision.
func TestGitHubReadinessRejectsAStalePositiveAfterDelivery(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, _, in := newPrimedReadinessIntake(t)
	e := windowBodyEnvelope(t, "review", "pr.7.review", "pull_request_review",
		windowReviewBody(7, 701, "bob", "changes_requested", "head-7", "head-7", "2026-09-03T12:03:00Z"))
	if _, err := in.route(ctx, nil, e); err != nil {
		t.Fatal(err)
	}
	if err := r.sweepGitHubReadiness(ctx); err == nil {
		t.Fatal("the stale review response made the sweep complete")
	}
	if got := readGitHubReadinessTest(t, r)["review"]; got != nil && got != "" {
		t.Fatalf("delivery of changes requested left the review readable: %v", got)
	}
}

// TestGitHubReadinessChecksEventReadsTheObservedHeadsChecks stores readiness for
// h2 while the facts row still names h1: a checks event at h2 that names a newer
// ci-ok run than the stored one removes the stored head checks.
func TestGitHubReadinessChecksEventReadsTheObservedHeadsChecks(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	pool, ctx := deliveryTestPool(t)
	seedApprovedSeven(t, ctx, pool, "h1")
	recordWindowView(t, ctx, pool, 7, "h1", windowRecord(1, windowRecordRun{"ci-ok", 100, "success"}))
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{Repo: repo, Number: 7, HeadSHA: "h2", HeadRef: "feature", BaseRef: "main", State: "open"}); err != nil {
		t.Fatal(err)
	}
	stored := &mergewindow.GitHubReadiness{Head: "h2", BaseRef: "main",
		Rules: &mergewindow.GitHubReadinessRules{Ref: "main", Required: []string{"ci-ok"},
			Checks: mergewindow.BranchRules{CheckApps: map[string][]int64{"ci-ok": {15368}}}},
		HeadChecks: &mergewindow.GitHubReadinessChecks{Commit: "h2", Contexts: []mergewindow.GitHubCheckEvidence{
			{Name: "ci-ok", App: 15368, Run: 200, State: "COMPLETED", Conclusion: "SUCCESS"}}}}
	if _, err := pool.Exec(ctx, `update pull_request_window_facts set github_readiness = $2 where repo = $1 and number = 7`, repo, stored); err != nil {
		t.Fatal(err)
	}
	if err := laneWriteOfCIOK(t, ctx, pool, 300)(ctx); err != nil {
		t.Fatal(err)
	}
	var head string
	var got *mergewindow.GitHubReadiness
	if err := pool.QueryRow(ctx, `select head_sha, github_readiness from pull_request_window_facts
		where repo = $1 and number = 7`, repo).Scan(&head, &got); err != nil {
		t.Fatal(err)
	}
	if head != "h1" || got == nil || got.Head != "h2" {
		t.Fatalf("control: the facts row names %s and readiness %+v; want h1 and readiness for h2", head, got)
	}
	if got.HeadChecks != nil {
		t.Fatalf("ci-ok run 300 at h2 left run 200's head checks readable: %+v", got.HeadChecks)
	}
}

// TestGitHubReadinessChecksEventAfterASweepLockWaitReadsTheNewHeadsChecks holds
// a checks event at h2 behind the sweep's lock while the sweep replaces an h1
// observation with h2 and run 200; the event's run 300 must remove run 200.
func TestGitHubReadinessChecksEventAfterASweepLockWaitReadsTheNewHeadsChecks(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	pool, ctx := deliveryTestPool(t)
	seedApprovedSeven(t, ctx, pool, "h2")
	for n, head := range []string{"h1", "h2"} {
		recordWindowView(t, ctx, pool, 7, head, windowRecord(1, windowRecordRun{"ci-ok", int64(100 * (n + 1)), "success"}))
	}
	if tag, err := pool.Exec(ctx, `update pull_request_window_facts set github_readiness = '{"head":"h1","base_ref":"main"}' where repo=$1 and number=7`, repo); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("seed h1 observation on h2 facts row: %v (%v)", err, tag)
	}
	eventPool, eventPID := windowChecksConnection(t, pool, nil)
	record := laneWriteOfCIOK(t, ctx, eventPool, 300)
	eventDone, control := make(chan error, 1), make(chan error, 1)
	gate := storetest.NewStatementGate()
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "with checks as materialized")
	}, func(ctx context.Context, conn *pgx.Conn) {
		go func() {
			eventDone <- record(ctx)
		}()
		deadline, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		for deadline.Err() == nil {
			select {
			case err := <-eventDone:
				control <- fmt.Errorf("the checks event answered before queuing behind the sweep: %v", err)
				return
			default:
			}
			waiting, err := storetest.QueuedBehindBackend(deadline, &store.Store{Pool: pool}, conn.PgConn().PID(), eventPID)
			if err != nil || waiting {
				control <- err
				return
			}
			select {
			case <-deadline.Done():
			case <-time.After(10 * time.Millisecond):
			}
		}
		control <- fmt.Errorf("the checks event never queued behind the sweep backend: %w", deadline.Err())
	})
	writerPool, _ := windowChecksConnection(t, pool, gate)
	writer := WindowReconcile{pool: writerPool}
	parsed, err := settingRepo(repo)
	if err != nil {
		t.Fatal(err)
	}
	started, err := writer.windowClock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	o := &mergewindow.GitHubReadiness{Head: "h2", BaseRef: "main", Review: "APPROVED", Conflict: "UNKNOWN", MergeabilityPending: true, ReadAt: started,
		Rules: &mergewindow.GitHubReadinessRules{Ref: "main", Required: []string{"ci-ok"},
			Checks: mergewindow.BranchRules{CheckApps: map[string][]int64{"ci-ok": {15368}}}},
		HeadChecks: &mergewindow.GitHubReadinessChecks{Commit: "h2", Contexts: []mergewindow.GitHubCheckEvidence{
			{Name: "ci-ok", App: 15368, Run: 200, State: "COMPLETED", Conclusion: "SUCCESS"}}}}
	covered, err := writer.storeReadinessSubject(ctx, windowReadinessRepo{windowRepo: parsed, trunk: "main"},
		windowGitHubPull{Number: 7, State: "OPEN", Head: "h2", BaseRef: "main", Mergeable: "UNKNOWN"}, started, o, nil)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-control:
		if err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal("the sweep did not reach its gated write")
	}
	if !covered {
		t.Fatal("the sweep refused the run 200 observation")
	}
	select {
	case err := <-eventDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("the checks event did not complete")
	}
	var got *mergewindow.GitHubReadiness
	var settlement []byte
	if err := pool.QueryRow(ctx, `select f.github_readiness, c.settlement from pull_request_window_facts f
		join pull_request_event_window_checks c on c.repo=f.repo and c.number=f.number and c.head_sha=f.head_sha
		where f.repo=$1 and f.number=7`, repo).Scan(&got, &settlement); err != nil {
		t.Fatal(err)
	}
	if got == nil || got.Head != "h2" || !got.ReadAt.Equal(started) || !strings.Contains(string(settlement), "300") {
		t.Fatalf("control: expected the sweep to store h2 and the event to record run 300: observation=%+v settlement=%s", got, settlement)
	}
	if got.HeadChecks != nil {
		t.Fatalf("run 300 was recorded after a lock wait but left run 200 readable: %+v", got.HeadChecks.Contexts)
	}
}

// TestGitHubReadinessChecksEventDuringASweepsHeadMoveReadsTheNewHead runs a checks
// event at h2 while the sweep commits an h2 observation over a row that still names
// h1 at both its head and its observation: the event's run 300 must remove run 200.
func TestGitHubReadinessChecksEventDuringASweepsHeadMoveReadsTheNewHead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedApprovedSeven(t, ctx, pool, "h1")
	if tag, err := pool.Exec(ctx, `update pull_request_window_facts set github_readiness = '{"head":"h1","base_ref":"main"}'
		where repo = 'acme/widgets' and number = 7`); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("seed the h1 observation: %v (%v)", err, tag)
	}
	if tag, err := pool.Exec(ctx, `update pull_request_heads set head_sha = 'h2' where repo = 'acme/widgets' and number = 7`); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("move the head row to h2: %v (%v)", err, tag)
	}
	got, head := raceChecksEventWithSweepCommit(t, ctx, pool)
	if head != "h1" {
		t.Fatalf("control: the facts row names %s; want h1, the head before the move", head)
	}
	if got.HeadChecks != nil {
		t.Fatalf("run 300 at h2 was recorded during the sweep's head move but left run 200 readable: %+v", got.HeadChecks.Contexts)
	}
}

// TestGitHubReadinessChecksEventDuringASweepsFirstObservationReadsIt runs a checks
// event at h2 while the sweep commits the first facts row of #7: the event's run 300
// must remove the sweep's run 200.
func TestGitHubReadinessChecksEventDuringASweepsFirstObservationReadsIt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	got, head := raceChecksEventWithSweepCommit(t, ctx, pool)
	if head != "h2" {
		t.Fatalf("control: the facts row names %s; want h2, the sweep's own insert", head)
	}
	if got.HeadChecks != nil {
		t.Fatalf("run 300 at h2 was recorded during the sweep's first observation but left run 200 readable: %+v", got.HeadChecks.Contexts)
	}
}

// TestGitHubReadinessSweepsFirstObservationWaitsForALaneView starts the sweep's first
// observation of #7 while the lane's view of its head waits to commit: the sweep's run 200
// must meet the view's run 300.
func TestGitHubReadinessSweepsFirstObservationWaitsForALaneView(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	gate := storetest.NewStatementGate()
	lanePool, lane := windowChecksConnection(t, pool, gate)
	record := laneWriteOfCIOK(t, ctx, lanePool, 300)
	sweep := WindowReconcile{pool: pool}
	parsed, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	started, err := sweep.windowClock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	o := &mergewindow.GitHubReadiness{Head: "h2", BaseRef: "main", Review: "APPROVED", Conflict: "UNKNOWN", MergeabilityPending: true, ReadAt: started,
		Rules: &mergewindow.GitHubReadinessRules{Ref: "main", Required: []string{"ci-ok"},
			Checks: mergewindow.BranchRules{CheckApps: map[string][]int64{"ci-ok": {15368}}}},
		HeadChecks: &mergewindow.GitHubReadinessChecks{Commit: "h2", Contexts: []mergewindow.GitHubCheckEvidence{
			{Name: "ci-ok", App: 15368, Run: 200, State: "COMPLETED", Conclusion: "SUCCESS"}}}}
	sweepDone, control := make(chan error, 1), make(chan error, 1)
	gate.Arm(func(data pgx.TraceQueryStartData) bool { return data.SQL == "commit" }, func(ctx context.Context, _ *pgx.Conn) {
		go func() {
			_, err := sweep.storeReadinessSubject(ctx, windowReadinessRepo{windowRepo: parsed, trunk: "main"},
				windowGitHubPull{Number: 7, State: "OPEN", Head: "h2", BaseRef: "main", Mergeable: "UNKNOWN"}, started, o, nil)
			sweepDone <- err
		}()
		deadline, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		for {
			var waiting bool
			if err := pool.QueryRow(deadline, `select exists (select from pg_stat_activity
				where datname = current_database() and wait_event_type = 'Lock' and $1::int = any(pg_blocking_pids(pid)))`,
				int64(lane)).Scan(&waiting); err != nil || waiting {
				control <- err
				return
			}
			select {
			case err := <-sweepDone:
				sweepDone <- err
				control <- errors.New("the sweep's first observation finished before the lane's view committed")
				return
			case <-deadline.Done():
				control <- fmt.Errorf("the sweep neither finished nor waited on the lane: %w", deadline.Err())
				return
			case <-time.After(10 * time.Millisecond):
			}
		}
	})
	if err := record(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-control:
		if err != nil {
			t.Error(err)
		}
	default:
		t.Fatal("the lane's view did not reach its gated commit")
	}
	select {
	case err := <-sweepDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("the sweep did not complete")
	}
	var got *mergewindow.GitHubReadiness
	if err := pool.QueryRow(ctx, `select github_readiness from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got == nil || got.Head != "h2" {
		t.Fatalf("control: the sweep stored %+v, want its observation of h2", got)
	}
	if got.HeadChecks != nil {
		t.Fatalf("the sweep left run 200 readable beside the lane's run 300: %+v", got.HeadChecks.Contexts)
	}
}

// TestALaneViewOfAPullRequestWithoutFactsOwesNoRead: the window learns of the pull request from
// its own event or the open list, so a check of its head sends no read of it to GitHub.
func TestALaneViewOfAPullRequestWithoutFactsOwesNoRead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	if err := laneWriteOfCIOK(t, ctx, pool, 300)(ctx); err != nil {
		t.Fatal(err)
	}
	var views, facts int
	if err := pool.QueryRow(ctx, `select (select count(*) from pull_request_event_window_checks where repo = 'acme/widgets' and number = 7),
		(select count(*) from pull_request_window_facts where repo = 'acme/widgets' and number = 7)`).Scan(&views, &facts); err != nil {
		t.Fatal(err)
	}
	if views != 1 || facts != 0 {
		t.Errorf("the lane left %d views and %d facts rows of #7, want its view alone", views, facts)
	}
	parsed, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	r := WindowReconcile{pool: pool}
	if due, more, err := r.windowRepairsDue(ctx, parsed, true); err != nil || more || len(due) != 0 {
		t.Errorf("the lane's view of #7 owes reads of %v (more %t, %v), want none", due, more, err)
	}
}

func laneWriteOfCIOK(t *testing.T, ctx context.Context, pool *store.Pool, run int64) func(context.Context) error {
	t.Helper()
	cieventstest.ActivateLongAgo(t, pool)
	view := windowViewOf(windowRecord(1, windowRecordRun{"ci-ok", run, ""}))
	view.Evidence = mustWindowEvidence(t, ctx, pool, "h2")
	return func(ctx context.Context) error {
		_, err := recordWindowObservation(ctx, pool, "acme/widgets", 7, "h2", view, nil)
		return err
	}
}

func raceChecksEventWithSweepCommit(t *testing.T, ctx context.Context, pool *store.Pool) (*mergewindow.GitHubReadiness, string) {
	t.Helper()
	const repo = "acme/widgets"
	record := laneWriteOfCIOK(t, ctx, pool, 300)
	gate := storetest.NewStatementGate()
	writerPool, writer := windowChecksConnection(t, pool, gate)
	eventDone, control := make(chan error, 1), make(chan error, 1)
	gate.Arm(func(data pgx.TraceQueryStartData) bool { return data.SQL == "commit" }, func(ctx context.Context, _ *pgx.Conn) {
		go func() {
			eventDone <- record(ctx)
		}()
		deadline, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		for {
			select {
			case err := <-eventDone:
				eventDone <- err
				control <- nil
				return
			default:
			}
			var waiting bool
			if err := pool.QueryRow(deadline, `select exists (select from pg_stat_activity
				where datname = current_database() and wait_event_type = 'Lock' and $1::int = any(pg_blocking_pids(pid)))`,
				int64(writer)).Scan(&waiting); err != nil || waiting {
				control <- err
				return
			}
			select {
			case <-deadline.Done():
				control <- fmt.Errorf("the checks event neither finished nor waited on the sweep: %w", deadline.Err())
				return
			case <-time.After(10 * time.Millisecond):
			}
		}
	})
	sweep := WindowReconcile{pool: writerPool}
	parsed, err := settingRepo(repo)
	if err != nil {
		t.Fatal(err)
	}
	started, err := sweep.windowClock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	o := &mergewindow.GitHubReadiness{Head: "h2", BaseRef: "main", Review: "APPROVED", Conflict: "UNKNOWN", MergeabilityPending: true, ReadAt: started,
		Rules: &mergewindow.GitHubReadinessRules{Ref: "main", Required: []string{"ci-ok"},
			Checks: mergewindow.BranchRules{CheckApps: map[string][]int64{"ci-ok": {15368}}}},
		HeadChecks: &mergewindow.GitHubReadinessChecks{Commit: "h2", Contexts: []mergewindow.GitHubCheckEvidence{
			{Name: "ci-ok", App: 15368, Run: 200, State: "COMPLETED", Conclusion: "SUCCESS"}}}}
	covered, err := sweep.storeReadinessSubject(ctx, windowReadinessRepo{windowRepo: parsed, trunk: "main"},
		windowGitHubPull{Number: 7, State: "OPEN", Head: "h2", BaseRef: "main", Mergeable: "UNKNOWN"}, started, o, nil)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-control:
		if err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal("the sweep did not reach its gated commit")
	}
	if !covered {
		t.Fatal("control: the sweep refused the run 200 observation")
	}
	select {
	case err := <-eventDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("the checks event did not complete")
	}
	var got *mergewindow.GitHubReadiness
	var head string
	var settlement []byte
	if err := pool.QueryRow(ctx, `select f.github_readiness, f.head_sha, (select c.settlement from pull_request_event_window_checks c
			where c.repo = f.repo and c.number = f.number and c.head_sha = 'h2')
		from pull_request_window_facts f where f.repo = $1 and f.number = 7`, repo).Scan(&got, &head, &settlement); err != nil {
		t.Fatal(err)
	}
	if got == nil || got.Head != "h2" || !got.ReadAt.Equal(started) || !strings.Contains(string(settlement), "300") {
		t.Fatalf("control: expected the sweep to store h2 and the event to record run 300: observation=%+v settlement=%s", got, settlement)
	}
	return got, head
}

// TestGitHubReadinessSweepHoldsAnAdoptedObservationToTheChecksProjection adopts a
// newer stored observation whose run 200 the head's checks row has passed with
// run 300: the adopted observation must lose its head checks.
func TestGitHubReadinessSweepHoldsAnAdoptedObservationToTheChecksProjection(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedApprovedSeven(t, ctx, pool, "h2")
	recordWindowView(t, ctx, pool, 7, "h2", windowRecord(1, windowRecordRun{"ci-ok", 300, ""}))
	held, adopted, _ := storeUnderANewerObservation(t, ctx, pool, nil)
	if !adopted.ReadAt.Equal(held.ReadAt) {
		t.Fatalf("control: the sweep stored an observation read at %s; want the newer one read at %s adopted", adopted.ReadAt, held.ReadAt)
	}
	if adopted.HeadChecks != nil {
		t.Fatalf("the adopted observation kept run 200 after the head's checks row recorded run 300: %+v", adopted.HeadChecks.Contexts)
	}
}

// TestGitHubReadinessSweepComparesAnAdoptedObservationsChecksVersion writes the
// head's checks row while the sweep adopts a newer stored observation: the sweep
// must not count that observation as covered.
func TestGitHubReadinessSweepComparesAnAdoptedObservationsChecksVersion(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedApprovedSeven(t, ctx, pool, "h2")
	recordWindowView(t, ctx, pool, 7, "h2", windowRecord(1, windowRecordRun{"ci-ok", 200, "success"}))
	gate := storetest.NewStatementGate()
	wrote := make(chan error, 1)
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "with checks as materialized")
	}, func(ctx context.Context, _ *pgx.Conn) {
		tag, err := pool.Exec(ctx, `update pull_request_event_window_checks set settlement = settlement
			where repo = 'acme/widgets' and number = 7 and head_sha = 'h2'`)
		if err == nil && tag.RowsAffected() != 1 {
			err = fmt.Errorf("the write changed %d checks rows", tag.RowsAffected())
		}
		wrote <- err
	})
	held, adopted, covered := storeUnderANewerObservation(t, ctx, pool, gate)
	select {
	case err := <-wrote:
		if err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal("the sweep did not reach its gated write")
	}
	if !adopted.ReadAt.Equal(held.ReadAt) || adopted.HeadChecks == nil {
		t.Fatalf("control: want the newer observation stored with its run 200; got %+v", adopted)
	}
	if covered {
		t.Fatal("the sweep counted an adopted observation as covered after the head's checks row changed during its store")
	}
}

func storeUnderANewerObservation(t *testing.T, ctx context.Context, pool *store.Pool, gate *storetest.StatementGate) (held, stored *mergewindow.GitHubReadiness, covered bool) {
	t.Helper()
	const repo = "acme/widgets"
	writerPool := pool
	if gate != nil {
		writerPool, _ = windowChecksConnection(t, pool, gate)
	}
	sweep := WindowReconcile{pool: writerPool}
	parsed, err := settingRepo(repo)
	if err != nil {
		t.Fatal(err)
	}
	started, err := sweep.windowClock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	held = &mergewindow.GitHubReadiness{Head: "h2", BaseRef: "main", Base: "b1", Review: "APPROVED", Conflict: "UNKNOWN", ReadAt: started.Add(time.Minute),
		Rules: &mergewindow.GitHubReadinessRules{Ref: "main", Required: []string{"ci-ok"},
			Checks: mergewindow.BranchRules{CheckApps: map[string][]int64{"ci-ok": {15368}}}},
		HeadChecks: &mergewindow.GitHubReadinessChecks{Commit: "h2", Contexts: []mergewindow.GitHubCheckEvidence{
			{Name: "ci-ok", App: 15368, Run: 200, State: "COMPLETED", Conclusion: "SUCCESS"}}}}
	if tag, err := pool.Exec(ctx, `update pull_request_window_facts set github_readiness = $2 where repo = $1 and number = 7`, repo, held); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("store the newer observation: %v (%v)", err, tag)
	}
	o := &mergewindow.GitHubReadiness{Head: "h2", BaseRef: "main", Base: "b1", Review: "APPROVED", Conflict: "UNKNOWN", ReadAt: started}
	covered, err = sweep.storeReadinessSubject(ctx, windowReadinessRepo{windowRepo: parsed, trunk: "main"},
		windowGitHubPull{Number: 7, State: "OPEN", Head: "h2", BaseRef: "main", Mergeable: "UNKNOWN"}, started, o, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `select github_readiness from pull_request_window_facts where repo = $1 and number = 7`, repo).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored == nil {
		t.Fatal("control: the sweep left no observation")
	}
	return held, stored, covered
}

// TestGitHubReadinessRejectsAnInFlightAnswerAndRepairsIt keeps a read that
// began before delivery from restoring the review, then accepts a new read.
func TestGitHubReadinessRejectsAnInFlightAnswerAndRepairsIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, _, in := newPrimedReadinessIntake(t)
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	started, err := r.windowClock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	e := windowBodyEnvelope(t, "approval", "pr.7.review", "pull_request_review",
		windowReviewBody(7, 701, "bob", "approved", "head-7", "head-7", "2026-09-03T12:03:00Z"))
	if _, err := in.route(ctx, nil, e); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(readinessTestPull("MERGEABLE", "base"))
	if err != nil {
		t.Fatal(err)
	}
	var old windowGitHubPull
	if err := json.Unmarshal(raw, &old); err != nil {
		t.Fatal(err)
	}
	scope := windowReadinessRepo{windowRepo: repo, trunk: "main"}
	uncovered, err := r.storeReadinessSubjects(ctx, scope, []windowReadinessSubject{{pull: old, started: started}}, &windowPassCost{})
	if err != nil || len(uncovered) != 0 {
		t.Fatalf("a durable invalidation did not cover the subject: %v, %v", uncovered, err)
	}
	if got := readGitHubReadinessTest(t, r)["review"]; got != "" {
		t.Fatalf("late read restored the old review: %v", got)
	}
	if _, err := r.refreshGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	if got := readGitHubReadinessTest(t, r)["review"]; got != "APPROVED" {
		t.Fatalf("fresh repair did not restore the review: %v", got)
	}
}

func testReadinessRepairWhileCensusWaits(t *testing.T, r *WindowReconcile, fake *windowTestGitHub,
	in *Intake, event *contracts.Envelope, kind, unread string) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r.WithEventFeed(CaughtUpWindowEventFeed())
	if err := recordWindowGap(ctx, r.pool, "acme/widgets", "test census gap"); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	fake.beforeList = func() {
		close(entered)
		<-release
	}
	fresh := readinessTestPull("MERGEABLE", "base")
	switch kind {
	case "review_change":
		fresh["reviewDecision"] = "CHANGES_REQUESTED"
	case "policy":
		fake.readinessBranchRules = []any{readinessBranchRule("ci-new")}
	case "status":
		fresh["statusCheckRollup"] = map[string]any{
			"commit": map[string]any{"oid": "head-7"},
			"contexts": map[string]any{"totalCount": 1, "pageInfo": map[string]any{"hasNextPage": false},
				"nodes": []any{map[string]any{"__typename": "StatusContext", "id": "status-31",
					"context": "ci-ok", "state": "PENDING", "createdAt": "2026-09-03T12:03:00Z"}}},
		}
	}
	fake.direct[7] = fresh
	idle := make(chan struct{}, 1)
	r.waitingReadiness = func() {
		select {
		case idle <- struct{}{}:
		default:
		}
	}
	hub := &pglisten.Hub{Owner: "readiness-held-census-test", Dial: r.pool.Listener}
	notifications := hub.Wake(MergeWindowRefreshChannel)
	hubDone := make(chan struct{})
	go func() { defer close(hubDone); hub.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "readiness hub shutdown", hubDone)
	})
	testwait.Receive(t, "readiness hub LISTEN", notifications)
	wake := make(chan struct{}, 1)
	run := startWindowRun(t, r, wake)
	testwait.Receive(t, "the held census page", entered)
	testwait.Receive(t, "the fast repair lane idle before the delivery", idle)
	run.clock.Advance(2 * windowWakeGap)
	if _, err := in.route(ctx, nil, event); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the real wake from the committed delivery", notifications)
	if got := readGitHubReadinessTest(t, r)[unread]; got != nil && got != "" {
		t.Fatalf("%s became readable while its wake was held: %v", unread, got)
	}
	wake <- struct{}{}
	testwait.Until(t, "the "+kind+" observation repaired before the census is released", func() (any, bool) {
		value := readGitHubReadinessTest(t, r)[unread]
		switch kind {
		case "review_change":
			return value, value == "CHANGES_REQUESTED"
		case "status":
			checks, _ := value.(map[string]any)
			contexts, _ := checks["contexts"].([]any)
			if len(contexts) != 1 {
				return value, false
			}
			one, _ := contexts[0].(map[string]any)
			return value, one["name"] == "ci-ok" && one["state"] == "PENDING"
		default:
			return value, value != nil
		}
	})
}

func readinessDelivery(t *testing.T, event string, body map[string]any) *contracts.Envelope {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	delivery, ok := contracts.GithubReadinessEnvelope(contracts.GithubEnvelopeInput{Event: event, Delivery: event, Body: body, BodyProjection: string(raw)})
	if !ok {
		t.Fatalf("the configured App did not emit a GitHub %s observation", event)
	}
	return &delivery
}

// TestGitHubReadinessCoverage holds coverage back on a partial rollup, masks a
// moved head, and lets a complete sweep replace facts when no event arrived.
func TestGitHubReadinessCoverage(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"incomplete_page", "stale_head", "lost_event"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			p := readinessTestPull("MERGEABLE", "base")
			fake.pulls = []map[string]any{p}
			primeReadiness(t, r)
			readAt := func() time.Time {
				t.Helper()
				var at time.Time
				if err := r.pool.QueryRow(ctx, `select github_readiness_complete_at from merge_window_repositories
					where repo = 'acme/widgets'`).Scan(&at); err != nil {
					t.Fatal(err)
				}
				return at
			}
			first := readAt()
			switch kind {
			case "stale_head":
				head := PullRequestHead{Repo: "acme/widgets", Number: 7, HeadSHA: "new-head", HeadRef: "branch-7", BaseRef: "main", State: "open"}
				if err := UpsertPullRequestHead(ctx, r.pool, nil, head); err != nil {
					t.Fatal(err)
				}
				if got := windowFactsOf(t, r, 7).Facts; got == nil || got.GitHubReadiness != nil {
					t.Fatalf("the observation of head-7 survived the head move: %+v", got)
				}
				return
			case "incomplete_page":
				p["statusCheckRollup"] = map[string]any{"commit": map[string]any{"oid": "head-7"},
					"contexts": map[string]any{"totalCount": 2, "pageInfo": map[string]any{"hasNextPage": true}, "nodes": []any{}}}
			case "lost_event":
				p["reviewDecision"] = "CHANGES_REQUESTED"
				p["mergeable"] = "UNKNOWN"
			}
			if err := r.sweepGitHubReadiness(ctx); (err != nil) != (kind == "incomplete_page") {
				t.Errorf("%s: unexpected sweep result %v", kind, err)
			}
			now, got := readAt(), readGitHubReadinessTest(t, r)
			if kind == "incomplete_page" && (!now.Equal(first) || got["head_checks"] != nil) {
				t.Fatalf("incomplete check page advanced the completeness clock or kept old checks: %s -> %s, %v", first, now, got)
			}
			if kind == "lost_event" && (!now.After(first) || got["review"] != "CHANGES_REQUESTED" || got["conflict"] != "UNKNOWN") {
				t.Fatalf("complete repair did not replace old facts or cover the explicit unknown: %s -> %s, %v", first, now, got)
			}
		})
	}
}

// TestGitHubReadinessDoesNotReplaceMergeabilityRepair leaves existing
// mergeability debt in place when the targeted reader reports UNKNOWN.
func TestGitHubReadinessDoesNotReplaceMergeabilityRepair(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	primeReadiness(t, r)
	if err := oweWindowRepair(ctx, r.pool, "acme/widgets", 7, windowRepairMergeable); err != nil {
		t.Fatal(err)
	}
	readDebt := func() (string, time.Time, error) {
		var reason string
		var owedAt time.Time
		err := r.pool.QueryRow(ctx, `select reason, owed_at from merge_window_repairs
			where repo = 'acme/widgets' and number = 7`).Scan(&reason, &owedAt)
		return reason, owedAt, err
	}
	reason, owedAt, err := readDebt()
	if err != nil || reason != windowRepairMergeable {
		t.Fatalf("control did not seed a mergeability repair: %q, %v", reason, err)
	}
	requireSameDebt := func(phase string) {
		t.Helper()
		got, at, err := readDebt()
		if err != nil || got != reason || !at.Equal(owedAt) {
			t.Errorf("%s: repair = (%q, %v, %v), want the original (%q, %v)", phase, got, at, err, reason, owedAt)
		}
	}

	fresh := readinessTestPull("UNKNOWN", "base")
	fresh["reviewDecision"] = "CHANGES_REQUESTED"
	fake.direct[7] = fresh
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(),
		windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	event := windowBodyEnvelope(t, "review", "pr.7.review", "pull_request_review",
		windowReviewBody(7, 701, "bob", "changes_requested", "head-7", "head-7", "2026-09-03T12:03:00Z"))
	if _, err := in.route(ctx, nil, event); err != nil {
		t.Fatal(err)
	}
	requireSameDebt("after readiness invalidation")
	if _, err := r.refreshGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	got := readGitHubReadinessTest(t, r)
	if got["review"] != "CHANGES_REQUESTED" || got["conflict"] != "UNKNOWN" {
		t.Fatalf("the readiness refresh did not record the new review and the unknown conflict: %v", got)
	}
	requireSameDebt("after readiness refresh answered UNKNOWN")
}

// TestGitHubReadinessRecoversAfterApproval records a new approval at the same head.
func TestGitHubReadinessRecoversAfterApproval(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	p := readinessTestPull("MERGEABLE", "base")
	p["reviewDecision"] = "REVIEW_REQUIRED"
	fake.pulls = []map[string]any{p}
	primeReadiness(t, r)
	if got := readGitHubReadinessTest(t, r)["review"]; got != "REVIEW_REQUIRED" {
		t.Fatalf("test must start at REVIEW_REQUIRED; got %v", got)
	}
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(),
		windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	e := windowBodyEnvelope(t, "approved", "pr.7.review", "pull_request_review",
		windowReviewBody(7, 701, "bob", "approved", "head-7", "head-7", "2026-09-03T12:03:00Z"))
	if _, err := in.route(ctx, nil, e); err != nil {
		t.Fatal(err)
	}
	fake.direct[7] = readinessTestPull("MERGEABLE", "base")
	if _, err := r.refreshGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	if got := readGitHubReadinessTest(t, r)["review"]; got != "APPROVED" {
		t.Fatalf("a new approval at the same head did not become readable: %v", got)
	}
}

// TestGitHubReadinessBasePushPreservesHeadEvidence masks the test merge on a base
// push without masking the head rollup, rules or review.
func TestGitHubReadinessBasePushPreservesHeadEvidence(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	primeReadiness(t, r)
	in := &Intake{pool: r.pool, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"},
		heldDurable: heldDurable{tuning: tuningFor(t)}}
	push := windowBodyEnvelope(t, "base-push", "push.branch.main", "push", windowPushBody("base", "base-2", "unrelated.txt"))
	if _, err := in.route(ctx, nil, push); err != nil {
		t.Fatal(err)
	}
	if got := readGitHubReadinessTest(t, r); got["conflict"] != "MERGEABLE" || got["merge_checks"] == nil {
		t.Fatalf("a default-base push rewrote the whole observation instead of masking it on read: %v", got)
	}
	observation := windowFactsOf(t, r, 7).Facts.GitHubReadiness
	if observation == nil || observation.Review != "APPROVED" || observation.HeadChecks == nil ||
		observation.Rules == nil || observation.Conflict != "UNKNOWN" || observation.MergeChecks != nil {
		t.Fatalf("base push hid unchanged head evidence or kept the old merge: %+v", observation)
	}
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	due, more, err := r.windowRepairsDue(ctx, repo, false)
	if err != nil || more || len(due) != 0 {
		t.Fatalf("one push to main created per-head repairs: %v, %v, %v", due, more, err)
	}
}

func TestGitHubReadinessTargetPushClearsPendingMerge(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	pull := readinessTestPull("UNKNOWN", "base")
	pull["baseRefName"] = "release"
	pull["potentialMergeCommit"] = nil
	fake.pulls = []map[string]any{pull}
	primeReadiness(t, r)
	if got := readGitHubReadinessTest(t, r); got["mergeability_pending"] != true || got["base_ref"] != "release" {
		t.Fatalf("expected a pending observation targeting release before the push: %v", got)
	}

	in := &Intake{pool: r.pool, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"},
		heldDurable: heldDurable{tuning: tuningFor(t)}}
	body := windowPushBody("base", "base-2", "unrelated.txt")
	body["ref"] = "refs/heads/release"
	if _, err := in.route(ctx, nil, windowBodyEnvelope(t, "release-push", "push.branch.release", "push", body)); err != nil {
		t.Fatal(err)
	}
	if got := readGitHubReadinessTest(t, r); got["mergeability_pending"] == true || got["conflict"] != "UNKNOWN" || got["head"] != "head-7" {
		t.Fatalf("target push did not clear the pending merge while preserving the observed head: %v", got)
	}
}

// TestGitHubReadinessApprovalDoesNotEraseAnEarlierDenial keeps a review fence
// until the observation accounts for the earlier change request.
func TestGitHubReadinessApprovalDoesNotEraseAnEarlierDenial(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	primeReadiness(t, r)
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(),
		windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	request := windowBodyEnvelope(t, "request", "pr.7.review", "pull_request_review",
		windowReviewBody(7, 701, "bob", "changes_requested", "head-7", "head-7", "2026-09-03T12:03:00Z"))
	approval := windowBodyEnvelope(t, "approval", "pr.7.review", "pull_request_review",
		windowReviewBody(7, 702, "alice", "approved", "head-7", "head-7", "2026-09-03T12:03:01Z"))
	for _, e := range []*contracts.Envelope{request, approval} {
		if _, err := in.route(ctx, nil, e); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.sweepGitHubReadiness(ctx); err == nil {
		t.Error("the sweep accepted a stale approval after the changes request")
	}
	if got := readGitHubReadinessTest(t, r)["review"]; got != "" {
		t.Fatalf("a different reviewer's approval cleared the denial fence: %v", got)
	}
}

// TestGitHubReadinessFencedSubjectDoesNotExpireRepository keeps sweep coverage
// when a concurrent event invalidates one subject and leaves it for targeted repair.
func TestGitHubReadinessFencedSubjectDoesNotExpireRepository(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	primeReadiness(t, r)
	readCoverage := func() time.Time {
		t.Helper()
		var at time.Time
		if err := r.pool.QueryRow(ctx, `select github_readiness_complete_at from merge_window_repositories
			where repo='acme/widgets'`).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	first := readCoverage()
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(),
		windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	event := windowBodyEnvelope(t, "ahead-of-sweep", "pr.7.review", "pull_request_review",
		windowReviewBody(7, 701, "bob", "changes_requested", "head-7", "head-7", "2026-09-03T12:03:00Z"))
	applied := make(chan error, 1)
	fake.readinessQueryTime = func(_, query string) {
		if strings.Contains(query, "p0:pullRequest") && strings.Contains(query, "statusCheckRollup") {
			_, failures := in.route(ctx, nil, event)
			applied <- joined(failures)
		}
	}
	sweepErr := r.sweepGitHubReadiness(ctx)
	select {
	case err := <-applied:
		if err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal("the control did not deliver its event during a sweep")
	}
	if sweepErr != nil || !readCoverage().After(first) {
		t.Fatalf("the event-fenced subject blocked complete repository coverage: %v", sweepErr)
	}
	if got := readGitHubReadinessTest(t, r)["review"]; got != "" {
		t.Fatalf("the in-flight read restored a review after the event: %v", got)
	}
}

// TestGitHubReadinessContinuesAfterAnIncompleteRollup still visits later subjects
// but leaves the coverage clock at the last complete sweep.
func TestGitHubReadinessContinuesAfterAnIncompleteRollup(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	firstPull := readinessTestPull("MERGEABLE", "base")
	fake.pulls = []map[string]any{firstPull}
	primeReadiness(t, r)
	var first time.Time
	const coverage = `select github_readiness_complete_at from merge_window_repositories where repo='acme/widgets'`
	if err := r.pool.QueryRow(ctx, coverage).Scan(&first); err != nil {
		t.Fatal(err)
	}
	firstPull["statusCheckRollup"] = map[string]any{"commit": map[string]any{"oid": "head-7"},
		"contexts": map[string]any{"totalCount": 2, "pageInfo": map[string]any{"hasNextPage": true}, "nodes": []any{}}}
	for n := 8; n <= 107; n++ {
		p := readinessTestPull("UNKNOWN", "base")
		p["number"], p["headRefOid"], p["reviewDecision"] = n, fmt.Sprintf("head-%d", n), "REVIEW_REQUIRED"
		if n <= 26 {
			p["reviewDecision"] = "APPROVED"
		}
		fake.pulls = append(fake.pulls, p)
	}
	if err := r.sweepGitHubReadiness(ctx); err == nil {
		t.Error("truncated check results advanced the completeness clock")
	}
	var after time.Time
	if err := r.pool.QueryRow(ctx, coverage).Scan(&after); err != nil || !after.Equal(first) {
		t.Fatalf("incomplete sweep kept clock %v, want %v: %v", after, first, err)
	}
	var head string
	if err := r.pool.QueryRow(ctx, `select github_readiness->>'head' from pull_request_window_facts
		where repo='acme/widgets' and number=107`).Scan(&head); err != nil || head != "head-107" {
		t.Fatalf("the incomplete first rollup prevented the later page from being written: %q, %v", head, err)
	}
}

// TestGitHubReadinessRepairsAStagingMemberBeforeOlderDebt reads a tested member
// first after the target base moves.
func TestGitHubReadinessRepairsAStagingMemberBeforeOlderDebt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const repo = "acme/widgets"
	const member = 900
	r, fake := newReadinessTestReconcile(t)
	pull := func(n int, base string) map[string]any {
		p := readinessTestPull("UNKNOWN", base)
		p["number"], p["headRefName"], p["headRefOid"] = n, fmt.Sprintf("branch-%d", n), fmt.Sprintf("head-%d", n)
		p["baseRef"] = map[string]any{"target": map[string]any{"oid": base}}
		return p
	}
	seedWindowHead(t, ctx, r.pool, repo, member, "main")
	fake.pulls = []map[string]any{pull(member, "base")}
	primeReadiness(t, r)
	if _, err := r.pool.Exec(ctx, `insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, verdict)
		values ($1, gen_random_uuid(), gen_random_uuid(), 'base', $2::jsonb, '[]', 'passed')`,
		repo, `[{"number":900,"head":"head-900"}]`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state)
		select $1, n, 'head-' || n, 'branch-' || n, 'main', 'open' from generate_series(1,$2::integer) n on conflict do nothing`,
		repo, windowRepairReads+1); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha, github_readiness, github_readiness_invalidated_at)
		select $1, n, 'head-' || n, jsonb_build_object('head','head-' || n,'read_at',now() - interval '1 minute'), now()
		from generate_series(1,$2::integer) n on conflict (repo, number) do update
		set github_readiness=excluded.github_readiness, github_readiness_invalidated_at=excluded.github_readiness_invalidated_at`,
		repo, windowRepairReads+1); err != nil {
		t.Fatal(err)
	}
	for n := 1; n <= windowRepairReads+1; n++ {
		fake.direct[n] = pull(n, "base-2")
	}
	fake.direct[member] = pull(member, "base-2")
	in := &Intake{pool: r.pool, attributor: NewAttributor(), windowRepos: []string{repo},
		heldDurable: heldDurable{tuning: tuningFor(t)}}
	push := windowBodyEnvelope(t, "staging-base", "push.branch.main", "push", windowPushBody("base", "base-2", "unrelated.txt"))
	if _, err := in.route(ctx, nil, push); err != nil {
		t.Fatal(err)
	}
	if _, err := r.refreshGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	var base string
	if err := r.pool.QueryRow(ctx, `select github_readiness->>'base' from pull_request_window_facts
		where repo=$1 and number=$2`, repo, member).Scan(&base); err != nil || base != "base-2" {
		t.Fatalf("the staging member waited behind older repairs: base %q, %v", base, err)
	}
}

// TestGitHubReadinessDoesNotWriteAcrossASettlementChange keeps the earlier
// observation when a check settlement changes before the write.
func TestGitHubReadinessDoesNotWriteAcrossASettlementChange(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const repoName = "acme/widgets"
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	primeReadiness(t, r)
	if _, err := r.pool.Exec(ctx, `insert into pull_request_event_window_checks (repo, number, head_sha, settlement, failed_checks)
		select $1, 7, 'head-7', jsonb_build_object('check_runs_by_app', '[]'::jsonb, 'evidence', to_jsonb(e)), '{}'
		from ci_window_evidence_stamp($1, 'head-7') e`, repoName); err != nil {
		t.Fatal(err)
	}
	observation := windowFactsOf(t, r, 7).Facts.GitHubReadiness
	if observation == nil || observation.HeadChecks == nil {
		t.Fatalf("test requires a readable head rollup: %+v", observation)
	}
	first := observation.ReadAt
	started, err := r.windowClock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	observation.ReadAt = started

	gate := storetest.NewStatementGate()
	changed := make(chan error, 1)
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "with checks as materialized")
	}, func(ctx context.Context, _ *pgx.Conn) {
		tag, err := r.pool.Exec(ctx, `update pull_request_event_window_checks set unread=true
			where repo=$1 and number=7 and head_sha='head-7'`, repoName)
		if err == nil && tag.RowsAffected() != 1 {
			err = fmt.Errorf("the control changed %d settlement rows", tag.RowsAffected())
		}
		changed <- err
	})
	pool, _ := windowChecksConnection(t, r.pool, gate)
	writer := WindowReconcile{pool: pool}
	repo, err := settingRepo(repoName)
	if err != nil {
		t.Fatal(err)
	}
	scope := windowReadinessRepo{windowRepo: repo, trunk: "main"}
	covered, err := writer.storeReadinessSubject(ctx, scope, windowGitHubPull{Number: 7, State: "OPEN", Head: "head-7", BaseRef: "main", Mergeable: "MERGEABLE"}, started, observation, nil)
	select {
	case controlErr := <-changed:
		if controlErr != nil {
			t.Fatal(controlErr)
		}
	default:
		t.Fatal("the control did not change the checks row between the read and write")
	}
	if err != nil || covered {
		t.Fatalf("a changed settlement allowed the older observation to count as coverage: %t, %v", covered, err)
	}
	if got := windowFactsOf(t, r, 7).Facts.GitHubReadiness; got == nil || !got.ReadAt.Equal(first) {
		t.Fatalf("the stale read replaced the previous observation: %+v", got)
	}
}

// TestAWindowViewAheadOfTheReadinessReadDropsItsHeadChecks drops the head checks of GitHub's
// readiness read once the window records a view of the head that holds a required check's run the
// read did not see, and keeps them for a view of no required check.
func TestAWindowViewAheadOfTheReadinessReadDropsItsHeadChecks(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	primeReadiness(t, r)
	if got := readGitHubReadinessTest(t, r); got["head_checks"] == nil {
		t.Fatalf("test requires a readable head rollup: %v", got)
	}
	recordWindowView(t, ctx, r.pool, 7, "head-7", windowRecord(1, windowRecordRun{"lint", 5, "success"}))
	if got := readGitHubReadinessTest(t, r); got["head_checks"] == nil {
		t.Fatalf("a view of no required check dropped the head checks: %v", got)
	}
	recordWindowView(t, ctx, r.pool, 7, "head-7", windowGreenRecord)
	if got := readGitHubReadinessTest(t, r); got["head_checks"] != nil {
		t.Fatalf("a view of required runs the readiness read did not see kept its head checks: %v", got)
	}
}

// TestAListenerChecksSettlementLeavesGitHubReadiness keeps GitHub's readiness of a head, its
// invalidation time and the readiness repair it owes when the release before's listener settles
// the head's checks while the window's own view of the head, read or unread, holds required runs
// the readiness read did not see. The settlement writes only the release before's table; the
// window's own view, written again, still drops the head checks and owes the repair.
func TestAListenerChecksSettlementLeavesGitHubReadiness(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		unread bool
	}{{"a read view", false}, {"an unread view", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
			primeReadiness(t, r)
			seedReadinessWindowView(t, r, tc.unread)
			before := readinessColumns(t, r)
			in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
			settlement := &contracts.Envelope{EventID: "settlement-7", Source: "github", SourceEventID: "settlement-7",
				Topic: contracts.GithubTopicPrefix + "acme.widgets.pr.7.checks",
				Payload: `{"kind":"checks","repo":"acme/widgets","number":"7","sha":"head-7",` +
					`"check_runs":[{"name":"ci-ok","id":1,"conclusion":"success"}],"generation":1,` +
					`"failed":{"count":0,"checks":[]},"passed":{"count":1,"checks":["ci-ok"]},"cancelled":{"count":0,"checks":[]}}`}
			if _, err := in.route(ctx, nil, settlement); err != nil {
				t.Fatalf("route the settlement: %v", err)
			}
			var legacy int
			if err := r.pool.QueryRow(ctx, `select count(*) from pull_request_window_checks
				where repo = 'acme/widgets' and number = 7 and head_sha = 'head-7'`).Scan(&legacy); err != nil || legacy != 1 {
				t.Fatalf("control: the settlement wrote %d rows of the release before's table, %v; want 1", legacy, err)
			}
			if got := readinessColumns(t, r); got != before {
				t.Fatalf("the listener's settlement changed GitHub readiness from %s to %s", before, got)
			}
			if reads := readinessRepairReads(t, r, fake); reads != 0 {
				t.Fatalf("the listener's settlement owed %d readiness repair reads, want none", reads)
			}
			recordWindowView(t, ctx, r.pool, 7, "head-7", windowRecord(1, windowRecordRun{"ci-ok", 3, "success"}, windowRecordRun{"CodeQL", 4, "success"}))
			if got := readGitHubReadinessTest(t, r); got["head_checks"] != nil {
				t.Fatalf("control: the window's own view of required runs the read did not see kept its head checks: %v", got)
			}
			if reads := readinessRepairReads(t, r, fake); reads == 0 {
				t.Fatal("control: the window's own view owed no readiness repair read, want one")
			}
		})
	}
}

// TestAnUnreadWindowViewLeavesGitHubReadiness keeps GitHub's readiness of a head, its invalidation
// time and the readiness repair it owes when a checks write's invalidation meets the head's window
// view marked unread, which the readiness sweep does not read either, and drops the head checks
// once the same view is read.
func TestAnUnreadWindowViewLeavesGitHubReadiness(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	primeReadiness(t, r)
	seedReadinessWindowView(t, r, true)
	before := readinessColumns(t, r)
	invalidate := func() {
		t.Helper()
		tx, err := r.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer rollbackOnItsOwnContext(ctx, tx)
		written := windowSource{repo: "acme/widgets", p: map[string]string{"kind": "checks", "number": "7", "sha": "head-7"}}
		if err := commitWindowObservation(ctx, tx, nil, &written); err != nil {
			t.Fatal(err)
		}
	}
	invalidate()
	if got := readinessColumns(t, r); got != before {
		t.Fatalf("an unread view changed GitHub readiness from %s to %s", before, got)
	}
	if reads := readinessRepairReads(t, r, fake); reads != 0 {
		t.Fatalf("an unread view owed %d readiness repair reads, want none", reads)
	}
	if _, err := r.pool.Exec(ctx, `update pull_request_event_window_checks set unread = false
		where repo = 'acme/widgets' and number = 7 and head_sha = 'head-7'`); err != nil {
		t.Fatal(err)
	}
	invalidate()
	if got := readGitHubReadinessTest(t, r); got["head_checks"] != nil {
		t.Fatalf("control: the same view, read, kept the head checks: %v", got)
	}
	if reads := readinessRepairReads(t, r, fake); reads == 0 {
		t.Fatal("control: the same view, read, owed no readiness repair read, want one")
	}
}

// TestReadinessIsHeldToTheRunsOfTheView holds one green run of ci-ok, 200, to the CI lane's view.
func TestReadinessIsHeldToTheRunsOfTheView(t *testing.T) {
	t.Parallel()
	rules := &mergewindow.GitHubReadinessRules{Ref: "main", Required: []string{"ci-ok"},
		Checks: mergewindow.BranchRules{CheckApps: map[string][]int64{"ci-ok": {15368}}}}
	checks := &mergewindow.GitHubReadinessChecks{Commit: "h2", Contexts: []mergewindow.GitHubCheckEvidence{
		{Name: "ci-ok", App: 15368, Run: 200, State: "COMPLETED", Conclusion: "SUCCESS"}}}
	const viewed = `{"passed":{},"failed":{},"running":{},"not_passed":{},"check_runs":[],`
	for _, tc := range []struct {
		name, row string
		notBehind bool
	}{
		{"a view of another check", viewed + `"check_runs_by_app":[{"name":"lint","id":300,"app_id":15368,"status":"completed","conclusion":"failure"}]}`, true},
		{"a view of the same green run", viewed + `"check_runs_by_app":[{"name":"ci-ok","id":200,"app_id":15368,"status":"completed","conclusion":"success"}]}`, true},
		{"a view of the same run, not concluded", viewed + `"check_runs_by_app":[{"name":"ci-ok","id":200,"app_id":15368,"status":"in_progress","conclusion":"failure"}]}`, true},
		{"a view of the same run, failed", viewed + `"check_runs_by_app":[{"name":"ci-ok","id":200,"app_id":15368,"status":"completed","conclusion":"failure"}]}`, false},
		{"a view whose list for each App holds the failed run", `{"passed":{},"failed":{},"running":{},"not_passed":{},"check_runs":[{"name":"ci-ok","id":100,"conclusion":"success"}],"check_runs_by_app":[{"name":"ci-ok","id":200,"app_id":15368,"status":"completed","conclusion":"failure"}]}`, false},
		{"a view of a newer run", viewed + `"check_runs_by_app":[{"name":"ci-ok","id":300,"app_id":15368,"status":"in_progress","conclusion":""}]}`, false},
	} {
		if got := readinessChecksNotBehind(checks, rules, []byte(tc.row)); got != tc.notBehind {
			t.Errorf("%s: run 200 not behind = %t, want %t", tc.name, got, tc.notBehind)
		}
	}
}

func seedReadinessWindowView(t *testing.T, r *WindowReconcile, unread bool) {
	t.Helper()
	ctx := t.Context()
	cieventstest.ActivateLongAgo(t, r.pool)
	view := windowViewOf(windowGreenRecord)
	view.Evidence = mustWindowEvidence(t, ctx, r.pool, "head-7")
	settlement, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	failed, _, _, _ := windowCheckLists(view)
	if _, err := r.pool.Exec(ctx, `insert into pull_request_event_window_checks (repo, number, head_sha, settlement, failed_checks, unread)
		values ('acme/widgets', 7, 'head-7', $1, $2, $3)`, settlement, failed, unread); err != nil {
		t.Fatal(err)
	}
	var current bool
	if err := r.pool.QueryRow(ctx, `select ci_window_evidence_current(repo, head_sha, settlement) from pull_request_event_window_checks
		where repo = 'acme/widgets' and number = 7 and head_sha = 'head-7'`).Scan(&current); err != nil || !current {
		t.Fatalf("control: the seeded view of head-7 is current=%t, %v; want current", current, err)
	}
	var held *mergewindow.GitHubReadiness
	if err := r.pool.QueryRow(ctx, `select github_readiness from pull_request_window_facts
		where repo = 'acme/widgets' and number = 7`).Scan(&held); err != nil || held == nil {
		t.Fatalf("control: no GitHub readiness of #7 is stored: %v", err)
	}
	if readinessChecksNotBehind(held.HeadChecks, held.Rules, settlement) {
		t.Fatalf("control: the seeded view holds no required run the readiness read did not see: %+v", held)
	}
}

func readinessColumns(t *testing.T, r *WindowReconcile) string {
	t.Helper()
	var held string
	if err := r.pool.QueryRow(t.Context(), `select format('readiness=%s fence=%s invalidated_at=%s',
		github_readiness, github_readiness_fence, github_readiness_invalidated_at)
		from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	return held
}

func readinessRepairReads(t *testing.T, r *WindowReconcile, fake *windowTestGitHub) int64 {
	t.Helper()
	var reads atomic.Int64
	fake.mu.Lock()
	fake.direct[7] = readinessTestPull("MERGEABLE", "base")
	fake.readinessQueryTime = func(_, query string) {
		if strings.Contains(query, "p0:pullRequest") {
			reads.Add(1)
		}
	}
	fake.mu.Unlock()
	defer func() {
		fake.mu.Lock()
		fake.readinessQueryTime = nil
		fake.mu.Unlock()
	}()
	if _, err := r.refreshGitHubReadiness(t.Context()); err != nil && !errors.Is(err, errReadinessIncomplete) {
		t.Fatalf("refresh GitHub readiness: %v", err)
	}
	return reads.Load()
}
