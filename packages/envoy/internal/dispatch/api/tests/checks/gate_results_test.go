//go:build testhooks

package checks_test

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	gateCheck               = ":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\nThe gate answers at the pull request's head.\n:::\n"
	gateCheckReworded       = ":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\nThe gate answers at the pull request's current head alone.\n:::\n"
	gateBranch              = "legion/GATE-1-p1"
	gateBranchCheck         = ":::check{#k1 surface=\"cli\" run=\"go test ./...\" branches=\"" + gateBranch + "\"}\nThe gate answers at the pull request's head.\n:::\n"
	gateBranchCheckReworded = ":::check{#k1 surface=\"cli\" run=\"go test ./...\" branches=\"" + gateBranch + "\"}\nThe gate answers at the pull request's current head alone.\n:::\n"
	gateBranchCICheck       = ":::check{#c1 negative_control=\"A build whose server does not build.\" ci_check=\"go-checks\" branches=\"" + gateBranch + "\"}\n" +
		"The server builds at the head.\n:::\n"
)

const (
	gateCIJobCheck = ":::check{#k1 negative_control=\"A build whose server does not build.\" ci_check=\"go-checks\"}\nThe server builds at the head.\n:::\n"
	gateCIOKCheck  = ":::check{#k1 negative_control=\"A build whose server does not build.\" ci_check=\"ci-ok\"}\nThe server builds at the head.\n:::\n"
)

type gateRig struct {
	handler    http.Handler
	served     *api.ServerForTest
	gate       *apidelivery.GateReader
	github     *ciEachHeadGitHub
	legacy     *legacyEachHeadGitHub
	issue      string
	repo, base string
	requests   *gateGitHubRequests
}

func (r gateRig) gitHubRequests() []string {
	if r.requests != nil {
		r.requests.mu.Lock()
		defer r.requests.mu.Unlock()
		return slices.Clone(r.requests.all)
	}
	var all []string
	for _, request := range r.github.counter.Requests() {
		all = append(all, request.Method+" "+request.Path)
	}
	return all
}

func newGateRig(t *testing.T, verification string, more ...string) gateRig {
	t.Helper()
	return newGateRigServing(t, verification, nil, more...)
}

func newGateRigServing(t *testing.T, verification string, routes []apitest.GitHubRoute, more ...string) gateRig {
	t.Helper()
	github := newCIEachHeadGitHub()
	repos := map[string]bool{"acme/widgets": true}
	for _, repo := range more {
		repos[repo] = true
	}
	options, counter := testserver.ResultsGitHubCountedOptions(t, repos, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, routes...)
	github.record, github.counter = apitest.NewCIRecordRig(t), counter
	options.CiRecord = github.record
	options.BrowserPeers = true
	handler, _, _, served := testserver.NewRegisteredTestServer(t, options)
	testserver.ProbeGitHubOf(t, served, "acme/widgets")
	issue := testserver.IssueInRepository(t, handler, "GATE", "acme/widgets", "The gate's answer at a head")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", verification)
	r := gateRig{handler: handler, served: served, gate: apidelivery.NewGateReader((*api.ServerDepsForTest(served)), nil), github: github, issue: issue.Key, repo: "acme/widgets"}
	r.Head(t, 70, "legion/work", apitest.HeadCommit, nil)
	return r
}

func (r gateRig) Pass(t *testing.T, check, commit string) string {
	t.Helper()
	response := testserver.RecordResult(t, r.handler, r.issue, apitest.ResultBody(check, "pass", commit, nil))
	if response.Code != http.StatusCreated {
		t.Fatalf("record a pass of %s at %s: status=%d body=%s", check, commit, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID
}

func (r gateRig) fail(t *testing.T, check, commit string) {
	t.Helper()
	if response := testserver.RecordResult(t, r.handler, r.issue, apitest.ResultBody(check, "fail", commit, map[string]any{"failed": 1})); response.Code != http.StatusCreated {
		t.Fatalf("record a fail of %s at %s: status=%d body=%s", check, commit, response.Code, response.Body.String())
	}
}

func (r gateRig) push(t *testing.T, number int, branch, before, commit string) {
	t.Helper()
	now := time.Now()
	head := delivery.PullRequestHead{Repo: r.repo, Number: number, HeadRef: branch, HeadSHA: commit, BaseRef: "main", Before: before, EventAt: &now,
		IssueKey: &r.issue, AttributionSource: "title", AttributionComplete: true, State: "open",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", r.repo, number), CheckedAt: &now}
	if err := delivery.UpsertPullRequestHead(t.Context(), api.ServerDepsForTest(r.served).Store.Pool, nil, head); err != nil {
		t.Fatalf("push %s#%d from %s to %s: %v", r.repo, number, before, commit, err)
	}
}

func (r gateRig) holdCIOKCheck(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	artifact, held, err := api.ServerVerificationDocumentForTest(r.served, ctx, api.ServerDepsForTest(r.served).Store.Pool, r.issue, "")
	if err != nil || !held {
		t.Fatalf("read the Verification document of %s: held=%t, %v", r.issue, held, err)
	}
	tag, err := api.ServerDepsForTest(r.served).Store.Pool.Exec(ctx, `
		update artifact_versions set markdown = replace(markdown, 'ci_check="go-checks"', 'ci_check="ci-ok"'), created_at = $2
		where artifact_id = $1 and markdown like '%ci_check="go-checks"%'`, artifact.ID, contracts.CIOKEvidenceEnd.Add(-24*time.Hour))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("give the uploaded version k1's ci-ok and date it before ci-ok's evidence ends: %d rows, %v; want 1", tag.RowsAffected(), err)
	}
	documents := testserver.RoutedDocuments(t, r.served)
	apitest.WriteBrowserDocument(t, documents, artifact.ID, gateCIOKCheck)
	apitest.SettleIssue(t, documents, r.issue)
	checks, err := checkkit.LiveCheckBlocksForTest(ctx, api.ServerDepsForTest(r.served).Store.Pool, api.ServerDepsForTest(r.served).Docs, artifact.ID, nil)
	if err != nil || len(checks) != 1 || checks[0].CICheck != mergebot.CIOKCheck {
		t.Fatalf("the settled Verification document of %s holds %+v (%v); want k1 naming %s", r.issue, checks, err, mergebot.CIOKCheck)
	}
}

func (r gateRig) Head(t *testing.T, number int, branch, commit string, mergedAt *time.Time) {
	t.Helper()
	r.headIn(t, r.repo, number, branch, commit, mergedAt)
}

func (r gateRig) headIn(t *testing.T, repo string, number int, branch, commit string, mergedAt *time.Time) {
	t.Helper()
	now := time.Now()
	head := delivery.PullRequestHead{Repo: repo, Number: number, HeadRef: branch, HeadSHA: commit, BaseRef: "main",
		IssueKey: &r.issue, AttributionSource: "title", AttributionComplete: true, State: "open",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), CheckedAt: &now}
	if mergedAt != nil {
		head.State, head.MergedAt = "merged", mergedAt
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), api.ServerDepsForTest(r.served).Store.Pool, nil, head); err != nil {
		t.Fatalf("store the head of %s#%d: %v", repo, number, err)
	}
	if _, err := api.ServerDepsForTest(r.served).Store.Pool.Exec(t.Context(), `
		insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url') on conflict do nothing
	`, r.issue, head.URL); err != nil {
		t.Fatalf("link the head of %s#%d: %v", repo, number, err)
	}
}

func (r gateRig) readinessAt(t *testing.T, head string, number int) (mergebot.IssueResults, mergebot.Readiness) {
	t.Helper()
	results, err := r.gate.ResultsAt(t.Context(), r.issue, head, r.repo, r.base, number)
	if err != nil {
		t.Fatalf("the gate's answer of %s at %s: %v", r.issue, head, err)
	}
	return results, botReadiness(r.issue, head, number, results)
}

func botReadiness(issue, head string, number int, results mergebot.IssueResults) mergebot.Readiness {
	pr := gatePullRequest(issue, head, number)
	return mergebot.Ready(pr, mergewindow.Admission{Number: number, Head: head, Kind: mergewindow.Free}, results, "main", "base", 0)
}

func gatePullRequest(issue, head string, number int) mergewindow.PullRequest {
	priority := 1
	own := deliveryrank.Base{Issue: issue, Project: "GATE", Board: "a"}
	pr := mergewindow.PullRequest{Number: number, Head: head, FactsHead: head, ChecksHead: head, HeadRef: "b70", BaseRef: "main",
		Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: issue,
			Project: "GATE", Priority: &priority, BoardRank: "a", Ranked: deliveryrank.Ranked{Own: own, Effective: own}}}
	mergewindowtest.SetGitHubInputs(&pr, "base")
	return pr
}

// TestTheGateAnswerAtAHead reads the gate's answer at a pull request's head and the bot's
// readiness from it (readinessAt). A check that names a branch passes only where a pass of it
// stands at the head: a pass at an older head, a retracted pass and a pass whose check's words
// moved leave the pull request out, and a check CI proves passes on its run at the head. While no
// check of the issue names branches, a check that names no branch and whose answer at the head is
// no result, with no CI side or a CI run absent there, keeps the pull request out of no group (the
// owner's interim, dispatch://INFRA-7964/ask/391ff4e2-f5a7-436a-9c24-4e4908ffad5d), and the gate
// still fails it. With DISPATCH_FORWARD_MERGE_MANUAL_RESULTS on, that interim ends for a check
// that CI does not run: such a check with no result at the head leaves the pull request out, while
// a CI check whose ci-ok run at the head proves no check keeps out none, as with the setting off.
// A fail of such a check at the head, a pass and a fail of it there, a run of it
// there that has not finished, a head whose CI record the gate cannot decide (record_undecided), a
// name with no run in the head's whole record (absent, but no ci-ok run that proves nothing), a
// head the gate reads no run at (not_derived_at, after a push; no_head, an issue with no pull
// request head) and a read of it there that failed still leave the pull request out, as does a fail of
// another check beside it, and so does no result once a check of the issue names branches: at the
// issue's own head, after the one pull request on that check's branch merged. A fail at a head that
// a push replaced, the check's newest result there, keeps the pull request out too, also beside a
// newer pass at another pull request's head and where another pull request still holds that
// commit; a fail at another pull request's head, current or replaced by a push, does not.
// The results route at the head answers no pass of each check the gate fails.
func TestTheGateAnswerAtAHead(t *testing.T) {
	t.Parallel()
	ready, resultsNotPassed := mergebot.Readiness{Ready: true}, mergebot.Readiness{Reason: mergebot.LeftOutIssueResultsNotPassed}
	checksNotRead := mergebot.Readiness{Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactChecks}
	for _, row := range []struct {
		name, verification, head string
		number                   int
		manualResults            bool
		arrange                  func(t *testing.T, r gateRig)
		want                     mergebot.Readiness
		failing                  []string
		errorNames               string
		stale                    *mergebot.StaleHead
	}{
		{name: "a pass at the current head", verification: gateCheck, head: apitest.HeadCommit, want: ready,
			arrange: func(t *testing.T, r gateRig) { r.Pass(t, "k1", apitest.HeadCommit) }},
		{name: "a pass at an older head", verification: gateBranchCheck, head: apitest.NewHeadCommit, want: resultsNotPassed, failing: []string{"k1"},
			arrange: func(t *testing.T, r gateRig) {
				r.Head(t, 70, gateBranch, apitest.HeadCommit, nil)
				r.Pass(t, "k1", apitest.HeadCommit)
				apitest.WriteHead(t, api.ServerDepsForTest(r.served).Store, "acme/widgets", 70, apitest.NewHeadCommit, "open", r.issue)
			}},
		{name: "a retracted pass", verification: gateBranchCheck, head: apitest.HeadCommit, want: resultsNotPassed, failing: []string{"k1"},
			arrange: func(t *testing.T, r gateRig) {
				r.Head(t, 70, gateBranch, apitest.HeadCommit, nil)
				id := r.Pass(t, "k1", apitest.HeadCommit)
				if response := apitest.RetractAsPerson(t, r.handler, id, "The run was against the wrong branch."); response.Code != http.StatusCreated {
					t.Fatalf("retract %s: status=%d body=%s", id, response.Code, response.Body.String())
				}
			}},
		{name: "a pass whose check words moved", verification: gateBranchCheck, head: apitest.HeadCommit, want: resultsNotPassed, failing: []string{"k1"},
			arrange: func(t *testing.T, r gateRig) {
				r.Head(t, 70, gateBranch, apitest.HeadCommit, nil)
				r.Pass(t, "k1", apitest.HeadCommit)
				apitest.UploadDocument(t, r.handler, "/api/v1/issues/"+r.issue, "verification.md", gateBranchCheckReworded)
			}},
		{name: "a check CI proves, whose run passed at the head", verification: gateBranchCICheck, head: apitest.HeadCommit, want: ready,
			arrange: func(t *testing.T, r gateRig) {
				r.Head(t, 70, gateBranch, apitest.HeadCommit, nil)
				r.github.Deliver(t, "acme/widgets", apitest.HeadCommit, apitest.CompletedRun(81, "go-checks", "success"))
			}},
		{name: "a check whose ci_check names ci-ok, whose ci-ok run at the head proves no check", verification: gateCIJobCheck, head: apitest.HeadCommit,
			want: ready, failing: []string{"k1"},
			arrange: func(t *testing.T, r gateRig) {
				r.holdCIOKCheck(t)
				r.github.Deliver(t, "acme/widgets", apitest.HeadCommit,
					ciOKRunStarted(83, mergebot.CIOKCheck, "success", contracts.CIOKEvidenceEnd.Add(time.Hour)))
			}},
		{name: "a check whose ci_check names ci-ok, with no ci-ok run at the head", verification: gateCIJobCheck, head: apitest.HeadCommit,
			want: resultsNotPassed, failing: []string{"k1"},
			arrange: func(t *testing.T, r gateRig) {
				r.holdCIOKCheck(t)
				r.github.Deliver(t, "acme/widgets", apitest.HeadCommit, apitest.CompletedRun(84, "go-checks", "success"))
			}},
		{name: "a check that names no branch, with no result at the head", verification: gateCheck, head: apitest.HeadCommit,
			want: ready, failing: []string{"k1"}, arrange: func(*testing.T, gateRig) {}},
		{name: "a check that names no branch, with no result at the head, with DISPATCH_FORWARD_MERGE_MANUAL_RESULTS on", verification: gateCheck,
			head: apitest.HeadCommit, manualResults: true, want: resultsNotPassed, failing: []string{"k1"}, arrange: func(*testing.T, gateRig) {}},
		{name: "a check whose ci_check names ci-ok, whose ci-ok run at the head proves no check, with DISPATCH_FORWARD_MERGE_MANUAL_RESULTS on",
			verification: gateCIJobCheck, head: apitest.HeadCommit, manualResults: true, want: ready, failing: []string{"k1"},
			arrange: func(t *testing.T, r gateRig) {
				r.holdCIOKCheck(t)
				r.github.Deliver(t, "acme/widgets", apitest.HeadCommit,
					ciOKRunStarted(83, mergebot.CIOKCheck, "success", contracts.CIOKEvidenceEnd.Add(time.Hour)))
			}},
		{name: "a check that names no branch, whose result at the head is a fail", verification: gateCheck, head: apitest.HeadCommit,
			want: resultsNotPassed, failing: []string{"k1"},
			arrange: func(t *testing.T, r gateRig) {
				if response := testserver.RecordResult(t, r.handler, r.issue, apitest.ResultBody("k1", "fail", apitest.HeadCommit, map[string]any{"failed": 1})); response.Code != http.StatusCreated {
					t.Fatalf("record a fail of k1 at %s: status=%d body=%s", apitest.HeadCommit, response.Code, response.Body.String())
				}
			}},
		{name: "a check that names no branch, with a pass and a fail at the head", verification: gateCheck, head: apitest.HeadCommit,
			want: resultsNotPassed, failing: []string{"k1"},
			arrange: func(t *testing.T, r gateRig) {
				r.Pass(t, "k1", apitest.HeadCommit)
				if response := testserver.RecordResult(t, r.handler, r.issue, apitest.ResultBody("k1", "fail", apitest.HeadCommit, map[string]any{"failed": 1})); response.Code != http.StatusCreated {
					t.Fatalf("record a fail of k1 at %s: status=%d body=%s", apitest.HeadCommit, response.Code, response.Body.String())
				}
			}},
		{name: "a check that names no branch, with no result at the head, whose newest result is a fail at a head a push replaced", verification: gateCheck,
			head: apitest.NewHeadCommit, want: resultsNotPassed, failing: []string{"k1"},
			arrange: func(t *testing.T, r gateRig) {
				r.fail(t, "k1", apitest.HeadCommit)
				r.push(t, 70, "legion/work", apitest.HeadCommit, apitest.NewHeadCommit)
			}},
		{name: "a check that names no branch, with no result at the head, whose fail at a head a push replaced is older than a pass at another pull request's head", verification: gateCheck,
			head: apitest.NewHeadCommit, want: resultsNotPassed, failing: []string{"k1"},
			arrange: func(t *testing.T, r gateRig) {
				r.fail(t, "k1", apitest.HeadCommit)
				r.push(t, 70, "legion/work", apitest.HeadCommit, apitest.NewHeadCommit)
				r.Head(t, 71, "legion/other", ciEachHeadH3, nil)
				r.Pass(t, "k1", ciEachHeadH3)
			}},
		{name: "a check that names no branch, with no result at the head, whose newest result is a fail at a head a push replaced that another pull request still holds", verification: gateCheck,
			head: apitest.NewHeadCommit, want: resultsNotPassed, failing: []string{"k1"},
			arrange: func(t *testing.T, r gateRig) {
				r.Head(t, 71, "legion/other", apitest.HeadCommit, nil)
				r.fail(t, "k1", apitest.HeadCommit)
				r.push(t, 70, "legion/work", apitest.HeadCommit, apitest.NewHeadCommit)
			}},
		{name: "a check that names no branch, with no result at the head, whose only fail is at another pull request's head", verification: gateCheck,
			head: apitest.HeadCommit, want: ready, failing: []string{"k1"},
			arrange: func(t *testing.T, r gateRig) {
				r.Head(t, 71, "legion/other", ciEachHeadH3, nil)
				r.fail(t, "k1", ciEachHeadH3)
			}},
		{name: "a check that names no branch, with no result at the head, whose only fail is at a head a push replaced on another pull request", verification: gateCheck,
			head: apitest.HeadCommit, want: ready, failing: []string{"k1"},
			arrange: func(t *testing.T, r gateRig) {
				r.Head(t, 71, "legion/other", ciEachHeadH3, nil)
				r.fail(t, "k1", ciEachHeadH3)
				r.push(t, 71, "legion/other", ciEachHeadH3, apitest.NewHeadCommit)
			}},
		{name: "a check that names no branch with no result at the head, beside one whose result there is a fail", head: apitest.HeadCommit,
			verification: gateCheck + "\n:::check{#k2 surface=\"cli\" run=\"go test ./...\"}\nThe gate fails at the pull request's head.\n:::\n",
			want:         resultsNotPassed, failing: []string{"k1", "k2"},
			arrange: func(t *testing.T, r gateRig) {
				if response := testserver.RecordResult(t, r.handler, r.issue, apitest.ResultBody("k2", "fail", apitest.HeadCommit, map[string]any{"failed": 1})); response.Code != http.StatusCreated {
					t.Fatalf("record a fail of k2 at %s: status=%d body=%s", apitest.HeadCommit, response.Code, response.Body.String())
				}
			}},
		{name: "a check CI proves that names no branch, whose run at the head has not finished", verification: ciEachHeadVerification, head: apitest.HeadCommit,
			want: resultsNotPassed, failing: []string{"c1"},
			arrange: func(t *testing.T, r gateRig) {
				r.github.Deliver(t, "acme/widgets", apitest.HeadCommit, apitest.PendingRun(81, "go-checks", "in_progress"))
			}},
		{name: "a check CI proves that names no branch, whose name has no run in the head's whole record", verification: ciEachHeadVerification, head: apitest.HeadCommit,
			want: resultsNotPassed, failing: []string{"c1"},
			arrange: func(t *testing.T, r gateRig) {
				r.github.Deliver(t, "acme/widgets", apitest.HeadCommit, apitest.CompletedRun(82, "lint", "success"))
			}},
		{name: "a check CI proves that names no branch, at a head whose CI record the gate cannot decide", verification: ciEachHeadVerification, head: apitest.HeadCommit,
			want: checksNotRead, failing: []string{"c1"}, arrange: func(*testing.T, gateRig) {}},
		{name: "a check CI proves that names no branch, at a head the gate reads no run at, after a push", verification: ciEachHeadVerification, head: apitest.HeadCommit,
			want: resultsNotPassed, failing: []string{"c1"}, stale: &mergebot.StaleHead{Stored: apitest.NewHeadCommit, Asked: apitest.HeadCommit},
			arrange: func(t *testing.T, r gateRig) {
				apitest.WriteHead(t, api.ServerDepsForTest(r.served).Store, "acme/widgets", 70, apitest.NewHeadCommit, "open", r.issue)
			}},
		{name: "a check that names no branch, with no result at a head that is not the pull request's stored open head", verification: gateCheck, head: apitest.HeadCommit,
			want: resultsNotPassed, failing: []string{"k1"}, stale: &mergebot.StaleHead{Stored: apitest.NewHeadCommit, Asked: apitest.HeadCommit},
			arrange: func(t *testing.T, r gateRig) {
				apitest.WriteHead(t, api.ServerDepsForTest(r.served).Store, "acme/widgets", 70, apitest.NewHeadCommit, "open", r.issue)
			}},
		{name: "a check CI proves that names no branch, of an issue the gate reads no head of", verification: ciEachHeadVerification, head: apitest.HeadCommit,
			errorNames: "acme/widgets#70",
			arrange: func(t *testing.T, r gateRig) {
				apitest.WriteHead(t, api.ServerDepsForTest(r.served).Store, "acme/widgets", 70, apitest.HeadCommit, "open", "")
				if _, err := api.ServerDepsForTest(r.served).Store.Pool.Exec(t.Context(), `delete from issue_external_links where issue_key = $1 and url = 'https://github.com/acme/widgets/pull/70'`, r.issue); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "a check that names no branch, with no result at the issue's own head, after the part on a branch check's branch merged",
			verification: gateBranchCheck + "\n:::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes at its head.\n:::\n",
			head:         apitest.NewHeadCommit, number: 71, want: resultsNotPassed, failing: []string{"w1"},
			arrange: func(t *testing.T, r gateRig) {
				merged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
				r.Head(t, 70, gateBranch, apitest.HeadCommit, &merged)
				r.Head(t, 71, "legion/GATE-1", apitest.NewHeadCommit, nil)
				r.Pass(t, "k1", apitest.HeadCommit)
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newGateRig(t, row.verification)
			if row.manualResults {
				deps := *api.ServerDepsForTest(r.served)
				deps.ForwardMergeManualResults = true
				r.gate = apidelivery.NewGateReader(deps, nil)
			}
			row.arrange(t, r)
			number := cmp.Or(row.number, 70)
			if row.errorNames != "" {
				if _, err := r.gate.ResultsAt(t.Context(), r.issue, row.head, r.repo, r.base, number); err == nil || !strings.Contains(err.Error(), row.errorNames) {
					t.Fatalf("at #%d's head %s the gate answers error %v; want an error naming %s", number, row.head, err, row.errorNames)
				}
				return
			}
			acceptancePlan(t, r, []string{"implementer"}, 1)
			recordGateDaemonRun(t, r, number, 2, workflowstore.RoleAcceptance, workflowstore.ResultPassed, row.head, apitest.At(15))
			results, readiness := r.readinessAt(t, row.head, number)
			if readiness != row.want || !results.Read || !slices.Equal(results.Failing, row.failing) {
				t.Fatalf("at #%d's head %s the gate answers %+v and the bot reads %+v; want the results read, failing %v, and %+v",
					number, row.head, results, readiness, row.failing, row.want)
			}
			if (results.StaleHead == nil) != (row.stale == nil) || results.StaleHead != nil && *results.StaleHead != *row.stale {
				t.Errorf("at #%d's head %s the gate names the stale head %+v; want %+v", number, row.head, results.StaleHead, row.stale)
			}
			read := readResultsAt(t, r.handler, r.issue, row.head)
			for _, check := range row.failing {
				if stands := apitest.CheckOf(t, read, check).PassStands; stands.Answer == model.PassStandsYes {
					t.Errorf("the results route at %s answers %s %+v; want no pass of it, as the gate fails it", row.head, check, stands)
				}
			}
		})
	}
	t.Run("a check that names no branch, whose read at the head failed", func(t *testing.T) {
		t.Parallel()
		check := displaymodel.CheckBlock{BlockID: "k1", When: docs.CheckWhenBeforeMerge,
			PassStands: displaymodel.CheckPassStands{Answer: model.PassStandsUnknown, Reason: model.PassStandsReasonReadFailed}}
		applicable := checkapply.ChecksForPR(checkapply.DocOf(checkkit.CheckapplyChecksForTest([]displaymodel.CheckBlock{check})), "acme/widgets", "legion/GATE-1")
		results, _ := apidelivery.GateResultsOfForTest([]displaymodel.CheckBlock{check}, applicable, true, nil, "acme/widgets")
		want := mergebot.Readiness{Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactIssueResults}
		if readiness := botReadiness("GATE-1", apitest.HeadCommit, 70, results); readiness != want || results.Read || !slices.Equal(results.Failing, []string{"k1"}) {
			t.Fatalf("the gate answers %+v and the bot reads %+v; want k1 failing, the results not read, and %+v", results, readiness, want)
		}
	})
	t.Run("a check CI proves that names no branch, whose run at the head is absent", func(t *testing.T) {
		t.Parallel()
		check := displaymodel.CheckBlock{BlockID: "c1", When: docs.CheckWhenBeforeMerge, CICheck: mergebot.CIOKCheck,
			CI:         &model.CheckCI{Run: mergebot.CIOKCheck, State: model.CIStateNoResult, Case: checkkit.CiCaseAbsentForTest, Commit: apitest.HeadCommit, Repo: "acme/widgets"},
			PassStands: displaymodel.CheckPassStands{Answer: model.PassStandsNo, Reason: model.PassStandsReasonNoResult}}
		applicable := checkapply.ChecksForPR(checkapply.DocOf(checkkit.CheckapplyChecksForTest([]displaymodel.CheckBlock{check})), "acme/widgets", "legion/GATE-1")
		results, _ := apidelivery.GateResultsOfForTest([]displaymodel.CheckBlock{check}, applicable, true, map[string]bool{"c1": true}, "acme/widgets")
		results.AcceptanceRequired, results.AcceptancePassed = true, true
		if readiness := botReadiness("GATE-1", apitest.HeadCommit, 70, results); !readiness.Ready || !results.Read || !slices.Equal(results.Failing, []string{"c1"}) {
			t.Fatalf("the gate answers %+v and the bot reads %+v; want c1 failing, the results read, and the pull request ready", results, readiness)
		}
	})
	t.Run("a check that names no branch, with an unreadable ci_repo and no result at the stored head", func(t *testing.T) {
		t.Parallel()
		check := displaymodel.CheckBlock{BlockID: "k1", When: docs.CheckWhenBeforeMerge, CIRepo: "acme/..",
			PassStands: displaymodel.CheckPassStands{Answer: model.PassStandsNo, Reason: model.PassStandsReasonNoResult}}
		applicable := checkapply.ChecksForPR(checkapply.DocOf(checkkit.CheckapplyChecksForTest([]displaymodel.CheckBlock{check})), "acme/widgets", "legion/GATE-1")
		results, _ := apidelivery.GateResultsOfForTest([]displaymodel.CheckBlock{check}, applicable, true, nil, "acme/widgets")
		results.AcceptanceRequired, results.AcceptancePassed = true, true
		want := mergebot.Readiness{Reason: mergebot.LeftOutIssueResultsNotPassed}
		unreadable := []mergebot.UnreadableCIRepo{{Check: "k1", Value: "acme/.."}}
		if readiness := botReadiness("GATE-1", apitest.HeadCommit, 70, results); readiness != want || !results.Read ||
			!slices.Equal(results.Failing, []string{"k1"}) || len(results.NoBranchNoResult) != 0 || !slices.Equal(results.UnreadableCIRepo, unreadable) {
			t.Fatalf("the gate answers %+v and the bot reads %+v; want k1 failing and not waived, its ci_repo named %v, and %+v",
				results, readiness, unreadable, want)
		}
	})
	t.Run("a missing issue", func(t *testing.T) {
		t.Parallel()
		r := newGateRig(t, gateCheck)
		if results, err := r.gate.ResultsAt(t.Context(), "GATE-404", apitest.HeadCommit, r.repo, r.base, 70); err == nil {
			t.Fatalf("the gate's answer of an issue that does not exist is %+v; want an error", results)
		}
	})
	t.Run("uses only the selected CI source", testGateServingSwitch)
	t.Run("assignee acceptance", testAssigneeAcceptanceAtAHead)
	t.Run("owner acceptance by another project's daemon", testOtherProjectsDaemonAcceptanceAtAHead)
	t.Run("same_head_manual_result_waivers", testGateManualWaiversOnOneHead)
}

func testGateManualWaiversOnOneHead(t *testing.T) {
	t.Parallel()
	const branch = "legion/work"
	const pull = 70
	const head = apitest.NewHeadCommit
	const missing = "k1"
	const sibling = ":::check{#sibling surface=\"cli\" run=\"check-sibling\" branches=\"" + gateBranch + "\"}\nThe sibling's check passes.\n:::\n"
	newOrdinaryHead := func(t *testing.T) gateRig {
		t.Helper()
		r := newGateRig(t, gateCheck)
		r.push(t, pull, branch, apitest.HeadCommit, head)
		acceptancePlan(t, r, []string{"implementer"}, 1)
		recordGateDaemonRun(t, r, pull, 2, workflowstore.RoleAcceptance, workflowstore.ResultPassed, head, apitest.At(15))
		return r
	}
	requireWaiver := func(t *testing.T, r gateRig, allowOff bool) {
		t.Helper()
		deps := *api.ServerDepsForTest(r.served)
		for _, on := range []bool{false, true} {
			settings := deps
			settings.ForwardMergeManualResults = on
			reader := apidelivery.NewGateReader(settings, nil)
			results, err := reader.ResultsAt(t.Context(), r.issue, head, r.repo, r.base, pull)
			if err != nil || !results.Read || !results.AcceptancePassed || results.StaleHead != nil ||
				!slices.Equal(results.Failing, []string{missing}) {
				t.Fatalf("setting on=%t: gate answered %+v, %v; want only %s missing at the accepted head %s",
					on, results, err, missing, head)
			}
			wantReady := allowOff && !on
			ready := botReadiness(r.issue, head, pull, results)
			var wantWaived []string
			if wantReady {
				wantWaived = []string{missing}
			}
			if ready.Ready != wantReady || (!wantReady && ready.Reason != mergebot.LeftOutIssueResultsNotPassed) ||
				!slices.Equal(results.NoBranchNoResult, wantWaived) {
				t.Errorf("setting on=%t: readiness %+v with waivers %v; want ready=%t", on, ready, results.NoBranchNoResult, wantReady)
			}
			read := readResultsAt(t, r.handler, r.issue, head)
			if stands := apitest.CheckOf(t, read, missing).PassStands; stands.Answer != model.PassStandsNo || stands.Reason != model.PassStandsReasonNoResult {
				t.Errorf("setting on=%t: the results route answered %+v for %s; want no result at %s", on, stands, missing, head)
			}
			if stored := apitest.CountRows(t, deps.Store, `select count(*) from check_results where check_issue_key = $1 and commit_sha = $2`, r.issue, head); stored != 0 {
				t.Errorf("setting on=%t: %d results stored at %s; want zero", on, stored, head)
			}
		}
	}
	t.Run("failure_on_another_pull", func(t *testing.T) {
		r := newOrdinaryHead(t)
		r.Head(t, 72, "legion/other", apitest.StrayCommit, nil)
		r.fail(t, missing, apitest.StrayCommit)
		requireWaiver(t, r, true)
	})
	r := newOrdinaryHead(t)
	upload := func(t *testing.T, verification string) {
		t.Helper()
		apitest.UploadDocument(t, r.handler, "/api/v1/issues/"+r.issue, "verification.md", verification)
	}
	t.Run("unscoped", func(t *testing.T) {
		requireWaiver(t, r, true)
	})
	merged := apitest.At(10)
	r.Head(t, 71, gateBranch, ciEachHeadH3, &merged)
	upload(t, gateCheck+"\n"+sibling)
	r.Pass(t, "sibling", ciEachHeadH3)
	t.Run("only_sibling_scoped", func(t *testing.T) {
		requireWaiver(t, r, false)
	})
	t.Run("both_scoped", func(t *testing.T) {
		current := strings.Replace(gateCheck, `surface="cli"`, `surface="cli" branches="`+branch+`"`, 1)
		upload(t, current+"\n"+sibling)
		requireWaiver(t, r, false)
	})
	upload(t, gateCheck)
	t.Run("failure_at_this_pulls_former_head", func(t *testing.T) {
		r.fail(t, missing, apitest.HeadCommit)
		requireWaiver(t, r, false)
	})
}

func TestTheGateWaivesAnAbsentCIResultOnlyWhenEveryAbsentAnswerIsNonProvingCIOK(t *testing.T) {
	t.Parallel()
	check := displaymodel.CheckBlock{
		BlockID: "c1", When: docs.CheckWhenBeforeMerge, CICheck: mergebot.CIOKCheck,
		CI:         &model.CheckCI{Case: checkkit.CiCaseAbsentForTest},
		PassStands: displaymodel.CheckPassStands{Answer: model.PassStandsNo, Reason: model.PassStandsReasonNoResult},
	}
	for _, row := range []struct {
		answers []bool
		waived  bool
	}{
		{[]bool{true, true}, true},
		{[]bool{true, false}, false},
		{[]bool{false, true}, false},
	} {
		gate := &checkkit.CiGateForTest{}
		for _, nonProving := range row.answers {
			checkkit.CiGateNoteAbsentForTest(gate, "c1", nonProving)
		}
		results, _ := apidelivery.GateResultsOfForTest([]displaymodel.CheckBlock{check}, []string{"c1"}, true, checkkit.CiGateCiOKAbsentForTest(gate), "acme/widgets")
		if got := slices.Contains(results.NoBranchNoResult, "c1"); got != row.waived {
			t.Errorf("absent causes %v: waived=%t, want %t", row.answers, got, row.waived)
		}
	}
}

// TestTheGateWaivesNoCheckWhoseNewestResultFailed: while no check of the issue names a branch
// (the INFRA-7964 interim), a check whose read at the head answers no result keeps no pull request
// out (NoBranchNoResult). A merge of main can leave a manual check with no result at the new head
// (INFRA-4843, R41). Where the read answers no result, a check whose newest result at the pull
// request's head or at a head that a push replaced is a failure is not waived: the merge of main
// does not clear it. Newest is by insertion time (OrderTime), then by id. A retracted failure and
// one the read does not count are no result, and a result at another pull request's head decides
// nothing here: a failure there does not hold this pull request, and a newer pass there does not
// clear this pull request's failure. In each row the check stays in Failing; only the waiver
// changes. Of two such checks, only the one whose newest result failed loses the waiver, and the
// proposed list is left as it was. It fails where the gate waives every check with no result at
// the head.
func TestTheGateWaivesNoCheckWhoseNewestResultFailed(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	former, current, other := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	pullHeads := map[string]bool{former: true, current: true}
	result := func(id, verdict, commit string, minutes int) displaymodel.CheckResult {
		return displaymodel.CheckResult{ID: id, CheckBlockID: "m1", Verdict: verdict, CommitSHA: commit,
			CreatedAt: at.Add(time.Duration(minutes) * time.Minute)}
	}
	retracted := func(r displaymodel.CheckResult) displaymodel.CheckResult {
		r.Retracted = &model.CheckResultRetracted{}
		return r
	}
	notCounted := func(r displaymodel.CheckResult) displaymodel.CheckResult {
		r.NotCounted = "this read has no verified evidence for the result's repository and commit"
		return r
	}
	recordedAt := func(r displaymodel.CheckResult, minutes int) displaymodel.CheckResult {
		r.RecordedAt = at.Add(time.Duration(minutes) * time.Minute)
		return r
	}
	for _, row := range []struct {
		name    string
		results []displaymodel.CheckResult
		waived  bool
	}{
		{"no result anywhere", nil, true},
		{"newest is a failure at a former head", []displaymodel.CheckResult{result("p", "pass", former, 1), result("f", "fail", former, 2)}, false},
		{"newest is a failure at the head", []displaymodel.CheckResult{result("p", "pass", former, 1), result("f", "fail", current, 2)}, false},
		{"newest is a pass", []displaymodel.CheckResult{result("f", "fail", former, 1), result("p", "pass", former, 2)}, true},
		{"newest failure is retracted", []displaymodel.CheckResult{result("p", "pass", former, 1), retracted(result("f", "fail", former, 2))}, true},
		{"newest failure is not counted", []displaymodel.CheckResult{result("p", "pass", former, 1), notCounted(result("f", "fail", former, 2))}, true},
		{"newest failure is at another pull request's head", []displaymodel.CheckResult{result("p", "pass", former, 1), result("f", "fail", other, 2)}, true},
		{"a newer pass at another pull request's head", []displaymodel.CheckResult{result("f", "fail", former, 1), result("p", "pass", other, 2)}, false},
		{"a failure created first and recorded last", []displaymodel.CheckResult{recordedAt(result("f", "fail", former, 1), 3), result("p", "pass", former, 2)}, false},
		{"a pass created first and recorded last", []displaymodel.CheckResult{recordedAt(result("p", "pass", former, 1), 3), result("f", "fail", former, 2)}, true},
		{"at one time, the failure's id is larger", []displaymodel.CheckResult{result("id-2", "fail", former, 1), result("id-1", "pass", former, 1)}, false},
		{"at one time, the pass's id is larger", []displaymodel.CheckResult{result("id-1", "fail", former, 1), result("id-2", "pass", former, 1)}, true},
	} {
		check := displaymodel.CheckBlock{
			BlockID: "m1", When: docs.CheckWhenBeforeMerge, Results: row.results,
			PassStands: displaymodel.CheckPassStands{Answer: model.PassStandsNo, Reason: model.PassStandsReasonNoResult},
		}
		results, _ := apidelivery.GateResultsOfForTest([]displaymodel.CheckBlock{check}, []string{"m1"}, true, nil, "acme/widgets")
		if !slices.Equal(results.Failing, []string{"m1"}) || !slices.Equal(results.NoBranchNoResult, []string{"m1"}) {
			t.Fatalf("%s: failing = %v and waived = %v before the results are read, want [m1] in both", row.name, results.Failing, results.NoBranchNoResult)
		}
		waived := apidelivery.WithoutNewestFailuresForTest([]displaymodel.CheckBlock{check}, results.NoBranchNoResult, pullHeads)
		if got := slices.Contains(waived, "m1"); got != row.waived {
			t.Errorf("%s: waived=%t, want %t", row.name, got, row.waived)
		}
	}
	noResult := displaymodel.CheckPassStands{Answer: model.PassStandsNo, Reason: model.PassStandsReasonNoResult}
	two := []displaymodel.CheckBlock{
		{BlockID: "m1", When: docs.CheckWhenBeforeMerge, Results: []displaymodel.CheckResult{result("f", "fail", former, 1)}, PassStands: noResult},
		{BlockID: "m2", When: docs.CheckWhenBeforeMerge, PassStands: noResult},
	}
	results, _ := apidelivery.GateResultsOfForTest(two, []string{"m1", "m2"}, true, nil, "acme/widgets")
	waived := apidelivery.WithoutNewestFailuresForTest(two, results.NoBranchNoResult, pullHeads)
	if !slices.Equal(results.Failing, []string{"m1", "m2"}) || !slices.Equal(results.NoBranchNoResult, []string{"m1", "m2"}) || !slices.Equal(waived, []string{"m2"}) {
		t.Errorf("m1 failed at a former head and m2 holds no result: failing = %v, proposed = %v, waived = %v; want [m1 m2], [m1 m2] and [m2]",
			results.Failing, results.NoBranchNoResult, waived)
	}
}

// TestTheGateAnswerAtASHA256Head: the merge bot asks the gate (ResultsAt) at the head GitHub reports
// for an open pull request, 64 lowercase hex digits in a SHA-256 repository, and the gate answers
// it as it answers a 40-digit head: a passing check and acceptance at that head make the pull
// request ready. A head of 63 digits, or an upper-case one, is still refused before any read. It fails
// where the gate's head check takes 40 digits alone, which refuses the SHA-256 head with
// INVALID_QUERY, so the bot could never land a pull request of such a repository.
func TestTheGateAnswerAtASHA256Head(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("c7", 32)
	r := newGateRig(t, gateCheck)
	apitest.WriteHead(t, api.ServerDepsForTest(r.served).Store, "acme/widgets", 70, head, "open", r.issue)
	r.Pass(t, "k1", head)
	acceptancePlan(t, r, []string{"implementer", "acceptance:owner"}, 1)
	passOwnerAcceptance(t, r, head)
	results, readiness := r.readinessAt(t, head, 70)
	if !readiness.Ready || !results.Read || len(results.Failing) != 0 {
		t.Fatalf("at the 64-digit head %s the gate answers %+v and the bot reads %+v; want the pull request ready", head, results, readiness)
	}
	for _, refused := range []string{head[:63], strings.ToUpper(head)} {
		if got, err := r.gate.ResultsAt(t.Context(), r.issue, refused, r.repo, r.base, 70); err == nil {
			t.Errorf("the gate's answer at %q is %+v; want a refusal", refused, got)
		}
	}
}

// Branch placement is independent of whether another pull request is open.
func TestTheGateAtAHeadReadsTheChecksOfItsBranches(t *testing.T) {
	t.Parallel()
	const partBranch, wholeBranch = "legion/GATE-1-p1", "legion/GATE-1"
	r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes at its own head.\n:::\n\n"+
		":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes at its head.\n:::\n")
	r.Head(t, 70, partBranch, apitest.HeadCommit, nil)
	r.Head(t, 71, wholeBranch, apitest.NewHeadCommit, nil)
	acceptancePlan(t, r, []string{"implementer"}, 1)
	recordGateDaemonRun(t, r, 70, 2, workflowstore.RoleAcceptance, workflowstore.ResultPassed, apitest.HeadCommit, apitest.At(15))
	recordGateDaemonRun(t, r, 71, 2, workflowstore.RoleAcceptance, workflowstore.ResultPassed, apitest.NewHeadCommit, apitest.At(15))
	r.Pass(t, "p1", apitest.HeadCommit)
	r.Pass(t, "w1", apitest.NewHeadCommit)

	if results, readiness := r.readinessAt(t, apitest.HeadCommit, 70); !readiness.Ready || len(results.Failing) != 0 {
		t.Errorf("at the part's head the gate answers %+v and the bot reads %+v; want only p1 required, and passing", results, readiness)
	}
	if results, _ := r.readinessAt(t, apitest.NewHeadCommit, 71); len(results.Failing) != 0 {
		t.Errorf("at the unnamed branch's head the gate answers %+v; want w1 passing", results)
	}
	merged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	r.Head(t, 70, partBranch, apitest.HeadCommit, &merged)
	if results, readiness := r.readinessAt(t, apitest.NewHeadCommit, 71); !readiness.Ready || len(results.Failing) != 0 {
		t.Errorf("at the whole issue's head after the part merged the gate answers %+v and the bot reads %+v; want w1 passing and p1 not required", results, readiness)
	}
}

var gatePartHeads = map[int]string{70: apitest.HeadCommit, 71: apitest.NewHeadCommit, 72: ciEachHeadH3}

func newPartCIGateRig(t *testing.T) gateRig {
	t.Helper()
	const partBranch, wholeBranch, otherBranch = "legion/GATE-1-p1", "legion/GATE-1", "legion/GATE-1-other"
	r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes at its own head.\n:::\n\n"+
		":::check{#c1 negative_control=\"A build whose server does not build.\" ci_check=\"go-checks\" branches=\""+partBranch+"\"}\n"+
		"The part's server builds at its head.\n:::\n")
	r.Head(t, 70, partBranch, gatePartHeads[70], nil)
	r.Head(t, 71, wholeBranch, gatePartHeads[71], nil)
	r.Head(t, 72, otherBranch, gatePartHeads[72], nil)
	for number, head := range gatePartHeads {
		r.github.Deliver(t, r.repo, head, apitest.CompletedRun(int64(number), "go-checks", "success"))
	}
	r.Pass(t, "p1", apitest.HeadCommit)
	return r
}

const gateBranchVerification = ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\"legion/GATE-1-p1\"}\nThe part passes.\n:::\n\n" +
	":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe unnamed branch passes.\n:::\n"

func requireGateFailures(t *testing.T, r gateRig, head string, number int, want []string) {
	t.Helper()
	got, err := r.gate.ResultsAt(t.Context(), r.issue, head, r.repo, r.base, number)
	if err != nil || !got.Read || !slices.Equal(got.Failing, want) {
		t.Fatalf("#%d at %s: got %+v (%v), want read with failing %v", number, head, got, err, want)
	}
}

func TestTheGatesAnswerForAPullRequestDoesNotChangeWhenASiblingOpensOrMerges(t *testing.T) {
	// Not parallel: it compares successive changes to the same stored heads.
	r := newGateRig(t, gateBranchVerification)
	if _, err := api.ServerDepsForTest(r.served).Store.Pool.Exec(t.Context(), "delete from pull_request_heads where repo = $1 and number = $2", r.repo, 70); err != nil {
		t.Fatalf("remove initial fixture head: %v", err)
	}
	r.Head(t, 71, "legion/GATE-1", apitest.NewHeadCommit, nil)
	r.Pass(t, "w1", apitest.NewHeadCommit)
	requireGateFailures(t, r, apitest.NewHeadCommit, 71, nil)
	r.Head(t, 70, "legion/GATE-1-p1", apitest.HeadCommit, nil)
	requireGateFailures(t, r, apitest.NewHeadCommit, 71, nil)
	merged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	r.Head(t, 70, "legion/GATE-1-p1", apitest.HeadCommit, &merged)
	requireGateFailures(t, r, apitest.NewHeadCommit, 71, nil)
	r.Head(t, 72, "legion/GATE-1-other", ciEachHeadH3, nil)
	requireGateFailures(t, r, ciEachHeadH3, 72, []string{"w1"})
	requireGateFailures(t, r, apitest.NewHeadCommit, 71, nil)
}

func TestTheGateAppliesACheckThatNamesNoBranchInFull(t *testing.T) {
	// Not parallel: it compares successive results at the same stored head.
	r := newGateRig(t, gateBranchVerification)
	r.Head(t, 70, "legion/GATE-1-p1", apitest.HeadCommit, nil)
	r.Head(t, 71, "legion/GATE-1", apitest.NewHeadCommit, nil)
	requireGateFailures(t, r, apitest.HeadCommit, 70, []string{"p1"})
	requireGateFailures(t, r, apitest.NewHeadCommit, 71, []string{"w1"})
	response := testserver.RecordResult(t, r.handler, r.issue, apitest.ResultBody("w1", "fail", apitest.NewHeadCommit, map[string]any{"failed": 1}))
	if response.Code != http.StatusCreated {
		t.Fatalf("record failure: status=%d body=%s", response.Code, response.Body.String())
	}
	requireGateFailures(t, r, apitest.NewHeadCommit, 71, []string{"w1"})
}

// TestTheGateAsksGitHubNothingToPlaceItsChecks: on the part rig (newPartCIGateRig), the gate's
// answer at #70's head sends GitHub no request beyond those the read at that head sends itself,
// and none that lists check runs, pull requests or a comparison: the stored heads place its
// checks, and Dispatch's CI record answers their CI.
func TestTheGateAsksGitHubNothingToPlaceItsChecks(t *testing.T) {
	// Not parallel: it compares the request log across consecutive reads.
	r := newPartCIGateRig(t)
	before := len(r.gitHubRequests())
	body, _, err := api.ServerReadIssueChecksForTest(r.served, t.Context(), r.issue, apitest.HeadCommit, apidelivery.NewCIGateForTest(r.repo, 70))
	if err != nil {
		t.Fatalf("read at head: %v", err)
	}
	index := slices.IndexFunc(body.Checks, func(check displaymodel.CheckBlock) bool { return check.BlockID == "c1" })
	if index < 0 {
		t.Fatalf("read at #70's head returned no c1: %+v", body.Checks)
	}
	check := body.Checks[index]
	const wantResult = "ci-run:70"
	if check.CI == nil || check.CI.Commit != apitest.HeadCommit || check.CI.Result != wantResult ||
		len(check.Results) != 1 || check.Results[0].ID != wantResult || check.Results[0].Verdict != "pass" ||
		check.PassStands.Answer != model.PassStandsYes || !slices.Equal(check.PassStands.Results, []string{wantResult}) {
		t.Fatalf("c1 at #70's head: ci=%+v, results=%+v, pass_stands=%+v; want one standing pass from %s",
			check.CI, check.Results, check.PassStands, wantResult)
	}
	afterHead := r.gitHubRequests()
	got, err := r.gate.ResultsAt(t.Context(), r.issue, apitest.HeadCommit, r.repo, r.base, 70)
	if err != nil || !got.Read || len(got.Failing) != 0 {
		t.Fatalf("gate = %+v (%v), want all applicable checks passing", got, err)
	}
	afterGate := r.gitHubRequests()
	baseline := slices.Clone(afterHead[before:])
	for _, request := range afterGate[len(afterHead):] {
		index := slices.Index(baseline, request)
		if index < 0 || strings.Contains(request, "/check-runs") ||
			strings.Contains(request, "/pulls") || strings.Contains(request, "/compare/") {
			t.Errorf("gate made an additional placement request: %s; head read requests: %v", request, afterHead[before:])
			continue
		}
		baseline = append(baseline[:index], baseline[index+1:]...)
	}
	r.github.requireNoCIRead(t, "the read at #70's head and the gate's answer there")
}

func TestTheGateFailsAPullRequestDispatchHoldsNoHeadOf(t *testing.T) {
	t.Parallel()
	for _, verification := range []string{gateCheck, "# Verification\n"} {
		r := newGateRig(t, verification)
		_, err := r.gate.ResultsAt(t.Context(), r.issue, apitest.HeadCommit, r.repo, r.base, 99)
		if err == nil || !strings.Contains(err.Error(), "acme/widgets#99") {
			t.Errorf("missing #99: error %v, want an error naming acme/widgets#99", err)
		}
	}
}

func TestTheGateUsesTheRequestedRepositoryWhenParentAndForkShareAPullRequestNumber(t *testing.T) {
	t.Parallel()
	const parent = "acme-upstream/widgets"
	const number = 70
	var pulls gatePulls
	r := newGateRigServing(t, "# Verification\n", pulls.routes())
	ctx, pool := t.Context(), api.ServerDepsForTest(r.served).Store.Pool
	branch := "legion/" + r.issue
	if _, err := pool.Exec(ctx, `delete from issue_external_links where issue_key = $1`, r.issue); err != nil {
		t.Fatal(err)
	}
	pulls.Set(number, "feat: change the widget", branch, apitest.HeadCommit, r.repo, "Dispatch: "+r.issue, time.Now().Add(-time.Hour))
	r.readClaim(t, number)
	claimed, err := delivery.MergeBotClaimedHeads(ctx, pool, r.repo, r.issue, number, nil)
	if err != nil || len(claimed) != 1 || claimed[0].HeadRef != branch || claimed[0].HeadSHA != apitest.HeadCommit {
		t.Fatalf("the fork's explicit claim = %+v (%v), want an open head on %s at %s", claimed, err, branch, apitest.HeadCommit)
	}
	recordAssigneeGateAcceptanceOf(t, r, number, apitest.HeadCommit)
	requireRefusal := func(when string) {
		t.Helper()
		got, err := r.gate.ResultsAt(ctx, r.issue, apitest.HeadCommit, r.repo, r.base, number)
		if err != nil || !got.Read || !got.AcceptanceRequired || got.AcceptancePassed {
			t.Errorf("%s: gate for %s#%d on %s = %+v (%v), want the assignee acceptance refused", when, r.repo, number, branch, got, err)
		}
	}
	requireRefusal("before the parent is stored")

	const parentBranch = "widget-fix"
	merged := time.Now()
	if err := delivery.UpsertPullRequestHead(ctx, pool, nil, delivery.PullRequestHead{
		Repo: parent, Number: number, HeadRef: parentBranch, HeadSHA: apitest.HeadCommit, BaseRef: "main",
		State: "merged", MergedAt: &merged, CheckedAt: &merged, ReadVia: r.repo,
		IssueKey: &r.issue, AttributionSource: "title", AttributionComplete: true, Title: r.issue + ": fix the widget",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", parent, number),
	}); err != nil {
		t.Fatal(err)
	}
	requireRefusal("with the same-numbered merged parent attributed via the fork")
	got, err := apidelivery.GateReaderStoredGateHeadForTest(r.gate, ctx, r.issue, parent, number, checkkit.NewGateOpenHeadsForTest(core.GateOpenHeadsFieldsForTest{Repo: parent, Number: number}))
	if err != nil || got.RowRepo() != parent || got.Repo != r.repo || got.Open || got.HeadRef != parentBranch || got.HeadSHA != apitest.HeadCommit {
		t.Errorf("stored head for %s#%d = %+v (%v), want the merged parent row read through %s", parent, number, got, err, r.repo)
	}
}

func TestTheGateFindsTheStoredPullRequestWithoutCase(t *testing.T) {
	t.Parallel()
	r := newGateRig(t, gateCheck)
	r.Pass(t, "k1", apitest.HeadCommit)
	want, err := r.gate.ResultsAt(t.Context(), r.issue, apitest.HeadCommit, r.repo, r.base, 70)
	if err != nil || !want.Read || len(want.Failing) != 0 {
		t.Fatalf("#70 as stored, %s: got %+v, error %v; want k1 passing and no error", r.repo, want, err)
	}
	got, err := r.gate.ResultsAt(t.Context(), r.issue, apitest.HeadCommit, "Acme/Widgets", r.base, 70)
	if err != nil || fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", want) {
		t.Errorf("#70 asked as Acme/Widgets: got %+v, error %v; want %+v, the answer for %s, and no error", got, err, want, r.repo)
	}
}

func TestTheGateDecidesEachApplicableCheckByItsAnswerAtTheHead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		answer      displaymodel.CheckPassStands
		applicable  []string
		known, read bool
		failing     []string
	}{
		{"failed read", displaymodel.CheckPassStands{Answer: model.PassStandsUnknown, Reason: model.PassStandsReasonReadFailed}, []string{"c1"}, true, false, []string{"c1"}},
		{"no result", displaymodel.CheckPassStands{Answer: model.PassStandsNo, Reason: model.PassStandsReasonNoResult}, []string{"c1"}, true, true, []string{"c1"}},
		{"pass", displaymodel.CheckPassStands{Answer: model.PassStandsYes}, []string{"c1"}, true, true, nil},
		{"unknown head", displaymodel.CheckPassStands{Answer: model.PassStandsYes}, []string{"c1"}, false, true, []string{"c1"}},
		{"not applicable", displaymodel.CheckPassStands{Answer: model.PassStandsNo}, nil, true, true, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			check := displaymodel.CheckBlock{BlockID: "c1", When: docs.CheckWhenBeforeMerge, PassStands: row.answer}
			got, _ := apidelivery.GateResultsOfForTest([]displaymodel.CheckBlock{check}, row.applicable, row.known, nil, "acme/widgets")
			if got.Read != row.read || !slices.Equal(got.Failing, row.failing) {
				t.Errorf("gate = %+v, want Read %t and failing %v", got, row.read, row.failing)
			}
		})
	}
}

// TestTheGateAtAHeadKeepsEachCheckToItsRepository asks the gate about the issue's pull request 9
// of acme/gadgets, on the issue's own branch, whose head is headCommit, the head of the issue's
// pull request 70 in acme/widgets. p1 names 70's branch, so its subject is acme/widgets#70; c1
// names acme/widgets as its ci_repo, also in the spellings Dispatch reads as acme/widgets (`.git`,
// capitals, spaces). Neither is a check of the acme/gadgets pull request at the same commit. At
// acme/widgets' own head each is required, and fails, since neither has a pass.
func TestTheGateAtAHeadKeepsEachCheckToItsRepository(t *testing.T) {
	t.Parallel()
	const partBranch = "legion/GATE-1-p1"
	ciRepoCheck := func(ciRepo string) string {
		return ":::check{#c1 surface=\"cli\" run=\"go test ./...\" ci_repo=\"" + ciRepo + "\"}\nThe widgets repository passes at its head.\n:::\n"
	}
	for _, row := range []struct {
		name, check, verification string
		other                     []string
	}{
		{name: "a branch check", check: "p1", verification: ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\"" + partBranch + "\"}\nThe part passes at its own head.\n:::\n"},
		{name: "a ci_repo check", check: "c1", verification: ciRepoCheck("acme/widgets")},
		{name: "a ci_repo check spelled with .git", check: "c1", verification: ciRepoCheck("acme/widgets.git")},
		{name: "a ci_repo check spelled in capitals with .GIT", check: "c1", verification: ciRepoCheck("Acme/Widgets.GIT")},
		{name: "a ci_repo check spelled with spaces around it", check: "c1", verification: ciRepoCheck(" acme/widgets ")},
		{name: "a blank ci_repo", check: "c1", verification: ciRepoCheck(" "), other: []string{"c1"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newGateRig(t, row.verification)
			r.Head(t, 70, partBranch, apitest.HeadCommit, nil)
			r.headIn(t, "acme/gadgets", 9, "legion/GATE-1", apitest.HeadCommit, nil)
			own, err := r.gate.ResultsAt(t.Context(), r.issue, apitest.HeadCommit, r.repo, r.base, 70)
			if err != nil || !slices.Equal(own.Failing, []string{row.check}) {
				t.Errorf("at acme/widgets#70's head the gate answers %+v (%v); want %s required and failing", own, err, row.check)
			}
			other, err := r.gate.ResultsAt(t.Context(), r.issue, apitest.HeadCommit, "acme/gadgets", r.base, 9)
			if err != nil || !slices.Equal(other.Failing, row.other) {
				t.Errorf("at an acme/gadgets pull request's head, the same commit, the gate answers %+v (%v); want failing %v", other, err, row.other)
			}
		})
	}
}

// TestTheGatesAnswerRestsOnCIWhereAnotherRepositoryAtTheCommitPassed: c1 names a CI job and no
// ci_repo. At acme/widgets#70's head an agent's record answers it, since the job did not run there,
// and at the same commit the job passed for the issue's acme/gadgets#9. The answer at #70 rests on
// CI, although the read holds no CI answer for that head and holds a result: the one Dispatch
// derived from the run in acme/gadgets.
func TestTheGatesAnswerRestsOnCIWhereAnotherRepositoryAtTheCommitPassed(t *testing.T) {
	t.Parallel()
	const block, job = "c1", "runme"
	r := newGateRig(t, apitest.CiCheckBlock(block, `negative_control="Make the fixture fail." ci_check="`+job+`"`))
	testserver.HoldRole(t, r.handler, r.issue, "tester", "ses-tester")
	r.github.record.Webhook("acme/widgets", apitest.HeadCommit, "lint", 21, "completed", "success", apitest.CiRunCompletedAt)
	if response := testserver.RecordResultAsRole(t, r.handler, r.issue, "tester", apitest.ResultBody(block, "pass", apitest.HeadCommit, nil)); response.Code != http.StatusCreated {
		t.Fatalf("record the agent's result: %d %s", response.Code, response.Body.String())
	}
	r.headIn(t, "acme/gadgets", 9, "legion/GATE-1", apitest.HeadCommit, nil)
	r.github.record.Webhook("acme/gadgets", apitest.HeadCommit, job, 31, "completed", "success", apitest.CiRunCompletedAt)
	check := r.gateCheckAt(t, apitest.HeadCommit, block)
	if check.CI != nil || !slices.ContainsFunc(check.Results, func(result displaymodel.CheckResult) bool {
		return strings.HasPrefix(result.ID, core.CiResultIDPrefixForTest)
	}) {
		t.Fatalf("precondition: the gate's read of %s holds ci %+v and results %+v; want no CI answer at #70's head and the derived result of acme/gadgets", block, check.CI, check.Results)
	}
	got, err := r.gate.ResultsAt(t.Context(), r.issue, apitest.HeadCommit, r.repo, r.base, 70)
	if err != nil || !got.Read || !got.DependsOnCI {
		t.Fatalf("the gate at #70's head: %+v (%v); want read, resting on CI", got, err)
	}
}

// TestTheGateRequiresACheckWhoseCIRepoIsNoRepositoryAtEveryHead holds the gate closed for a check
// whose ci_repo the rule of ci_repo refuses, which only a browser write can leave until settlement
// removes it: with no pass, it blocks a pull request of every repository, as a check with a blank
// ci_repo does. A valid ci_repo of another repository is the control: no check of that pull
// request.
func TestTheGateRequiresACheckWhoseCIRepoIsNoRepositoryAtEveryHead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		ciRepo string
		want   []string
	}{
		{"acme", []string{"c1"}},
		{"acme/widgets/extra", []string{"c1"}},
		{"acme/..", []string{"c1"}},
		{"acme/widgets", nil},
	} {
		t.Run(row.ciRepo, func(t *testing.T) {
			t.Parallel()
			check := displaymodel.CheckBlock{BlockID: "c1", When: docs.CheckWhenBeforeMerge, CIRepo: row.ciRepo,
				PassStands: displaymodel.CheckPassStands{Answer: model.PassStandsNo}}
			applicable := checkapply.ChecksForPR(checkapply.DocOf(checkkit.CheckapplyChecksForTest([]displaymodel.CheckBlock{check})), "acme/gadgets", "legion/work")
			if got, _ := apidelivery.GateResultsOfForTest([]displaymodel.CheckBlock{check}, applicable, true, nil, "acme/gadgets"); !slices.Equal(got.Failing, row.want) {
				t.Errorf("at an acme/gadgets pull request, c1 with ci_repo %q and no pass: the gate answers failing %v, want %v", row.ciRepo, got.Failing, row.want)
			}
		})
	}
}

func TestTheGatePlacesAPullRequestOfAnIssueWithoutARepositoryByItsStoredHead(t *testing.T) {
	t.Parallel()
	handler, _, served := testserver.ResultsGitHubServed(t, map[string]bool{"acme/widgets": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	issue := apitest.CreateInteractionIssue(t, handler, "NOREPO", "No repository", "A spec\n")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\"part\"}\nThe part passes.\n:::\n")
	r := gateRig{handler: handler, served: served, gate: apidelivery.NewGateReader((*api.ServerDepsForTest(served)), nil), issue: issue.Key, repo: "acme/widgets"}
	if err := delivery.UpsertPullRequestHead(t.Context(), api.ServerDepsForTest(served).Store.Pool, nil, delivery.PullRequestHead{
		Repo: r.repo, Number: 70, HeadRef: "part", HeadSHA: apitest.HeadCommit, BaseRef: "main",
		IssueKey: &r.issue, AttributionSource: "title", AttributionComplete: true, State: "open",
	}); err != nil {
		t.Fatal(err)
	}
	subjects := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "p1").PassStands.Subjects
	if len(subjects) != 1 || subjects[0].Basis.Repo != "" || subjects[0].Basis.PullRequest == nil ||
		*subjects[0].Basis.PullRequest != 70 || subjects[0].Basis.Commit != apitest.HeadCommit {
		t.Fatalf("ordinary read subjects = %+v; want #70 at the head with no repository", subjects)
	}
	for _, pass := range []bool{false, true} {
		if pass {
			r.Pass(t, "p1", apitest.HeadCommit)
			passed := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "p1").PassStands.Subjects
			if len(passed) != 1 || passed[0].Answer != model.PassStandsYes {
				t.Fatalf("after the pass the ordinary read subject = %+v; want #70 reading yes, so the match by commit alone would have passed it", passed)
			}
		}
		got, err := r.gate.ResultsAt(t.Context(), issue.Key, apitest.HeadCommit, r.repo, r.base, 70)
		want := []string{"p1"}
		if pass {
			want = nil
		}
		if err != nil || !slices.Equal(got.Failing, want) {
			t.Errorf("stored #70, pass=%t: got %+v, error %v; want failing %v", pass, got, err, want)
		}
	}
}

func recordAssigneeGateAcceptance(t *testing.T, r gateRig, head string) {
	t.Helper()
	recordAssigneeGateAcceptanceOf(t, r, 70, head)
}

func recordAssigneeGateAcceptanceOf(t *testing.T, r gateRig, number int, head string) {
	t.Helper()
	if _, err := api.ServerDepsForTest(r.served).Store.Pool.Exec(t.Context(), `update issues set assignee = 'alice' where key = $1`, r.issue); err != nil {
		t.Fatal(err)
	}
	id := workflowstore.AcceptanceStepID(r.issue, r.repo, number, head)
	resp := apitest.DispatchRequest(t, r.handler, http.MethodPut, "/api/v2/issues/"+r.issue+"/steps/"+id, map[string]any{
		"task": "assignee-acceptance", "step": 1, "kind": "step", "role": "acceptance", "generation": 1,
		"result": "passed", "ended_at": apitest.At(15), "repo": r.repo, "pull_request": number, "end_commit": head,
	}, "alice")
	if resp.Code != http.StatusOK {
		t.Fatalf("record assignee acceptance of #%d: HTTP %d: %s", number, resp.Code, resp.Body.String())
	}
}

// Pull requests at one commit can have different applicable checks.
func TestTheGateDistinguishesPullRequestsAtTheSameCommit(t *testing.T) {
	t.Parallel()
	const partBranch, wholeBranch = "legion/GATE-1-p1", "legion/GATE-1"
	t.Run("after merge part shares the whole issue head", func(t *testing.T) {
		r := newGateRig(t, ":::check{#p1 when=\"after_merge\" branches=\""+partBranch+"\"}\nThe part merges.\n:::\n\n"+
			":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes.\n:::\n")
		r.Head(t, 70, partBranch, apitest.HeadCommit, nil)
		r.Head(t, 71, wholeBranch, apitest.HeadCommit, nil)
		r.Pass(t, "w1", apitest.HeadCommit)
		for _, row := range []struct {
			number int
			want   []string
		}{{70, nil}, {71, nil}} {
			got, err := r.gate.ResultsAt(t.Context(), r.issue, apitest.HeadCommit, r.repo, r.base, row.number)
			if err != nil || !slices.Equal(got.Failing, row.want) {
				t.Errorf("#%d at the shared head: got %+v, error %v; want failing %v", row.number, got, err, row.want)
			}
		}
	})
	t.Run("merged part shares the whole issue head", func(t *testing.T) {
		r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes.\n:::\n\n"+
			":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes.\n:::\n")
		merged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		r.Head(t, 70, partBranch, apitest.HeadCommit, &merged)
		r.Head(t, 73, partBranch, ciEachHeadH3, nil)
		r.Head(t, 71, wholeBranch, apitest.HeadCommit, nil)
		r.Pass(t, "w1", apitest.HeadCommit)
		for _, row := range []struct {
			number int
			head   string
			want   []string
		}{{71, apitest.HeadCommit, nil}, {73, ciEachHeadH3, []string{"p1"}}} {
			got, err := r.gate.ResultsAt(t.Context(), r.issue, row.head, r.repo, r.base, row.number)
			if err != nil || !slices.Equal(got.Failing, row.want) {
				t.Errorf("#%d: got %+v, error %v; want failing %v", row.number, got, err, row.want)
			}
		}
	})
	t.Run("branch subject belongs to the other pull request", func(t *testing.T) {
		r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes.\n:::\n")
		r.Head(t, 70, partBranch, apitest.HeadCommit, nil)
		r.Head(t, 71, wholeBranch, apitest.HeadCommit, nil)
		for _, row := range []struct {
			number int
			want   []string
		}{{70, []string{"p1"}}, {71, nil}} {
			got, err := r.gate.ResultsAt(t.Context(), r.issue, apitest.HeadCommit, r.repo, r.base, row.number)
			if err != nil || !slices.Equal(got.Failing, row.want) {
				t.Errorf("#%d at the shared head: got %+v, error %v; want failing %v", row.number, got, err, row.want)
			}
		}
	})
}

// The stored head of the requested pull request must still be the head the bot asks about.
func TestTheGateFailsClosedForAnUnknownPullRequestHead(t *testing.T) {
	t.Parallel()
	const partBranch, wholeBranch = "legion/GATE-1-p1", "legion/GATE-1"
	for _, row := range []struct {
		name, repo string
		number     int
	}{
		{"another pull request in the same repository", "acme/widgets", 71},
		{"another repository at the old commit", "acme/gadgets", 9},
		{"same number in another repository", "acme/gadgets", 70},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes.\n:::\n")
			r.Head(t, 70, partBranch, apitest.NewHeadCommit, nil)
			r.headIn(t, row.repo, row.number, wholeBranch, apitest.HeadCommit, nil)
			r.Pass(t, "p1", apitest.HeadCommit)
			got, err := r.gate.ResultsAt(t.Context(), r.issue, apitest.HeadCommit, r.repo, r.base, 70)
			if err != nil || !slices.Equal(got.Failing, []string{"p1"}) {
				t.Errorf("moved #70 at its old head: got %+v, error %v; want p1 failing", got, err)
			}
			current, err := r.gate.ResultsAt(t.Context(), r.issue, apitest.NewHeadCommit, r.repo, r.base, 70)
			if err != nil || !slices.Equal(current.Failing, []string{"p1"}) {
				t.Errorf("current #70 without a pass: got %+v, error %v; want p1 failing", current, err)
			}
			r.Pass(t, "p1", apitest.NewHeadCommit)
			current, err = r.gate.ResultsAt(t.Context(), r.issue, apitest.NewHeadCommit, r.repo, r.base, 70)
			if err != nil || len(current.Failing) != 0 {
				t.Errorf("current #70 with a pass: got %+v, error %v; want no failures", current, err)
			}
		})
	}
	t.Run("requested pull request is merged", func(t *testing.T) {
		r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes.\n:::\n")
		merged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		r.Head(t, 70, partBranch, apitest.HeadCommit, &merged)
		r.Pass(t, "p1", apitest.HeadCommit)
		got, err := r.gate.ResultsAt(t.Context(), r.issue, apitest.HeadCommit, r.repo, r.base, 70)
		if err != nil || !slices.Equal(got.Failing, []string{"p1"}) {
			t.Errorf("merged #70 at its final head: got %+v, error %v; want p1 failing", got, err)
		}
	})
	t.Run("a check that names no branch never applies to a pull request on a named branch", func(t *testing.T) {
		r := newGateRig(t, ":::check{#p1 when=\"after_merge\" branches=\""+partBranch+"\"}\nThe part merges.\n:::\n\n"+
			":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes.\n:::\n")
		r.Head(t, 70, partBranch, apitest.NewHeadCommit, nil)
		r.Head(t, 71, wholeBranch, ciEachHeadH3, nil)
		if got, err := r.gate.ResultsAt(t.Context(), r.issue, apitest.NewHeadCommit, r.repo, r.base, 70); err != nil || len(got.Failing) != 0 {
			t.Fatalf("#70 at its current head: got %+v, error %v; want no failures", got, err)
		}
		if got, err := r.gate.ResultsAt(t.Context(), r.issue, apitest.HeadCommit, r.repo, r.base, 70); err != nil || len(got.Failing) != 0 {
			t.Errorf("#70 at a stale head: got %+v, error %v; want no failures", got, err)
		}
	})
}

type gateGitHubRequests struct {
	mu  sync.Mutex
	all []string
}

func newLegacyGateRig(t *testing.T, verification string, more ...string) gateRig {
	t.Helper()
	return newLegacyGateRigServing(t, verification, nil, more...)
}

func newLegacyGateRigServing(t *testing.T, verification string, routes []apitest.GitHubRoute, more ...string) gateRig {
	t.Helper()
	legacy := newLegacyEachHeadGitHub()
	repos := map[string]bool{"acme/widgets": true}
	for _, repo := range more {
		repos[repo] = true
	}
	options := resultsGitHubOfHeadsOptions(t, repos, legacy, routes...)
	upstream, err := url.Parse(options.GithubAPIBase)
	if err != nil {
		t.Fatalf("parse GitHub stand-in URL: %v", err)
	}
	requests := &gateGitHubRequests{}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	transport := &http.Transport{}
	testcleanup.Add(t, transport.CloseIdleConnections)
	proxy.Transport = transport
	options.GithubAPIBase = githubtest.Server(t, githubtest.Spec{
		Record: func(req *http.Request) {
			requests.mu.Lock()
			defer requests.mu.Unlock()
			requests.all = append(requests.all, req.Method+" "+req.URL.Path)
		},
		Handle: proxy.ServeHTTP,
	})
	options.BrowserPeers = true
	handler, _, _, served := testserver.NewRegisteredTestServer(t, options)
	issue := testserver.IssueInRepository(t, handler, "GATE", "acme/widgets", "The gate's answer at a head")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", verification)
	r := gateRig{handler: handler, served: served, gate: apidelivery.NewGateReader((*api.ServerDepsForTest(served)), nil), legacy: legacy, issue: issue.Key, repo: "acme/widgets", requests: requests}
	r.Head(t, 70, "legion/work", apitest.HeadCommit, nil)
	return r
}

func TestTheGateAnswerAtAHeadInLegacyMode(t *testing.T) {
	t.Parallel()
	ready, resultsNotPassed := mergebot.Readiness{Ready: true}, mergebot.Readiness{Reason: mergebot.LeftOutIssueResultsNotPassed}
	checksNotRead := mergebot.Readiness{Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactChecks}
	for _, row := range []struct {
		name, verification, head string
		arrange                  func(t *testing.T, r gateRig)
		want                     mergebot.Readiness
		failing                  []string
		stale                    *mergebot.StaleHead
	}{
		{name: "a check CI proves, whose run passed at the head", verification: gateBranchCICheck, head: apitest.HeadCommit, want: ready,
			arrange: func(t *testing.T, r gateRig) {
				r.Head(t, 70, gateBranch, apitest.HeadCommit, nil)
				r.legacy.Set("acme/widgets", apitest.HeadCommit, apitest.CompletedRun(81, "go-checks", "success"))
				r.legacy.Deliver(t, "acme/widgets", 70, apitest.HeadCommit)
			}},
		{name: "a check CI proves that names no branch, whose run at the head has not finished", verification: ciEachHeadVerification, head: apitest.HeadCommit,
			want: resultsNotPassed, failing: []string{"c1"},
			arrange: func(t *testing.T, r gateRig) {
				r.legacy.Set("acme/widgets", apitest.HeadCommit, apitest.PendingRun(81, "go-checks", "in_progress"))
				r.legacy.Deliver(t, "acme/widgets", 70, apitest.HeadCommit)
			}},
		{name: "a check CI proves that names no branch, whose record at the head holds no run of it", verification: ciEachHeadVerification, head: apitest.HeadCommit,
			want: resultsNotPassed, failing: []string{"c1"},
			arrange: func(t *testing.T, r gateRig) {
				r.legacy.Set("acme/widgets", apitest.HeadCommit, apitest.CompletedRun(81, "lint", "success"))
				r.legacy.Deliver(t, "acme/widgets", 70, apitest.HeadCommit)
			}},
		{name: "a check CI proves that names no branch, whose record at the head holds another App's run of it alone", verification: ciEachHeadVerification, head: apitest.HeadCommit,
			want: resultsNotPassed, failing: []string{"c1"},
			arrange: func(t *testing.T, r gateRig) {
				run := apitest.CompletedRun(81, "go-checks", "success")
				run["app"] = map[string]any{"id": 57789, "slug": "another-app"}
				r.legacy.Set("acme/widgets", apitest.HeadCommit, run)
				r.legacy.Deliver(t, "acme/widgets", 70, apitest.HeadCommit)
			}},
		{name: "a check CI proves that names no branch, at a head with no record", verification: ciEachHeadVerification, head: apitest.HeadCommit,
			want: checksNotRead, failing: []string{"c1"}, arrange: func(*testing.T, gateRig) {}},
		{name: "a check CI proves that names no branch, at a head the gate reads no run at, after a push past the asked head", verification: ciEachHeadVerification, head: apitest.HeadCommit,
			want: resultsNotPassed, failing: []string{"c1"}, stale: &mergebot.StaleHead{Stored: apitest.NewHeadCommit, Asked: apitest.HeadCommit},
			arrange: func(t *testing.T, r gateRig) {
				apitest.WriteHead(t, api.ServerDepsForTest(r.served).Store, "acme/widgets", 70, apitest.NewHeadCommit, "open", r.issue)
			}},
		{name: "a check naming ci-ok that names no branch, whose passing ci-ok run at the head proves no check", verification: gateCIJobCheck, head: apitest.HeadCommit,
			want: ready, failing: []string{"k1"},
			arrange: func(t *testing.T, r gateRig) {
				r.holdCIOKCheck(t)
				r.legacy.Set("acme/widgets", apitest.HeadCommit, ciOKRunStarted(101, "ci-ok", "success", contracts.CIOKEvidenceEnd.Add(time.Hour)))
				r.legacy.Deliver(t, "acme/widgets", 70, apitest.HeadCommit)
			}},
		{name: "a check naming ci-ok that names no branch, whose record at the head holds no run of ci-ok", verification: gateCIJobCheck, head: apitest.HeadCommit,
			want: resultsNotPassed, failing: []string{"k1"},
			arrange: func(t *testing.T, r gateRig) {
				r.holdCIOKCheck(t)
				r.legacy.Set("acme/widgets", apitest.HeadCommit, ciOKRunStarted(102, "go-checks", "success", contracts.CIOKEvidenceEnd.Add(time.Hour)))
				r.legacy.Deliver(t, "acme/widgets", 70, apitest.HeadCommit)
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newLegacyGateRig(t, row.verification)
			row.arrange(t, r)
			acceptancePlan(t, r, []string{"implementer"}, 1)
			recordGateDaemonRun(t, r, 70, 2, workflowstore.RoleAcceptance, workflowstore.ResultPassed, row.head, apitest.At(15))
			results, readiness := r.readinessAt(t, row.head, 70)
			if readiness != row.want || !results.Read || !slices.Equal(results.Failing, row.failing) {
				t.Fatalf("at #70's head %s the gate answers %+v and the bot reads %+v; want the results read, failing %v, and %+v",
					row.head, results, readiness, row.failing, row.want)
			}
			if (results.StaleHead == nil) != (row.stale == nil) || results.StaleHead != nil && *results.StaleHead != *row.stale {
				t.Errorf("at #70's head %s the gate names the stale head %+v; want %+v", row.head, results.StaleHead, row.stale)
			}
			read := readResultsAt(t, r.handler, r.issue, row.head)
			for _, check := range row.failing {
				if stands := apitest.CheckOf(t, read, check).PassStands; stands.Answer == model.PassStandsYes {
					t.Errorf("the results route at %s answers %s %+v; want no pass of it, as the gate fails it", row.head, check, stands)
				}
			}
		})
	}
}

func testGateServingSwitch(t *testing.T) {
	t.Parallel()
	r := newLegacyGateRig(t, gateCIJobCheck)
	acceptancePlan(t, r, []string{"implementer"}, 1)
	recordGateDaemonRun(t, r, 70, 2, workflowstore.RoleAcceptance, workflowstore.ResultPassed, apitest.HeadCommit, apitest.At(15))
	ctx, pool := t.Context(), api.ServerDepsForTest(r.served).Store.Pool
	event := apitest.NewCIRecordRig(t)
	event.Attach(pool)
	var results mergebot.IssueResults
	var gateErr error
	view := mergebot.View{Bot: &mergebot.Bot{
		Modes: mergebot.Modes{r.repo: mergebot.ModePrint},
		Results: func(ctx context.Context, issue, head, repo, base string, number int) (mergebot.IssueResults, error) {
			results, gateErr = r.gate.ResultsAt(ctx, issue, head, repo, base, number)
			return results, gateErr
		},
	}}
	snapshot := mergewindow.Snapshot{Repo: r.repo, DefaultBranch: "main", BaseSHA: "base", RequiredChecks: []string{mergebot.CIOKCheck}}
	pr := gatePullRequest(r.issue, apitest.HeadCommit, 70)
	require := func(when string, ready bool, failing ...string) {
		t.Helper()
		results, gateErr = mergebot.IssueResults{}, nil
		if got := view.WouldTake(ctx, snapshot, pr, mergewindow.BaseHeads(snapshot)[pr.BaseRef]); got.Take != ready || got.Unread != "" || gateErr != nil ||
			!results.Read || !slices.Equal(results.Failing, failing) || len(results.NoBranchNoResult) != 0 {
			t.Fatalf("%s: would take=%+v, results=%+v (%v); want ready=%t and failing %v without a waiver", when, got, results, gateErr, ready, failing)
		}
	}
	requireWrongMode := func(when string) {
		t.Helper()
		gateErr = nil
		if got := view.WouldTake(ctx, snapshot, pr, mergewindow.BaseHeads(snapshot)[pr.BaseRef]); got.Take || !got.ResultsUnread || gateErr == nil {
			t.Fatalf("%s: would take=%+v, error=%v; want a refused read of the results", when, got, gateErr)
		}
	}
	r.legacy.Set(r.repo, apitest.HeadCommit, apitest.CompletedRun(80, "go-checks", "success"))
	r.legacy.Deliver(t, r.repo, 70, apitest.HeadCommit)
	require("before the switch, a pass in the listener's record", true)

	cieventstest.ServeForTest(t, pool)
	requireWrongMode("after the switch, a head the window read in legacy mode")
	snapshot.EventCIEvidence = true
	require("after the switch, a pass in the listener's record but no stored proof", false, "k1")
	run := apitest.CompletedRun(81, "go-checks", "success")
	run["started_at"] = apitest.CiTime(t, apitest.CiRunCompletedAt).Add(-time.Minute).Format(time.RFC3339)
	apitest.DeliverCIRuns(t, event, r.repo, apitest.HeadCommit, []map[string]any{run})
	require("after the switch, a stored pass", true)

	if _, err := pool.Exec(ctx, `insert into ci_lane_controls
		(generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control)
		values (2, 'suspend', 'gate-suspend', 'gate-suspend', $1, 0, 1, 'gate-suspend', '{}'),
		       (3, 'activate', 'gate-activate', 'gate-activate', $1, 0, 2, 'gate-activate', '{}')`,
		apitest.CiTime(t, apitest.CiRunCompletedAt)); err != nil {
		t.Fatal(err)
	}
	cieventstest.ServeForTest(t, pool)
	require("after reactivation, an older activation's stored pass", false, "k1")

	if err := cievents.SetServing(ctx, pool, 3, false); err != nil {
		t.Fatal(err)
	}
	requireWrongMode("after rollback, a head the window read in event mode")
	snapshot.EventCIEvidence = false
	require("after rollback, the pass in the listener's record", true)
}
