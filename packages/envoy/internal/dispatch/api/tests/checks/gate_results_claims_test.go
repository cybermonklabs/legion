//go:build testhooks

package checks_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type gatePulls struct {
	mu      sync.Mutex
	pulls   map[int]map[string]any
	carried map[string][]int
}

func (p *gatePulls) Set(number int, title, branch, commit, headRepo, body string, updated time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pulls == nil {
		p.pulls = map[int]map[string]any{}
	}
	const baseRepo = "acme/widgets"
	baseID, pullID := apitest.TestPullIDs(baseRepo, number)
	p.pulls[number] = map[string]any{
		"id": pullID, "number": number, "title": title, "body": body,
		"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", baseRepo, number),
		"state":    "open", "merged": false, "updated_at": updated.UTC().Format(time.RFC3339),
		"head": map[string]any{"ref": branch, "sha": commit, "repo": map[string]any{"id": apitest.TestRepositoryIDOf(headRepo), "full_name": headRepo}},
		"base": map[string]any{"ref": "main", "repo": map[string]any{"id": baseID, "full_name": baseRepo}},
	}
}

func (p *gatePulls) Carry(commit string, number int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.carried == nil {
		p.carried = map[string][]int{}
	}
	p.carried[commit] = append(p.carried[commit], number)
}

func (p *gatePulls) pull(number int) (map[string]any, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	pull, held := p.pulls[number]
	return pull, held
}

func (p *gatePulls) routes() []apitest.GitHubRoute {
	notFound := func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	}
	return []apitest.GitHubRoute{
		{Pattern: "GET /repos/acme/widgets/pulls/{number}", Handler: func(w http.ResponseWriter, r *http.Request) {
			number, _ := strconv.Atoi(r.PathValue("number"))
			pull, held := p.pull(number)
			if !held {
				notFound(w)
				return
			}
			_ = json.NewEncoder(w).Encode(pull)
		}},
		{Pattern: "GET /repos/acme/widgets/pulls/{number}/commits", Handler: func(w http.ResponseWriter, r *http.Request) {
			number, _ := strconv.Atoi(r.PathValue("number"))
			pull, held := p.pull(number)
			if !held {
				notFound(w)
				return
			}
			fmt.Fprint(w, apitest.CommitListAt(pull["head"].(map[string]any)["sha"].(string)))
		}},
		{Pattern: "GET /repos/{owner}/{repo}/commits/{sha}/pulls", Handler: func(w http.ResponseWriter, r *http.Request) {
			named := []map[string]any{}
			p.mu.Lock()
			if r.PathValue("owner")+"/"+r.PathValue("repo") == "acme/widgets" {
				for _, number := range p.carried[r.PathValue("sha")] {
					named = append(named, p.pulls[number])
				}
			}
			p.mu.Unlock()
			_ = json.NewEncoder(w).Encode(named)
		}},
	}
}

func (r gateRig) readClaim(t *testing.T, number int) {
	t.Helper()
	a := delivery.NewAttributor().WithMergeBotClaims([]string{r.repo})
	deps := api.ServerDepsForTest(r.served)
	if _, err := a.RefreshPullRequestHeadFact(t.Context(), deps.Store.Pool, deps.GitHub, nil, nil, r.repo, number, time.Now()); err != nil {
		t.Fatalf("read the claim of %s#%d: %v", r.repo, number, err)
	}
}

func TestTheGateAtAHeadPlacesBranchesOnlyOnClaimedPullRequests(t *testing.T) {
	t.Parallel()
	const partBranch, wholeBranch = "legion/GATE-1-p1", "legion/GATE-1"
	r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes at its own head.\n:::\n\n"+
		":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes at its head.\n:::\n")
	other := testserver.IssueInRepository(t, r.handler, "OTHER", r.repo, "The issue the part actually implements")
	r.Head(t, 70, partBranch, apitest.HeadCommit, nil)
	r.Head(t, 71, wholeBranch, apitest.NewHeadCommit, nil)
	r.Head(t, 72, partBranch, ciEachHeadH3, nil)
	r.Pass(t, "p1", ciEachHeadH3)
	merged := time.Now()
	r.Head(t, 72, partBranch, ciEachHeadH3, &merged)
	pool, ctx := api.ServerDepsForTest(r.served).Store.Pool, t.Context()
	if _, err := pool.Exec(ctx, `update issue_external_links set issue_key = $1 where url = 'https://github.com/acme/widgets/pull/70'`, other.Key); err != nil {
		t.Fatal(err)
	}
	r.Pass(t, "w1", apitest.NewHeadCommit)
	acceptancePlan(t, r, []string{"implementer"}, 1)
	recordGateDaemonRun(t, r, 71, 2, workflowstore.RoleAcceptance, workflowstore.ResultPassed, apitest.NewHeadCommit, apitest.At(15))
	if results, readiness := r.readinessAt(t, apitest.NewHeadCommit, 71); !readiness.Ready || len(results.Failing) != 0 {
		t.Fatalf("the gate let #70's mention hold #71's whole-issue check: results=%+v readiness=%+v", results, readiness)
	}
}

// TestAnUnreadPartsClaimKeepsItTheIssuesAndHoldsNoOtherPullRequest holds the gate to what an
// unread claim does under the one applicability rule (INFRA-4843): #70, open on p1's branch, stays
// a pull request of the issue while its link read is owed, its head is not stamped or its body is
// not read, so its own gate reads its stored head, fails p1 there and fails it at a commit that is
// not that head; and no state of #70's claim changes #71's checks, since w1 applies to #71, not to
// #70, and passed at #71's head.
func TestAnUnreadPartsClaimKeepsItTheIssuesAndHoldsNoOtherPullRequest(t *testing.T) {
	t.Parallel()
	const partBranch, wholeBranch = "legion/GATE-1-p1", "legion/GATE-1"
	for _, tc := range []struct{ name, sql string }{
		{"link read owed", `insert into pull_request_link_reads (repo, number, generation, due_at)
			values ('acme/widgets', 70, nextval('pull_request_link_read_generations'), clock_timestamp())`},
		{"head not stamped", `update pull_request_heads set checked_at = null where repo = 'acme/widgets' and number = 70`},
		{"body not read", `delete from issue_external_links where url = 'https://github.com/acme/widgets/pull/70'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes.\n:::\n\n"+
				":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes.\n:::\n")
			r.Head(t, 70, partBranch, apitest.HeadCommit, nil)
			r.Head(t, 71, wholeBranch, apitest.NewHeadCommit, nil)
			r.Head(t, 72, partBranch, ciEachHeadH3, nil)
			r.Pass(t, "p1", ciEachHeadH3)
			merged := time.Now()
			r.Head(t, 72, partBranch, ciEachHeadH3, &merged)
			r.Pass(t, "w1", apitest.NewHeadCommit)
			requireGateFailures(t, r, apitest.NewHeadCommit, 71, nil)
			requireGateFailures(t, r, apitest.HeadCommit, 70, []string{"p1"})
			if _, err := api.ServerDepsForTest(r.served).Store.Pool.Exec(t.Context(), tc.sql); err != nil {
				t.Fatal(err)
			}
			requireGateFailures(t, r, apitest.NewHeadCommit, 71, nil)
			requireGateFailures(t, r, apitest.HeadCommit, 70, []string{"p1"})
			got, err := r.gate.ResultsAt(t.Context(), r.issue, ciEachHeadH3, r.repo, r.base, 70)
			if err != nil || !slices.Equal(got.Failing, []string{"p1"}) || got.StaleHead == nil ||
				*got.StaleHead != (mergebot.StaleHead{Stored: apitest.HeadCommit, Asked: ciEachHeadH3}) {
				t.Fatalf("#70 asked at a commit that is not its stored head: got %+v (%v), want p1 failing with the stale head %s", got, err, apitest.HeadCommit)
			}
		})
	}
}

// TestAPartWhoseEarlierClaimNamedTheIssueStaysTheIssuesUntilARead holds the gate to an explicit
// claim over the broader attribution: #70's body claimed the rig's issue at its last read, the
// broader attribution names OTHER, and an update since leaves the claim unread. #70 stays a pull
// request of the issue through both, so its own gate reads its stored head and fails p1 there,
// until a read of #70 finds a claim of OTHER: then the issue holds no head of #70, and its gate
// answers the error that leaves #70 out. Under the one applicability rule (INFRA-4843) no state of
// #70's claim changes #71's checks: w1, which applies to #71 and passed at its head, stands through
// each of them.
func TestAPartWhoseEarlierClaimNamedTheIssueStaysTheIssuesUntilARead(t *testing.T) {
	t.Parallel()
	const partBranch, wholeBranch = "legion/GATE-1-p1", "legion/GATE-1"
	var pulls gatePulls
	r := newGateRigServing(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes.\n:::\n\n"+
		":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes.\n:::\n", pulls.routes())
	other := testserver.IssueInRepository(t, r.handler, "OTHER", r.repo, "The issue the part's title mentions")
	ctx, pool := t.Context(), api.ServerDepsForTest(r.served).Store.Pool
	if _, err := pool.Exec(ctx, `delete from issue_external_links where url = 'https://github.com/acme/widgets/pull/70'`); err != nil {
		t.Fatal(err)
	}
	pulls.Set(70, "feat: change the widget", partBranch, apitest.HeadCommit, r.repo, "Make the part.\n\nDispatch: "+r.issue, time.Now().Add(-time.Hour))
	r.readClaim(t, 70)
	if _, err := pool.Exec(ctx, `update pull_request_heads set issue_key = $1 where repo = $2 and number = 70`, other.Key, r.repo); err != nil {
		t.Fatal(err)
	}
	r.Head(t, 71, wholeBranch, apitest.NewHeadCommit, nil)
	r.Head(t, 72, partBranch, ciEachHeadH3, nil)
	r.Pass(t, "p1", ciEachHeadH3)
	merged := time.Now()
	r.Head(t, 72, partBranch, ciEachHeadH3, &merged)
	r.Pass(t, "w1", apitest.NewHeadCommit)
	requireGateFailures(t, r, apitest.NewHeadCommit, 71, nil)
	requireGateFailures(t, r, apitest.HeadCommit, 70, []string{"p1"})
	if _, err := pool.Exec(ctx, `update pull_request_heads set event_at = clock_timestamp() where repo = $1 and number = 70`, r.repo); err != nil {
		t.Fatal(err)
	}
	requireGateFailures(t, r, apitest.NewHeadCommit, 71, nil)
	requireGateFailures(t, r, apitest.HeadCommit, 70, []string{"p1"})
	pulls.Set(70, "feat: change the widget", partBranch, apitest.HeadCommit, r.repo, "Make the part.\n\nDispatch: "+other.Key, time.Now().Add(time.Hour))
	r.readClaim(t, 70)
	requireGateFailures(t, r, apitest.NewHeadCommit, 71, nil)
	if got, err := r.gate.ResultsAt(ctx, r.issue, apitest.HeadCommit, r.repo, r.base, 70); err == nil || !strings.Contains(err.Error(), "acme/widgets#70") {
		t.Fatalf("a read of #70 that claims another issue must leave %s no head of #70: got %+v, %v", r.issue, got, err)
	}
}

// TestALearnedPartIsTheIssuesAndHoldsNoOtherPullRequest records a pass without a GitHub App key.
// After GitHub names the pull request that carries the pass, the gate for #71 leaves #73 unstored.
// The writer that settles missing facts learns #73 for the issue, so its own gate can use the pass.
// The same pass at #71 stands before and after the writer runs.
func TestALearnedPartIsTheIssuesAndHoldsNoOtherPullRequest(t *testing.T) {
	t.Parallel()
	const partBranch, wholeBranch = "legion/GATE-1-p1", "legion/GATE-1"
	const learned = "d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4"
	var pulls gatePulls
	r := newGateRigServing(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes.\n:::\n\n"+
		":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes.\n:::\n", pulls.routes())
	r.Head(t, 70, partBranch, apitest.HeadCommit, nil)
	r.Head(t, 71, wholeBranch, apitest.NewHeadCommit, nil)
	r.Pass(t, "p1", apitest.HeadCommit)
	merged := time.Now()
	r.Head(t, 70, partBranch, apitest.HeadCommit, &merged)
	r.Pass(t, "w1", apitest.NewHeadCommit)
	requireGateFailures(t, r, apitest.NewHeadCommit, 71, nil)
	deps := api.ServerDepsForTest(r.served)
	keyless, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: deps.Store})
	testserver.RecordStored(t, keyless, r.issue, "p1", learned)
	if learnedBefore := gateHeadIssue(t, r, 73); learnedBefore != "" {
		t.Fatalf("setup: #73 is stored before GitHub names it, for %q", learnedBefore)
	}
	pulls.Set(73, r.issue+": the second part", partBranch, learned, r.repo, "", time.Now())
	pulls.Carry(learned, 73)
	requireGateFailures(t, r, apitest.NewHeadCommit, 71, nil)
	if issue := gateHeadIssue(t, r, 73); issue != "" {
		t.Fatalf("the gate of #71 stored #73 for %q, want it left unstored", issue)
	}
	if _, err := api.NewResultsFacts(*deps).Settle(t.Context(), r.issue,
		delivery.SettlePolicy{FailedBy: t.Name(), Writer: "test"}, delivery.NewReadCap(0)); err != nil {
		t.Fatalf("settle the facts the results of %s rest on: %v", r.issue, err)
	}
	if issue := gateHeadIssue(t, r, 73); issue != r.issue {
		t.Fatalf("the writer stored #73 for %q, want it learned for %s", issue, r.issue)
	}
	requireGateFailures(t, r, learned, 73, nil)
	requireGateFailures(t, r, apitest.NewHeadCommit, 71, nil)
}

func gateHeadIssue(t *testing.T, r gateRig, number int) string {
	t.Helper()
	var issue string
	if err := api.ServerDepsForTest(r.served).Store.Pool.QueryRow(t.Context(), `
		select coalesce(max(issue_key), '') from pull_request_heads
		where repo = $1 and number = $2 and state = 'open'`, r.repo, number).Scan(&issue); err != nil {
		t.Fatal(err)
	}
	return issue
}

// TestTheGateKeepsAForkOffTheTargetsBranches holds a fork's pull request off the branches of the
// repository it targets. #70's body claims the rig's issue from a branch named as the issue's part
// branch p1. From a branch of acme/widgets, #70 is on p1's branch, so its own gate requires p1; from
// a fork, linked or not, its branch is not acme/widgets' branch, so its own gate requires w1, the
// check of the branches no check names, and the fork's own gate takes its claim: a pass of the
// check it requires at its head lets it in. Under the one applicability rule (INFRA-4843) #70 holds
// no check of #71 from any of them: w1 stands at #71, and an unlinked fork's claim going unread
// changes nothing there.
func TestTheGateKeepsAForkOffTheTargetsBranches(t *testing.T) {
	t.Parallel()
	const partBranch, wholeBranch = "legion/GATE-1-p1", "legion/GATE-1"
	for _, tc := range []struct {
		name           string
		headRepo       string
		linked, branch bool
	}{
		{name: "a branch of the repository", headRepo: "acme/widgets", branch: true},
		{name: "an unlinked fork", headRepo: "fork/widgets"},
		{name: "a linked fork", headRepo: "fork/widgets", linked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var pulls gatePulls
			r := newGateRigServing(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes.\n:::\n\n"+
				":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes.\n:::\n", pulls.routes())
			ctx, pool := t.Context(), api.ServerDepsForTest(r.served).Store.Pool
			if !tc.linked {
				if _, err := pool.Exec(ctx, `delete from issue_external_links where url = 'https://github.com/acme/widgets/pull/70'`); err != nil {
					t.Fatal(err)
				}
			}
			pulls.Set(70, "feat: change the widget", partBranch, apitest.HeadCommit, tc.headRepo, "Make the part.\n\nDispatch: "+r.issue, time.Now().Add(-time.Hour))
			r.readClaim(t, 70)
			r.Head(t, 71, wholeBranch, apitest.NewHeadCommit, nil)
			r.Head(t, 72, partBranch, ciEachHeadH3, nil)
			r.Pass(t, "p1", ciEachHeadH3)
			merged := time.Now()
			r.Head(t, 72, partBranch, ciEachHeadH3, &merged)
			r.Pass(t, "w1", apitest.NewHeadCommit)
			requireGateFailures(t, r, apitest.NewHeadCommit, 71, nil)
			own := "w1"
			if tc.branch {
				own = "p1"
			}
			requireGateFailures(t, r, apitest.HeadCommit, 70, []string{own})
			r.Pass(t, own, apitest.HeadCommit)
			recordAssigneeGateAcceptanceOf(t, r, 70, apitest.HeadCommit)
			if results, ready := r.readinessAt(t, apitest.HeadCommit, 70); !ready.Ready || len(results.Failing) != 0 {
				t.Fatalf("#70's own gate from %s did not take its claim: results=%+v readiness=%+v", tc.headRepo, results, ready)
			}
			requireGateFailures(t, r, apitest.NewHeadCommit, 71, nil)
			if tc.linked {
				r.Head(t, 70, partBranch, apitest.HeadCommit, &merged)
				requireGateFailures(t, r, apitest.HeadCommit, 70, []string{"w1"})
			}
			if tc.linked || tc.branch {
				return
			}
			acceptancePlan(t, r, []string{"implementer"}, 1)
			recordGateDaemonRun(t, r, 71, 2, workflowstore.RoleAcceptance, workflowstore.ResultPassed, apitest.NewHeadCommit, apitest.At(15))
			if _, err := pool.Exec(ctx, `update pull_request_heads set event_at = clock_timestamp() where repo = $1 and number = 70`, r.repo); err != nil {
				t.Fatal(err)
			}
			if results, ready := r.readinessAt(t, apitest.NewHeadCommit, 71); !ready.Ready || len(results.Failing) != 0 {
				t.Fatalf("an unread unlinked fork changed #71's checks: results=%+v readiness=%+v", results, ready)
			}
		})
	}
}

func TestTheResultsReadTakesALinkedHeadAsTheIssues(t *testing.T) {
	t.Parallel()
	const linked, linkedHead = "acme/gadgets", "e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5"
	r := newGateRig(t, gateBranchCheck, linked)
	r.headIn(t, linked, 7, gateBranch, linkedHead, nil)
	if _, err := api.ServerDepsForTest(r.served).Store.Pool.Exec(t.Context(), `
		update pull_request_heads set issue_key = null, attribution_source = 'none', attribution_complete = false
		where repo = $1 and number = 7`, linked); err != nil {
		t.Fatal(err)
	}
	r.Pass(t, "k1", linkedHead)
	if stands := apitest.CheckOf(t, apitest.ReadResults(t, r.handler, r.issue), "k1").PassStands; stands.Answer != model.PassStandsYes {
		t.Fatalf("GET's read answers k1 %+v; want its pass at %s#7's head to stand", stands, linked)
	}
}

// TestTheGateAnswersBranchlessCIForTheExplicitBodyClaimInLegacyMode: #70's branch names another issue and no
// link names it, so only its body claims the rig's issue (merge_bot_pull_request_claims). The gate
// takes #70's head from that claim, reads c1's passing go-checks run from the listener's record at
// that head, lists no check run, and lets the pull request in.
func TestTheGateAnswersBranchlessCIForTheExplicitBodyClaimInLegacyMode(t *testing.T) {
	t.Parallel()
	r := newLegacyGateRig(t, ciEachHeadVerification)
	other := testserver.IssueInRepository(t, r.handler, "OTHER", r.repo, "The issue named by the branch")
	ctx, pool := t.Context(), api.ServerDepsForTest(r.served).Store.Pool
	const url = "https://github.com/acme/widgets/pull/70"
	if _, err := pool.Exec(ctx, `delete from issue_external_links where issue_key = $1 and url = $2`, r.issue, url); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update pull_request_heads set issue_key = $1, head_ref = $2, checked_at = now() where repo = $3 and number = 70`,
		other.Key, "legion/"+other.Key, r.repo); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
		select repo, number, head_sha, event_at, $2, true
		from pull_request_heads where repo = $1 and number = 70`, r.repo, r.issue); err != nil {
		t.Fatal(err)
	}
	r.legacy.Set(r.repo, apitest.HeadCommit, apitest.CompletedRun(81, "go-checks", "success"))
	r.legacy.Deliver(t, r.repo, 70, apitest.HeadCommit)
	recordAssigneeGateAcceptanceOf(t, r, 70, apitest.HeadCommit)
	results, ready := r.readinessAt(t, apitest.HeadCommit, 70)
	if !results.Read || len(results.Failing) != 0 || !ready.Ready {
		t.Fatalf("the passing branchless check of the body claim did not stand: results=%+v readiness=%+v", results, ready)
	}
	if got := r.legacy.Requests(r.repo, apitest.HeadCommit); got != 0 {
		t.Fatalf("the gate listed GitHub's check runs at %s %d times; want the record's run alone", apitest.HeadCommit, got)
	}
}
