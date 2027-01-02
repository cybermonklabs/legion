package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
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
			seeded := seedReadinessCoverage(t, r)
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
			if !readinessCoverageRenewed(t, r, seeded) {
				t.Errorf("the read left the completion clock at %v; want each read that ends its full read to renew it", readinessCoverage(t, r))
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
			seeded := seedReadinessCoverage(t, r)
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
			if _, err := r.pool.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state)
				select $1, n, 'head-' || n, 'branch-' || n, 'main', 'open' from generate_series(8, 108) n`, repo); err != nil {
				t.Fatal(err)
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
			if !readinessCoverageRenewed(t, r, seeded) {
				t.Errorf("the read left the completion clock at %v; want each read that ends its full read to renew it", readinessCoverage(t, r))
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

func TestReadinessUnreadLogsNoCredential(t *testing.T) {
	t.Parallel()
	const canary = "readiness-credential-canary"
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	upstream := fmt.Errorf("readiness request %s: %w", canary, &githubapp.StatusError{
		Status: http.StatusForbidden, Body: `{"message":"` + canary + `"}`,
	})
	for _, fact := range []string{"github_readiness_rules", "github_readiness_review"} {
		t.Run(fact, func(t *testing.T) {
			raw, err := json.Marshal(readinessTestPull("MERGEABLE", "base"))
			if err != nil {
				t.Fatal(err)
			}
			var pull windowGitHubPull
			if err := json.Unmarshal(raw, &pull); err != nil {
				t.Fatal(err)
			}
			cost := &windowPassCost{}
			var ruleErr error
			if fact == "github_readiness_rules" {
				ruleErr = upstream
			}
			cost.rememberReadinessRules(repo, "main", mergewindow.GitHubReadinessRules{Ref: "main", Checks: mergewindow.BranchRules{Read: true}}, ruleErr, windowTestStart)
			var logs logtest.Buffer
			r := &WindowReconcile{logger: slog.New(slog.NewJSONHandler(&logs, nil))}
			if fact == "github_readiness_review" {
				r.github, err = githubapp.NewRepositoryReader("", func(context.Context, string, string) (string, int64, time.Time, error) {
					return "", 0, time.Time{}, upstream
				})
				if err != nil {
					t.Fatal(err)
				}
				proofs := []windowReadinessReviewProof{{windowReadinessReviewRef: windowReadinessReviewRef{Node: "review-701", Commit: pull.Head}, state: "DISMISSED"}}
				if verified := r.readVerifiedReadinessReviews(t.Context(), repo, pull, "APPROVED", proofs, cost); len(verified) != 0 {
					t.Fatalf("a failed review read verified %v", verified)
				}
			} else {
				got := r.githubReadiness(t.Context(), windowReadinessRepo{windowRepo: repo, trunk: "main"}, pull, windowTestStart, cost)
				if got == nil || got.Head != "head-7" || got.Review != "APPROVED" || got.Conflict != "MERGEABLE" || got.NonCandidate {
					t.Fatalf("a failed readiness read changed the independent evidence: %+v", got)
				}
				if got.Rules != nil {
					t.Fatalf("a failed read of the rules left rules: %+v", got)
				}
			}
			r.logUnread(cost)
			if strings.Contains(logs.String(), canary) {
				t.Fatal("the unread diagnostic exposed the upstream credential canary")
			}
			var line struct {
				Repo   string `json:"repo"`
				Number int    `json:"number"`
				Unread map[string]struct {
					Cause          string   `json:"cause"`
					ErrorTypes     []string `json:"error_types"`
					UpstreamStatus int      `json:"upstream_status"`
					Site           string   `json:"site"`
				} `json:"unread"`
			}
			if err := json.Unmarshal([]byte(logs.String()), &line); err != nil {
				t.Fatalf("decode the unread diagnostic: %v", err)
			}
			diagnostic, ok := line.Unread[fact]
			if line.Repo != "acme/widgets" || line.Number != 7 || len(line.Unread) != 1 || !ok ||
				diagnostic.Cause == "" || len(diagnostic.ErrorTypes) == 0 || diagnostic.Site == "" {
				t.Fatalf("the unread diagnostic lost its safe cause: %s", logs.String())
			}
			if (fact == "github_readiness_rules" || fact == "github_readiness_review") &&
				(diagnostic.UpstreamStatus != http.StatusForbidden || !strings.Contains(strings.Join(diagnostic.ErrorTypes, ","), "*githubapp.StatusError")) {
				t.Fatalf("the unread diagnostic lost the upstream status or error type: %s", logs.String())
			}
		})
	}
}

// A pull request's facts keep only rules read before GitHub answered them: rules read after them
// may be newer than the rules the facts answer, and would let them pass as current. Such facts keep
// no rules, and say why.
//
// Fails where a read keeps rules whose read started after the query of the facts.
func TestReadinessKeepsNoRulesReadAfterThePullRequestFacts(t *testing.T) {
	t.Parallel()
	const name = "acme/widgets"
	repo, err := settingRepo(name)
	if err != nil {
		t.Fatal(err)
	}
	pull := readinessTestSubject(t, readinessTestPull("MERGEABLE", "base"))
	for _, row := range []struct {
		name  string
		read  time.Time
		rules bool
	}{
		{"rules read after the facts", windowTestStart.Add(time.Millisecond), false},
		{"control: rules read before the facts", windowTestStart.Add(-time.Millisecond), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			cost := &windowPassCost{}
			cost.rememberReadinessRules(repo, "main", mergewindow.GitHubReadinessRules{Ref: "main", Checks: mergewindow.BranchRules{Read: true}}, nil, row.read)
			r := &WindowReconcile{}
			got := r.githubReadiness(t.Context(), windowReadinessRepo{windowRepo: repo, trunk: "main"}, pull, windowTestStart, cost)
			cause := cost.unread[PullRequestKey{Repo: name, Number: 7}]["github_readiness_rules"]
			if got == nil || (got.Rules != nil) != row.rules || row.rules == strings.Contains(cause.message, "read after the pull request's facts") {
				t.Fatalf("facts %+v, unread cause %q; want rules kept %t", got, cause.message, row.rules)
			}
		})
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
	p["reviewDecision"] = "REVIEW_REQUIRED"
	r.WithEveryPullRequest([]string{repo})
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
		e.PassUnder(ctx, r.pool, 2*time.Second)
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
	p["potentialMergeCommit"] = map[string]any{
		"oid": "test-merge", "parents": map[string]any{"nodes": []any{map[string]any{"oid": parent}, map[string]any{"oid": "head-7"}}},
	}
	return p
}

func readinessRun(sha, name string, id int64, conclusion string) cieventstest.Run {
	run := cieventstest.Run{Repo: "acme/widgets", SHA: sha, Name: name, ID: id, SuiteID: 10 * id, Conclusion: conclusion}
	if conclusion == "" {
		run.Status = "in_progress"
	}
	return run
}

func recordReadinessChecks(t *testing.T, pool *store.Pool, runs ...cieventstest.Run) {
	t.Helper()
	cieventstest.New(t, pool).Head(runs...)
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
// target base and does not accept a test merge built on a base outside the default
// branch's history (a test merge on an older commit in it counts: see
// TestAReadThatGetsATestMergeOfAnOlderBaseKeepsGitHubsConflictResultThere). A committed
// delivery wakes the repair of the fact it changed while the census is blocked.
// A label-only delivery is journaled and keeps GitHub's review decision. A read
// that began before a delivery, or a sweep that reads the old decision after it,
// does not restore the review. A moved head reuses no observation, and a complete sweep
// replaces facts when no event arrived.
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
			fake.comparisonOf = map[string]string{"base...previous-base": "diverged"}
			recordReadinessChecks(t, r.pool, readinessRun("head-7", "ci-ok", 11, "success"))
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
				t.Fatalf("a stale test merge supplied evidence, or the record's checks of the head were lost: %v", got)
			}
		})
	}
	t.Run("review_change", testRepairOfAReviewWhileCensusWaits)
	t.Run("label_only", testLabelOnlyDeliveryKeepsTheObservation)
	t.Run("post_event_old_positive", testStalePositiveAfterDeliveryStaysUnread)
	t.Run("delayed_old_answer", testInFlightAnswerIsRejectedAndRepaired)
	for _, kind := range []string{"stale_head", "lost_event"} {
		t.Run(kind, func(t *testing.T) { testReadinessCoverageCase(t, kind) })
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

func testRepairOfAReviewWhileCensusWaits(t *testing.T) {
	r, fake, in := newPrimedReadinessIntake(t)
	testReadinessRepairWhileCensusWaits(t, r, fake, in, windowBodyEnvelope(t, "review", "pr.7.review", "pull_request_review",
		windowReviewBody(7, 701, "bob", "changes_requested", "head-7", "head-7", "2026-09-03T12:03:00Z")))
}

func testLabelOnlyDeliveryKeepsTheObservation(t *testing.T) {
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

func testStalePositiveAfterDeliveryStaysUnread(t *testing.T) {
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
	if due, more, err := r.windowRepairsDue(ctx, parsed); err != nil || more || len(due) != 0 {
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

func testInFlightAnswerIsRejectedAndRepaired(t *testing.T) {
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
	in *Intake, event *contracts.Envelope) {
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
	fresh["reviewDecision"] = "CHANGES_REQUESTED"
	fake.direct[7] = fresh
	idle := make(chan struct{}, 1)
	setWaitingReadiness(t, r, func() {
		select {
		case idle <- struct{}{}:
		default:
		}
	})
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
	if got := readGitHubReadinessTest(t, r)["review"]; got != nil && got != "" {
		t.Fatalf("the review became readable while its wake was held: %v", got)
	}
	wake <- struct{}{}
	testwait.Until(t, "the changed review repaired before the census is released", func() (any, bool) {
		value := readGitHubReadinessTest(t, r)["review"]
		return value, value == "CHANGES_REQUESTED"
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

func testReadinessCoverageCase(t *testing.T, kind string) {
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
		s, err := NewAttributor().LoadEveryWindowSnapshot(ctx, r.pool, head.Repo, r.clock.Now())
		if err != nil {
			t.Fatal(err)
		}
		if len(s.PullRequests) != 1 || s.PullRequests[0].Head != head.HeadSHA ||
			s.PullRequests[0].GitHubReadiness != nil {
			t.Fatalf("snapshot did not read the new head without reusing head-7's observation: %+v", s.PullRequests)
		}
		return
	case "lost_event":
		p["reviewDecision"] = "CHANGES_REQUESTED"
		p["mergeable"] = "UNKNOWN"
	}
	if err := r.sweepGitHubReadiness(ctx); err != nil {
		t.Errorf("%s: unexpected sweep result %v", kind, err)
	}
	now, got := readAt(), readGitHubReadinessTest(t, r)
	if kind == "lost_event" && (!now.After(first) || got["review"] != "CHANGES_REQUESTED" || got["conflict"] != "UNKNOWN") {
		t.Fatalf("complete repair did not replace old facts or cover the explicit unknown: %s -> %s, %v", first, now, got)
	}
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

func TestNativeReviewCheckPolicySurvivesMissingApprovalAndMerge(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	seedWindowRepository(t, ctx, r.pool)
	const repositoryID, pullID = 101, 701
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	scope := windowReadinessRepo{windowRepo: repo, trunk: "main", taskSubjects: map[int]windowReadinessTaskSubject{
		7: {head: "head-7", base: "main", repositoryID: repositoryID, pullID: pullID},
	}}
	p := readinessTestPull("UNKNOWN", "base")
	p["reviewDecision"], p["fullDatabaseId"] = "REVIEW_REQUIRED", pullID
	p["repository"] = map[string]any{"fullDatabaseId": repositoryID}
	fake.direct[7] = p
	read := func() {
		t.Helper()
		uncovered, err := r.readReadinessBatch(ctx, scope, []int{7}, nil, &windowPassCost{})
		if err != nil || len(uncovered) != 0 {
			t.Fatalf("read the native pull's checks: uncovered %v, error %v", uncovered, err)
		}
	}
	requirePolicy := func() {
		t.Helper()
		var got *mergewindow.GitHubReadiness
		err := r.pool.QueryRow(ctx, `select github_readiness from pull_request_window_facts
			where repo = $1 and number = 7`, repo.full).Scan(&got)
		if err != nil || got == nil || got.Rules == nil || !got.Rules.Checks.Read ||
			got.RepositoryID != repositoryID || got.PullID != pullID || !got.NonCandidate {
			t.Fatalf("the native pull's check policy was not retained: %+v, %v", got, err)
		}
	}
	read()
	requirePolicy()
	p["state"] = "MERGED"
	read()
	requirePolicy()
}

// TestGitHubReadinessBasePushPreservesHeadEvidence keeps the whole observation on a base push, and
// says that it was read before the push.
func TestGitHubReadinessBasePushPreservesHeadEvidence(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	recordReadinessChecks(t, r.pool, readinessRun("head-7", "ci-ok", 11, "success"))
	primeReadiness(t, r)
	in := &Intake{pool: r.pool, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"},
		heldDurable: heldDurable{tuning: tuningFor(t)}}
	push := windowBodyEnvelope(t, "base-push", "push.branch.main", "push", windowPushBody("base", "base-2", "unrelated.txt"))
	if _, err := in.route(ctx, nil, push); err != nil {
		t.Fatal(err)
	}
	if got := readGitHubReadinessTest(t, r); got["conflict"] != "MERGEABLE" || got["merge_checks"] == nil {
		t.Fatalf("a default-base push rewrote the observation: %v", got)
	}
	facts := windowFactsOf(t, r, 7).Facts
	observation := facts.GitHubReadiness
	if observation == nil || observation.Review != "APPROVED" || observation.HeadChecks == nil ||
		observation.Rules == nil || observation.Conflict != "MERGEABLE" || observation.MergeChecks == nil ||
		observation.Base != "base" || !facts.ReadinessBeforePush {
		t.Fatalf("base push hid the last observation, or did not say that it was read before the push (%t): %+v",
			facts.ReadinessBeforePush, observation)
	}
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	due, _, err := r.windowRepairsDue(ctx, repo)
	if err != nil || len(due) != 0 {
		t.Fatalf("one push to main created per-head repairs: %v, %v", due, err)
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
		if strings.Contains(query, "p0:pullRequest") && strings.Contains(query, "potentialMergeCommit") {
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

// TestGitHubReadinessContinuesAfterAnIncompleteSubject still visits later subjects, renews the
// completion clock and leaves unread the conflict result of the pull request whose test merge is
// built on a commit outside main's history.
func TestGitHubReadinessContinuesAfterAnIncompleteSubject(t *testing.T) {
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
	fake.mu.Lock()
	fake.comparisonOf = map[string]string{"base...previous-base": "diverged"}
	fake.mu.Unlock()
	firstPull["potentialMergeCommit"].(map[string]any)["parents"] = map[string]any{"nodes": []any{map[string]any{"oid": "previous-base"}, map[string]any{"oid": "head-7"}}}
	for n := 8; n <= 107; n++ {
		p := readinessTestPull("UNKNOWN", "base")
		p["number"], p["headRefOid"], p["reviewDecision"] = n, fmt.Sprintf("head-%d", n), "REVIEW_REQUIRED"
		if n <= 26 {
			p["reviewDecision"] = "APPROVED"
		}
		fake.pulls = append(fake.pulls, p)
	}
	if err := r.sweepGitHubReadiness(ctx); err == nil {
		t.Error("a test merge outside main's history returned no error")
	}
	var after time.Time
	if err := r.pool.QueryRow(ctx, coverage).Scan(&after); err != nil || !after.After(first) {
		t.Fatalf("the sweep left the clock at %v, want one after %v: %v", after, first, err)
	}
	if got := readGitHubReadinessTest(t, r); got["conflict"] != "UNKNOWN" || got["merge_commit"] != nil {
		t.Fatalf("#7 kept a conflict result of a test merge outside main's history: %v", got)
	}
	var head string
	if err := r.pool.QueryRow(ctx, `select github_readiness->>'head' from pull_request_window_facts
		where repo='acme/widgets' and number=107`).Scan(&head); err != nil || head != "head-107" {
		t.Fatalf("the incomplete first subject prevented the later page from being written: %q, %v", head, err)
	}
}

// TestGitHubReadinessIsStoredWhereTheCIRecordCannotBeRead sweeps #7 while the CI record cannot be
// read. GitHub's answer is stored whole and covers #7. Only the two check sets that a server of the
// release before reads are missing, which it waits for, and the log says so at WARN.
//
// Fails where the failed read of the CI record ends the sweep before it stores GitHub's answer.
func TestGitHubReadinessIsStoredWhereTheCIRecordCannotBeRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	recordReadinessChecks(t, r.pool, readinessRun("head-7", "ci-ok", 11, "success"))
	primeReadiness(t, r)
	if got := readGitHubReadinessTest(t, r); got["head_checks"] == nil || got["merge_checks"] == nil {
		t.Fatalf("control: with the CI record read, #7 is stored without its check sets: %v", got)
	}
	for _, statement := range []string{
		`update pull_request_window_facts set github_readiness = null where repo = 'acme/widgets' and number = 7`,
		`alter table ci_lane_covers rename to ci_lane_covers_away`,
	} {
		if _, err := r.pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	var buffer lockedBuffer
	r.logger = slog.New(slog.NewJSONHandler(&buffer, nil))
	if err := r.sweepGitHubReadiness(ctx); err != nil {
		t.Fatalf("the sweep failed where the CI record could not be read: %v", err)
	}
	got := readGitHubReadinessTest(t, r)
	if got["review"] != "APPROVED" || got["conflict"] != "MERGEABLE" || got["rules"] == nil || got["head_checks"] != nil || got["merge_checks"] != nil {
		t.Fatalf("#7 is stored as %v; want GitHub's answer whole, without the two check sets", got)
	}
	if warned := recordsAtLevel(&buffer, "WARN"); len(warned) != 1 || !strings.Contains(fmt.Sprint(warned[0]["error"]), "ci_lane_covers") {
		t.Fatalf("the sweep warned %v, want one line that names the failed read of the CI record", warned)
	}
}

// TestGitHubReadinessRepairsAStagingMemberBeforeOlderDebt reads a tested member
// first after the target base moves.
func TestGitHubReadinessRepairsAStagingMemberBeforeOlderDebt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const repo = "acme/widgets"
	const member = 900
	const backlog = 41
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
		repo, backlog); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha, github_readiness, github_readiness_invalidated_at)
		select $1, n, 'head-' || n, jsonb_build_object('head','head-' || n,'read_at',now() - interval '1 minute'), now()
		from generate_series(1,$2::integer) n on conflict (repo, number) do update
		set github_readiness=excluded.github_readiness, github_readiness_invalidated_at=excluded.github_readiness_invalidated_at`,
		repo, backlog); err != nil {
		t.Fatal(err)
	}
	for n := 1; n <= backlog; n++ {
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
	var refreshed, total int
	if err := r.pool.QueryRow(ctx, `select count(*) filter (where github_readiness->>'base' = 'base-2'), count(*)
		from pull_request_window_facts where repo = $1 and (number between 1 and $2 or number = $3)`,
		repo, backlog, member).Scan(&refreshed, &total); err != nil {
		t.Fatal(err)
	}
	if refreshed != 40 || total != backlog+1 {
		t.Fatalf("readiness sweep refreshed %d of %d fixture heads, want 40 of %d", refreshed, total, backlog+1)
	}
}
