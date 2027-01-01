package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
)

// gitAsGitHub is s with Dispatch's git worker's answer, at s's main, for each pull request whose
// GitHub facts answer MERGEABLE (clean) or CONFLICTING (a conflict), as the window's pass sets it
// (mergewindow.GitConflict): these tests' fixtures give the conflict with main as GitHub's answer,
// and the loader leaves the worker's answer to the pass. Any other answer stays no answer. The
// worker answers an upper layer of a stack on the head of the layer under it (Below), as the window
// asks it.
func gitAsGitHub(s mergewindow.Snapshot) mergewindow.Snapshot {
	heads := mergewindow.BaseHeads(s)
	s.PullRequests = slices.Clone(s.PullRequests)
	for k := range s.PullRequests {
		p := &s.PullRequests[k]
		o := p.GitHubReadiness
		if o == nil {
			continue
		}
		verdict := map[string]conflicts.Verdict{mergewindow.MergeableYes: conflicts.VerdictClean,
			mergewindow.MergeableConflicting: conflicts.VerdictChangeConflictsBase}[o.Conflict]
		if verdict != "" {
			p.GitConflict = &mergewindow.GitConflict{Head: p.Head, Base: s.BaseSHA, Branch: s.DefaultBranch, Verdict: verdict}
			if p.BaseRef != s.DefaultBranch {
				p.GitConflict.Below = heads[p.BaseRef]
			}
		}
	}
	return s
}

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
		p["fullDatabaseId"], p["reviewDecision"] = id, "REVIEW_REQUIRED"
		p["repository"] = map[string]any{"fullDatabaseId": repository}
		if observedBase != "" {
			p["baseRefOid"] = observedBase
		} else {
			delete(p, "baseRefOid")
		}
		return p
	}
	fake.pulls = []map[string]any{pull("3000000017", "9007199254740993")}
	// The census reads #7's facts as a candidate's, in a direct read too: that read answers the
	// list's IDs, and the targeted repair's read answers new ones, which it keeps.
	fake.direct[7] = pull("3000000017", "9007199254740993")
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
	fake.mu.Lock()
	fake.direct[7] = pull("3000000018", "9007199254740994")
	fake.mu.Unlock()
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
			if renewed := readinessCoverageRenewed(t, r, seeded); renewed != tc.complete {
				t.Errorf("the persisted completeness marker renewed = %t, want %t", renewed, tc.complete)
			}
			if got := readGitHubReadinessTest(t, r)["conflict"]; got != "CONFLICTING" {
				t.Errorf("the same native observation must still block a merge: %v", got)
			}
		})
	}
}

// GitHub's conflict result counts for nothing in readiness (spec "Readiness facts"): Dispatch's git
// worker answers the conflict with main. So the read takes the rules and the checks at the head of
// a pull request GitHub answers CONFLICTING as of any other, and owes them until it has them, and
// the pull request is ready where the git worker answers clean and refused where it answers a
// conflict. A Legion task subject's evidence reads GitHub's conflict too (covered), and its read
// owes those facts all the same.
func TestTheReadinessReadTakesEveryFactOfAPullRequestGitHubAnswersConflicting(t *testing.T) {
	t.Parallel()
	for _, native := range []bool{false, true} {
		t.Run(map[bool]string{false: "window_subject", true: "task_subject"}[native], func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			pull := readinessTestPull("CONFLICTING", "base")
			pull["baseRefOid"] = "base"
			pull["statusCheckRollup"] = readinessCheckRollup("head-7", "ci-ok", "COMPLETED", "SUCCESS", 1)
			if native {
				seedWindowRepository(t, ctx, r.pool)
				seedReadinessCoverage(t, r)
				seedNativeConflictReadinessSubject(t, r, "acme/widgets")
				pull["fullDatabaseId"] = "700"
				pull["repository"] = map[string]any{"fullDatabaseId": "300"}
			}
			fake.pulls = []map[string]any{pull}
			fake.direct[7] = pull
			fake.readinessBranchRules = []any{readinessBranchRule("ci-ok")}
			primeReadiness(t, r)
			p, _ := readinessSnapshotOfSeven(t, ctx, r)
			o := p.GitHubReadiness
			if o == nil || o.Conflict != mergewindow.MergeableConflicting {
				t.Fatalf("setup: #7's facts are %+v; want GitHub's CONFLICTING kept", o)
			}
			if o.NonCandidate || o.Rules == nil || o.HeadChecks == nil || o.HeadChecks.Commit != "head-7" {
				t.Fatalf("the read of #7, which GitHub answers CONFLICTING, is %+v; want its rules and its checks at head-7", o)
			}
			s, err := NewAttributor().LoadEveryWindowSnapshot(ctx, r.pool, "acme/widgets", windowSnapshotNow(t, ctx, r.pool))
			if err != nil {
				t.Fatal(err)
			}
			clean := p.WithGitClean()
			if got := mergewindow.GitHubAdmission(clean, s.BaseSHA, s.Producer, mergewindow.BranchRulesAdmission); !got.Ready {
				t.Fatalf("#7 with a clean answer of the git worker is %+v; want ready whatever GitHub answers", got)
			}
			conflict := p
			conflict.GitConflict = &mergewindow.GitConflict{Head: p.Head, Base: s.BaseSHA, Branch: s.DefaultBranch, Verdict: conflicts.VerdictChangeConflictsBase}
			if got := mergewindow.GitHubAdmission(conflict, s.BaseSHA, s.Producer, mergewindow.BranchRulesAdmission); got.Ready || got.Unread != "" {
				t.Fatalf("#7 with a git conflict is %+v; want refused", got)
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
			incomplete["reviewDecision"] = "REVIEW_REQUIRED"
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
			// #7 is a candidate whatever GitHub's conflict result, so beside the direct terminal read the
			// census reads its facts directly once.
			if confirmed != 2 || reread != 2 {
				t.Fatalf("wanted two confirmation pages, a direct read of the candidate's facts and a direct terminal read, got %d and %d", confirmed, reread)
			}
			if (err == nil) != tc.complete {
				t.Errorf("census returned %v, want complete=%t", err, tc.complete)
			}
			if renewed := readinessCoverageRenewed(t, r, seeded); renewed != tc.complete {
				t.Errorf("the persisted completeness marker renewed = %t, want %t", renewed, tc.complete)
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
	f.applyChecks(out, nil, readinessProducer(0))
	if out.HeadChecks == nil {
		t.Fatal("the completed watermark did not accept its successful run")
	}
	f.applyChecks(out, []windowReadinessStatus{pending}, readinessProducer(0))
	if out.HeadChecks != nil {
		t.Fatalf("run 23 stayed readable after pending run 24: %+v", out.HeadChecks)
	}
}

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
	cost.rememberReadinessRules(repo, "main", mergewindow.GitHubReadinessRules{Ref: "main", Checks: mergewindow.BranchRules{Read: true}}, nil, windowTestStart)
	r := &WindowReconcile{}
	got := r.githubReadiness(t.Context(), windowReadinessRepo{windowRepo: repo, trunk: "main"}, pull, windowTestStart, cost)
	cause, unread := cost.unread[PullRequestKey{Repo: name, Number: 7}]["github_readiness_head_checks"]
	if got.HeadChecks != nil || !unread || cause.message == "" || len(cause.fields) == 0 {
		t.Fatalf("mismatched commit: checks = %+v, unread causes = %v", got.HeadChecks, cost.unread)
	}
	pull.ReadinessHead = json.RawMessage("null")
	cost = &windowPassCost{}
	cost.rememberReadinessRules(repo, "main", mergewindow.GitHubReadinessRules{Ref: "main", Checks: mergewindow.BranchRules{Read: true}}, nil, windowTestStart)
	got = r.githubReadiness(t.Context(), windowReadinessRepo{windowRepo: repo, trunk: "main"}, pull, windowTestStart, cost)
	if got.HeadChecks == nil || len(got.HeadChecks.Contexts) != 0 || len(cost.unread) != 0 {
		t.Fatalf("empty rollup: checks = %+v, unread causes = %v", got.HeadChecks, cost.unread)
	}
}

// GitHub's CONFLICTING decides nothing for the merge bot: just before the merge call git merges the
// tested head into the default branch itself (dispatch://INFRA-7964/spec#b-r-land). So the read of a
// conflicting pull request keeps the rules and the checks at its head, with which the bot judges it.
// The review-required control is outside a native task and keeps neither.
func TestReadinessKeepsTheRulesAndHeadChecksOfAConflictingPullRequest(t *testing.T) {
	t.Parallel()
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	r, _ := newReadinessTestReconcile(t)
	for _, row := range []struct {
		name, mergeable, review string
		candidate               bool
	}{
		{"conflicting", "CONFLICTING", "APPROVED", true},
		{"a review required", "MERGEABLE", "REVIEW_REQUIRED", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			body := readinessTestPull(row.mergeable, "base")
			body["reviewDecision"] = row.review
			body["potentialMergeCommit"] = nil
			body["readinessHead"] = readinessCheckRollup("head-7", "ci-ok", "COMPLETED", "SUCCESS", 23)
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			var pull windowGitHubPull
			if err := json.Unmarshal(raw, &pull); err != nil {
				t.Fatal(err)
			}
			cost := &windowPassCost{}
			cost.rememberReadinessRules(repo, "main", mergewindow.GitHubReadinessRules{Ref: "main", Required: []string{"ci-ok"},
				Checks: mergewindow.BranchRules{Read: true}}, nil, windowTestStart)
			got := r.githubReadiness(t.Context(), windowReadinessRepo{windowRepo: repo, trunk: "main"}, pull, windowTestStart, cost)
			if got == nil {
				t.Fatal("readiness = nil, want one read")
			}
			kept := got.Rules != nil && got.HeadChecks != nil && got.HeadChecks.Commit == "head-7" &&
				slices.ContainsFunc(got.HeadChecks.Contexts, func(c mergewindow.GitHubCheckEvidence) bool { return c.Name == "ci-ok" })
			if got.NonCandidate == row.candidate || kept != row.candidate {
				t.Fatalf("non_candidate=%t rules=%+v head checks=%+v; want candidate=%t with the rules and head checks only then",
					got.NonCandidate, got.Rules, got.HeadChecks, row.candidate)
			}
			if row.mergeable == "CONFLICTING" && got.Conflict != "CONFLICTING" {
				t.Fatalf("conflict = %q, want GitHub's CONFLICTING kept", got.Conflict)
			}
		})
	}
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
	for _, fact := range []string{"github_readiness_rules", "github_readiness_head_checks"} {
		t.Run(fact, func(t *testing.T) {
			body := readinessTestPull("MERGEABLE", "base")
			body["readinessHead"] = nil
			if fact == "github_readiness_head_checks" {
				body["readinessHead"] = readinessCheckRollup(canary, "ci", "COMPLETED", "SUCCESS", 23)
			}
			raw, err := json.Marshal(body)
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
			got := r.githubReadiness(t.Context(), windowReadinessRepo{windowRepo: repo, trunk: "main"}, pull, windowTestStart, cost)
			if got == nil || got.Head != "head-7" || got.Review != "APPROVED" || got.Conflict != "MERGEABLE" || got.NonCandidate {
				t.Fatalf("a failed readiness read changed the independent evidence: %+v", got)
			}
			if (got.Rules == nil) != (fact == "github_readiness_rules") ||
				(got.HeadChecks == nil) != (fact == "github_readiness_rules" || fact == "github_readiness_head_checks") {
				t.Fatalf("a failed %s read changed the other readiness evidence: %+v", fact, got)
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
			if fact == "github_readiness_rules" &&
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
// target base, and keeps GitHub's MERGEABLE only where its test merge is built on
// that base; a test merge supplies no evidence, the checks count at the head. A committed
// delivery wakes the repair of the fact it changed while the census is blocked.
// A label-only delivery is journaled and keeps GitHub's review decision. A read
// that began before a delivery does not restore the review. A partial rollup does
// not advance the repository's clock, a moved head reuses no observation, and a
// complete sweep replaces facts when no event arrived.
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
			// A stale test merge counts for nothing: the checks count at the head alone.
			if err := r.sweepGitHubReadiness(t.Context()); err != nil {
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
			if _, held := got["merge_checks"]; held || got["merge_commit"] != nil || got["mergeability_pending"] != nil || got["head_checks"] == nil {
				t.Fatalf("the observation kept evidence of GitHub's test merge, or lost the current head's checks: %v", got)
			}
		})
	}
	for _, kind := range []string{"status", "review_change"} {
		t.Run(kind, func(t *testing.T) { testRepairOfAnEventWhileCensusWaits(t, kind) })
	}
	t.Run("label_only", testLabelOnlyDeliveryKeepsTheObservation)
	t.Run("delayed_old_answer", testInFlightAnswerIsRejectedAndRepaired)
	for _, kind := range []string{"incomplete_page", "stale_head", "lost_event"} {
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

func testRepairOfAnEventWhileCensusWaits(t *testing.T, kind string) {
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
	case "review_change":
		unread = "review"
		e = windowBodyEnvelope(t, "review", "pr.7.review", "pull_request_review",
			windowReviewBody(7, 701, "bob", "changes_requested", "head-7", "head-7", "2026-09-03T12:03:00Z"))
	default:
		t.Fatalf("no delivery for the case %q", kind)
	}
	testReadinessRepairWhileCensusWaits(t, r, fake, in, e, kind, unread)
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

// TestGitHubReadinessChecksEventReadsTheObservedHeadsChecks stores readiness for
// h2 while the facts row still names h1: a checks event at h2 that names a newer
// ci-ok run than the stored one removes the stored head checks.
func TestGitHubReadinessChecksEventReadsTheObservedHeadsChecks(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	pool, ctx := deliveryTestPool(t)
	seedApprovedSeven(t, ctx, pool, "h1")
	recordWindowPayload(t, ctx, pool, map[string]any{"kind": "checks", "number": "7", "sha": "h1",
		"check_runs": []any{map[string]any{"name": "ci-ok", "id": 100, "conclusion": "success", "app_id": 15368}}})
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
	in := &Intake{pool: pool, attributor: NewAttributor(), windowRepos: []string{repo}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	rerun := &contracts.Envelope{EventID: "checks-h2", Source: "github", SourceEventID: "checks-h2",
		Topic:   contracts.GithubTopicPrefix + "acme.widgets.pr.7.checks",
		Payload: `{"kind":"checks","repo":"acme/widgets","number":"7","sha":"h2","check_runs":[{"name":"ci-ok","id":300,"app_id":15368}]}`}
	if _, err := in.route(ctx, nil, rerun); err != nil {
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
	seedRecordedRepositoryRow(t, ctx, pool, "base", time.Now())
	for n, head := range []string{"h1", "h2"} {
		recordWindowPayload(t, ctx, pool, map[string]any{"kind": "checks", "number": "7", "sha": head,
			"check_runs": []any{map[string]any{"name": "ci-ok", "id": 100 * (n + 1), "conclusion": "success", "app_id": 15368}}})
	}
	if tag, err := pool.Exec(ctx, `update pull_request_window_facts set github_readiness = '{"head":"h1","base_ref":"main"}' where repo=$1 and number=7`, repo); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("seed h1 observation on h2 facts row: %v (%v)", err, tag)
	}
	eventPool, eventPID := windowChecksConnection(t, pool, nil)
	in := &Intake{pool: eventPool, attributor: NewAttributor(), windowRepos: []string{repo}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	rerun := &contracts.Envelope{EventID: "checks-h2", Source: "github", SourceEventID: "checks-h2",
		Topic:   contracts.GithubTopicPrefix + "acme.widgets.pr.7.checks",
		Payload: `{"kind":"checks","repo":"acme/widgets","number":"7","sha":"h2","check_runs":[{"name":"ci-ok","id":300,"app_id":15368}]}`}
	eventDone, control := make(chan error, 1), make(chan error, 1)
	gate := storetest.NewStatementGate()
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "with checks as materialized")
	}, func(ctx context.Context, conn *pgx.Conn) {
		go func() {
			_, failures := in.route(ctx, nil, rerun)
			eventDone <- joined(failures)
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
	writer := WindowReconcile{pool: writerPool, clock: clock.Real()}
	parsed, err := settingRepo(repo)
	if err != nil {
		t.Fatal(err)
	}
	started, err := writer.windowClock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	o := &mergewindow.GitHubReadiness{Head: "h2", BaseRef: "main", Review: "APPROVED", Conflict: "UNKNOWN", ReadAt: started,
		Rules: &mergewindow.GitHubReadinessRules{Ref: "main", Required: []string{"ci-ok"},
			Checks: mergewindow.BranchRules{CheckApps: map[string][]int64{"ci-ok": {15368}}}},
		HeadChecks: &mergewindow.GitHubReadinessChecks{Commit: "h2", Contexts: []mergewindow.GitHubCheckEvidence{
			{Name: "ci-ok", App: 15368, Run: 200, State: "COMPLETED", Conclusion: "SUCCESS"}}}}
	covered, err := writer.storeReadinessSubject(ctx, windowReadinessRepo{windowRepo: parsed, trunk: "main"},
		windowGitHubPull{Number: 7, State: "OPEN", Head: "h2", BaseRef: "main", Mergeable: "UNKNOWN"}, started, o)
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
		join pull_request_window_checks c on c.repo=f.repo and c.number=f.number and c.head_sha=f.head_sha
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

func raceChecksEventWithSweepCommit(t *testing.T, ctx context.Context, pool *store.Pool) (*mergewindow.GitHubReadiness, string) {
	t.Helper()
	const repo = "acme/widgets"
	seedRecordedRepositoryRow(t, ctx, pool, "base", time.Now())
	in := &Intake{pool: pool, attributor: NewAttributor(), windowRepos: []string{repo}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	rerun := &contracts.Envelope{EventID: "checks-h2", Source: "github", SourceEventID: "checks-h2",
		Topic:   contracts.GithubTopicPrefix + "acme.widgets.pr.7.checks",
		Payload: `{"kind":"checks","repo":"acme/widgets","number":"7","sha":"h2","check_runs":[{"name":"ci-ok","id":300,"app_id":15368}]}`}
	gate := storetest.NewStatementGate()
	writerPool, writer := windowChecksConnection(t, pool, gate)
	eventDone, control := make(chan error, 1), make(chan error, 1)
	gate.Arm(func(data pgx.TraceQueryStartData) bool { return data.SQL == "commit" }, func(ctx context.Context, _ *pgx.Conn) {
		go func() {
			_, failures := in.route(ctx, nil, rerun)
			eventDone <- joined(failures)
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
	sweep := WindowReconcile{pool: writerPool, clock: clock.Real()}
	parsed, err := settingRepo(repo)
	if err != nil {
		t.Fatal(err)
	}
	started, err := sweep.windowClock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	o := &mergewindow.GitHubReadiness{Head: "h2", BaseRef: "main", Review: "APPROVED", Conflict: "UNKNOWN", ReadAt: started,
		Rules: &mergewindow.GitHubReadinessRules{Ref: "main", Required: []string{"ci-ok"},
			Checks: mergewindow.BranchRules{CheckApps: map[string][]int64{"ci-ok": {15368}}}},
		HeadChecks: &mergewindow.GitHubReadinessChecks{Commit: "h2", Contexts: []mergewindow.GitHubCheckEvidence{
			{Name: "ci-ok", App: 15368, Run: 200, State: "COMPLETED", Conclusion: "SUCCESS"}}}}
	covered, err := sweep.storeReadinessSubject(ctx, windowReadinessRepo{windowRepo: parsed, trunk: "main"},
		windowGitHubPull{Number: 7, State: "OPEN", Head: "h2", BaseRef: "main", Mergeable: "UNKNOWN"}, started, o)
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
	if err := pool.QueryRow(ctx, `select f.github_readiness, f.head_sha, (select c.settlement from pull_request_window_checks c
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
	recordWindowPayload(t, ctx, pool, map[string]any{"kind": "checks", "number": "7", "sha": "h2",
		"check_runs": []any{map[string]any{"name": "ci-ok", "id": 300, "app_id": 15368}}})
	held, adopted, _ := storeUnderANewerObservation(t, ctx, pool, nil)
	if !adopted.ReadAt.Equal(held.ReadAt) {
		t.Fatalf("control: the sweep stored an observation read at %s; want the newer one read at %s adopted", adopted.ReadAt, held.ReadAt)
	}
	if adopted.HeadChecks != nil {
		t.Fatalf("the adopted observation kept run 200 after the head's checks row recorded run 300: %+v", adopted.HeadChecks.Contexts)
	}
}

// TestGitHubReadinessSweepComparesAnAdoptedObservationsChecksVersion: the listener's record holds
// run 200 of ci-ok. The sweep adopts a newer stored observation of run 200 and counts it as covered,
// unless the head's checks row is written while the sweep stores it. Fails when the sweep's version
// check misses that write and counts the observation as covered.
func TestGitHubReadinessSweepComparesAnAdoptedObservationsChecksVersion(t *testing.T) {
	t.Parallel()
	sweepCoversUnlessRecordWritten(t, "pull_request_window_checks", func(t *testing.T, ctx context.Context, pool *store.Pool) {
		recordWindowPayload(t, ctx, pool, map[string]any{"kind": "checks", "number": "7", "sha": "h2",
			"check_runs": []any{map[string]any{"name": "ci-ok", "id": 200, "conclusion": "success", "app_id": 15368}}})
	})
}

// TestGitHubReadinessSweepComparesDispatchCIRecordVersion: Dispatch's own CI record serves and holds
// run 200 of ci-ok. The sweep adopts a newer stored observation of run 200 and counts it as covered,
// unless that record is written while the sweep stores it. Fails when the sweep's version check reads
// the listener's record alone, so a write of Dispatch's record during the store leaves the
// observation counted as covered.
func TestGitHubReadinessSweepComparesDispatchCIRecordVersion(t *testing.T) {
	t.Parallel()
	sweepCoversUnlessRecordWritten(t, "pull_request_event_window_checks", func(t *testing.T, ctx context.Context, pool *store.Pool) {
		recordWindowView(t, ctx, pool, 7, "h2", windowRecord(1, windowRecordRun{"ci-ok", 200, "success"}))
	})
}

func sweepCoversUnlessRecordWritten(t *testing.T, table string, record func(t *testing.T, ctx context.Context, pool *store.Pool)) {
	t.Helper()
	for _, write := range []bool{false, true} {
		t.Run(fmt.Sprintf("write=%t", write), func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedApprovedSeven(t, ctx, pool, "h2")
			record(t, ctx, pool)
			var gate *storetest.StatementGate
			wrote := make(chan error, 1)
			if write {
				gate = storetest.NewStatementGate()
				gate.Arm(func(data pgx.TraceQueryStartData) bool {
					return strings.Contains(data.SQL, "with checks as materialized")
				}, func(ctx context.Context, _ *pgx.Conn) {
					tag, err := pool.Exec(ctx, `update `+table+` set settlement = settlement
						where repo = 'acme/widgets' and number = 7 and head_sha = 'h2'`)
					if err == nil && tag.RowsAffected() != 1 {
						err = fmt.Errorf("the write changed %d rows of %s", tag.RowsAffected(), table)
					}
					wrote <- err
				})
			}
			held, adopted, covered := storeUnderANewerObservation(t, ctx, pool, gate)
			if write {
				select {
				case err := <-wrote:
					if err != nil {
						t.Fatal(err)
					}
				default:
					t.Fatal("the sweep did not reach its gated write")
				}
			}
			if !adopted.ReadAt.Equal(held.ReadAt) || adopted.HeadChecks == nil {
				t.Fatalf("control: want the newer observation stored with its run 200; got %+v", adopted)
			}
			if covered == write {
				t.Fatalf("the sweep counted the adopted observation as covered = %t; want %t, as %s written during its store = %t",
					covered, !write, table, write)
			}
		})
	}
}

func storeUnderANewerObservation(t *testing.T, ctx context.Context, pool *store.Pool, gate *storetest.StatementGate) (held, stored *mergewindow.GitHubReadiness, covered bool) {
	t.Helper()
	const repo = "acme/widgets"
	seedRecordedRepositoryRow(t, ctx, pool, "base", time.Now())
	writerPool := pool
	if gate != nil {
		writerPool, _ = windowChecksConnection(t, pool, gate)
	}
	sweep := WindowReconcile{pool: writerPool, clock: clock.Real()}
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
		windowGitHubPull{Number: 7, State: "OPEN", Head: "h2", BaseRef: "main", Mergeable: "UNKNOWN"}, started, o)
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
	for _, mergeable := range []string{"UNKNOWN", "CONFLICTING"} {
		t.Run(mergeable, func(t *testing.T) {
			t.Parallel()
			testNativeReviewCheckPolicySurvivesMissingApprovalAndMerge(t, mergeable)
		})
	}
}

func testNativeReviewCheckPolicySurvivesMissingApprovalAndMerge(t *testing.T, mergeable string) {
	t.Helper()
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
	p := readinessTestPull(mergeable, "base")
	p["baseRefOid"] = "base"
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

func TestReadinessSweepReadsTheMergedHeadOfAWaitingReview(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	const repo, issue, head = "acme/widgets", "LINK-1", "head-7"
	seedLinkIssues(t, ctx, r.pool, 1)
	seedWindowRepository(t, ctx, r.pool)
	seedReadHead(t, ctx, r.pool, repo, 7, "merged", issue)
	if err := ConfigureTaskReadinessRepositories(ctx, r.pool, []string{repo}); err != nil {
		t.Fatal(err)
	}
	const repositoryID, pullID = 101, 701
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := r.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`update pull_request_heads set pull_repository_id = $2, pull_request_id = $3,
		merge_commit_sha = 'merge-7', merged_at = clock_timestamp() where repo = $1 and number = 7`, repo, repositoryID, pullID)
	const attempt = "01a00000-0000-7000-8000-000000000001"
	exec(`insert into workflow_task_slots (issue_key, task_key, task_id, attempt)
		values ($1, 'default/review', 'review', $2)`, issue, attempt)
	exec(`insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
		values ($1, $2, 'default/review', 'review', $2, 'LINK', 'default', 0, '{"role":"reviewer"}')`, issue, attempt)
	exec(`insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, placement)
		values ($1, $2, 1, 'default/review', 'step', 0, 1, 'reviewer', gen_random_uuid(),
			jsonb_build_object('repository', $3::text, 'revision', $4::text, 'pull_request', 7))`, issue, attempt, repo, head)
	exec(`insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, task_decision)
		values ($1, $2, 1, 'review passed', 'pass', $3, '{}', 'waiting')`, issue, attempt, head)
	exec(`insert into pull_request_window_facts (repo, number, head_sha, github_readiness)
		values ($1, 7, $2, jsonb_build_object('head', $2::text, 'base_ref', 'main', 'base', 'base', 'read_at',
			clock_timestamp() - interval '2 hours', 'repository_id', $3::bigint, 'pull_id', $4::bigint,
			'rules', jsonb_build_object('ref', 'main', 'required', '["ci-ok"]'::jsonb, 'checks', '{"read":true}'::jsonb,
				'read_at', clock_timestamp() - interval '2 hours'), 'head_checks', null))
		on conflict (repo, number) do update set github_readiness = excluded.github_readiness`, repo, head, repositoryID, pullID)

	fake.pulls = []map[string]any{}
	p := readinessTestPull("UNKNOWN", "base")
	p["state"], p["fullDatabaseId"] = "MERGED", pullID
	p["repository"] = map[string]any{"fullDatabaseId": repositoryID}
	fake.direct[7] = p
	sweep := func(state, conclusion string) {
		t.Helper()
		p["statusCheckRollup"] = readinessCheckRollup(head, "ci-ok", state, conclusion, 9511)
		if err := r.sweepGitHubReadiness(ctx); err != nil {
			t.Fatal(err)
		}
	}
	assertState := func(state string) {
		t.Helper()
		var got *mergewindow.GitHubReadiness
		err := r.pool.QueryRow(ctx, `select github_readiness from pull_request_window_facts
			where repo = $1 and number = 7`, repo).Scan(&got)
		if err != nil || got == nil || got.HeadChecks == nil || got.HeadChecks.Commit != head ||
			len(got.HeadChecks.Contexts) != 1 || got.HeadChecks.Contexts[0].State != state {
			t.Fatalf("the merged head's rollup did not record ci-ok as %s: %+v, %v", state, got, err)
		}
	}
	sweep("QUEUED", "")
	assertState("QUEUED")
	deliverRulesetWake(t, r)
	sweep("COMPLETED", "SUCCESS")
	assertState("QUEUED")
	settleRulesetWake(t, r)
	sweep("COMPLETED", "SUCCESS")
	assertState("COMPLETED")
	exec(`update workflow_run_reports set task_decision = 'pass' where issue_key = $1 and run_id = $2`, issue, attempt)
	exec(`update pull_request_window_facts set github_readiness_invalidated_at = clock_timestamp()
		where repo = $1 and number = 7`, repo)
	sweep("QUEUED", "")
	assertState("COMPLETED")
}

// TestGitHubReadinessBasePushPreservesHeadEvidence keeps the whole observation on a base push, and
// says that it was read before the push.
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
	if got := readGitHubReadinessTest(t, r); got["conflict"] != "MERGEABLE" || got["head_checks"] == nil {
		t.Fatalf("a default-base push rewrote the observation: %v", got)
	}
	facts := windowFactsOf(t, r, 7).Facts
	observation := facts.GitHubReadiness
	if observation == nil || observation.Review != "APPROVED" || observation.HeadChecks == nil ||
		observation.Rules == nil || observation.Conflict != "MERGEABLE" ||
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

// TestGitHubReadinessTargetPushForgetsGitHubsConflictResult: a push to the branch a pull request
// targets, other than the default branch, leaves GitHub's conflict result given at the old target
// unknown, and keeps the observed head.
func TestGitHubReadinessTargetPushForgetsGitHubsConflictResult(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	pull := readinessTestPull("MERGEABLE", "base")
	pull["baseRefName"] = "release"
	fake.pulls = []map[string]any{pull}
	primeReadiness(t, r)
	if got := readGitHubReadinessTest(t, r); got["conflict"] != "MERGEABLE" || got["base_ref"] != "release" {
		t.Fatalf("expected GitHub's MERGEABLE at release before the push: %v", got)
	}

	in := &Intake{pool: r.pool, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"},
		heldDurable: heldDurable{tuning: tuningFor(t)}}
	body := windowPushBody("base", "base-2", "unrelated.txt")
	body["ref"] = "refs/heads/release"
	if _, err := in.route(ctx, nil, windowBodyEnvelope(t, "release-push", "push.branch.release", "push", body)); err != nil {
		t.Fatal(err)
	}
	if got := readGitHubReadinessTest(t, r); got["conflict"] != "UNKNOWN" || got["head"] != "head-7" {
		t.Fatalf("target push did not forget GitHub's conflict result while preserving the observed head: %v", got)
	}
}

// TestGitHubReadinessApprovalDoesNotEraseAnEarlierDenial delivers Bob's change
// request and then Alice's approval, and GitHub's review decision lags the events:
// the read after both still answers APPROVED. Bob's request stands until an event of
// Bob's lifts it (windowReadinessFence.ChangeRequests), so the read leaves the review
// fact unread and #7 uncovered, and Alice's approval does not stand for Bob's.
//
// Fails where a read after a change request stores a review decision other than
// CHANGES_REQUESTED, or where another reviewer's approval lifts the request.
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

// TestGitHubReadinessDoesNotWriteAcrossASettlementChange keeps the earlier
// observation when a check settlement changes before the write.
func TestGitHubReadinessDoesNotWriteAcrossASettlementChange(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const repoName = "acme/widgets"
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	primeReadiness(t, r)
	if _, err := r.pool.Exec(ctx, `insert into pull_request_window_checks (repo, number, head_sha, settlement, failed_checks)
		values ($1,7,'head-7','{"check_runs":[]}','{}')`, repoName); err != nil {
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
		tag, err := r.pool.Exec(ctx, `update pull_request_window_checks set unread=true
			where repo=$1 and number=7 and head_sha='head-7'`, repoName)
		if err == nil && tag.RowsAffected() != 1 {
			err = fmt.Errorf("the control changed %d settlement rows", tag.RowsAffected())
		}
		changed <- err
	})
	pool, _ := windowChecksConnection(t, r.pool, gate)
	writer := WindowReconcile{pool: pool, clock: r.clock}
	repo, err := settingRepo(repoName)
	if err != nil {
		t.Fatal(err)
	}
	scope := windowReadinessRepo{windowRepo: repo, trunk: "main"}
	covered, err := writer.storeReadinessSubject(ctx, scope, windowGitHubPull{Number: 7, State: "OPEN", Head: "head-7", BaseRef: "main", Mergeable: "MERGEABLE"}, started, observation)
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
