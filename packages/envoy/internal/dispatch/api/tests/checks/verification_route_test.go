//go:build testhooks

package checks_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveDelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type verificationAnswer struct {
	Repo     string                `json:"repo"`
	Number   int                   `json:"number"`
	Head     string                `json:"head"`
	Issue    *string               `json:"issue"`
	Revision int64                 `json:"revision"`
	Pass     bool                  `json:"pass"`
	LegionPR bool                  `json:"legion_pr"`
	Counted  []verificationCounted `json:"counted"`
	Missing  []verificationMissing `json:"missing"`
}

type verificationCounted struct {
	Kind    string `json:"kind"`
	ID      string `json:"id"`
	Commit  string `json:"commit"`
	Source  string `json:"source"`
	Detail  string `json:"detail"`
	Carried *struct {
		From string `json:"from"`
	} `json:"carried"`
	resultID string
}

type verificationMissing struct {
	Kind   string `json:"kind"`
	Detail string `json:"detail"`
}

func (a verificationAnswer) counted(kind string) []string {
	var out []string
	for _, record := range a.Counted {
		if record.Kind == kind {
			out = append(out, record.ID+" at "+record.Commit+" by "+record.Source)
		}
	}
	return out
}

func verificationRequest(t *testing.T, handler http.Handler, login, repo string, number int) *httptest.ResponseRecorder {
	t.Helper()
	return verificationRequestWith(t, handler, login, repo, number, nil)
}

// verificationRequestWith asks for the decision of repo#number with the query's other keys, such
// as revision and live, beside repo and number.
func verificationRequestWith(t *testing.T, handler http.Handler, login, repo string, number int, more url.Values) *httptest.ResponseRecorder {
	t.Helper()
	query := url.Values{"repo": {repo}, "number": {strconv.Itoa(number)}}
	for key, values := range more {
		query[key] = values
	}
	return apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/verification?"+query.Encode(), nil, login)
}

func readVerification(t *testing.T, handler http.Handler, login, repo string, number int) verificationAnswer {
	t.Helper()
	return readVerificationWith(t, handler, login, repo, number, nil)
}

func readVerificationWith(t *testing.T, handler http.Handler, login, repo string, number int, more url.Values) verificationAnswer {
	t.Helper()
	response := verificationRequestWith(t, handler, login, repo, number, more)
	if response.Code != http.StatusOK {
		t.Fatalf("GET verification of %s#%d %v as %s = HTTP %d %s; want 200", repo, number, more, login, response.Code, response.Body.String())
	}
	var answer verificationAnswer
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the decision %s: %v", response.Body.String(), err)
	}
	return answer
}

func newVerificationRig(t *testing.T, verification string, more ...string) gateRig {
	t.Helper()
	r := newGateRig(t, verification, more...)
	api.ServerDepsForTest(r.served).Verification = true
	return r
}

// TestTheVerificationRouteIsOffUntilTheSettingIsOn asks for #70, whose head Dispatch stores, and for
// #73, whose head it does not. While DISPATCH_VERIFICATION is off both answer 404 FEATURE_OFF, so
// the route answers before it reads the stored head; once it is on, #70 is decided and #73 answers
// 404 NOT_FOUND from that read.
func TestTheVerificationRouteIsOffUntilTheSettingIsOn(t *testing.T) {
	t.Parallel()
	r := newGateRig(t, gateCheck)
	r.Pass(t, "k1", apitest.HeadCommit)
	for _, number := range []int{70, 73} {
		off := verificationRequest(t, r.handler, "alice", r.repo, number)
		if off.Code != http.StatusNotFound || apitest.ResponseCode(t, off) != "FEATURE_OFF" {
			t.Fatalf("#%d with DISPATCH_VERIFICATION off: HTTP %d %s; want 404 FEATURE_OFF", number, off.Code, off.Body.String())
		}
	}
	api.ServerDepsForTest(r.served).Verification = true
	if on := verificationRequest(t, r.handler, "alice", r.repo, 70); on.Code != http.StatusOK {
		t.Fatalf("#70 with DISPATCH_VERIFICATION on: HTTP %d %s; want 200", on.Code, on.Body.String())
	}
	if unknown := verificationRequest(t, r.handler, "alice", r.repo, 73); unknown.Code != http.StatusNotFound || apitest.ResponseCode(t, unknown) != "NOT_FOUND" {
		t.Fatalf("#73 with DISPATCH_VERIFICATION on: HTTP %d %s; want 404 NOT_FOUND", unknown.Code, unknown.Body.String())
	}
}

// TestTheVerificationRouteAnswersADecision decides an ordinary pull request at its stored head:
// the check's pass at the head counts under the check's id and names the session that recorded
// it, and the decision fails while no acceptance names the pull request. The assignee's
// acceptance at the head passes it, a fail of the check at the head fails it again, and a repo
// spelled in other case reads the same row.
func TestTheVerificationRouteAnswersADecision(t *testing.T) {
	t.Parallel()
	r := newVerificationRig(t, gateCheck)
	r.Pass(t, "k1", apitest.HeadCommit)
	answer := readVerification(t, r.handler, "alice", r.repo, 70)
	if answer.Repo != r.repo || answer.Number != 70 || answer.Head != apitest.HeadCommit || answer.Issue == nil || *answer.Issue != r.issue ||
		answer.Revision != 0 || answer.LegionPR || answer.Pass {
		t.Fatalf("the decision of #70 = %+v; want %s#70 at %s of %s, revision 0, not Legion, not passing", answer, r.repo, apitest.HeadCommit, r.issue)
	}
	wantCheck := []string{"k1 at " + apitest.HeadCommit + " by session ses-implementer (implementer)"}
	if got := answer.counted("check"); !slices.Equal(got, wantCheck) {
		t.Fatalf("counted checks = %q; want %q", got, wantCheck)
	}
	if want := []verificationMissing{{Kind: "acceptance", Detail: "no acceptance names #70"}}; !slices.Equal(answer.Missing, want) {
		t.Fatalf("missing = %+v; want %+v", answer.Missing, want)
	}

	recordAssigneeGateAcceptanceOf(t, r, 70, apitest.HeadCommit)
	answer = readVerification(t, r.handler, "alice", "ACME/Widgets", 70)
	accepted := answer.counted("acceptance")
	if answer.Repo != r.repo || !answer.Pass || len(answer.Missing) != 0 || len(accepted) != 1 || !strings.Contains(accepted[0], "alice") {
		t.Fatalf("after the assignee's acceptance, read as ACME/Widgets: %+v; want %s#70 passing with alice's acceptance counted", answer, r.repo)
	}

	if response := testserver.RecordResult(t, r.handler, r.issue, apitest.ResultBody("k1", "fail", apitest.HeadCommit, map[string]any{"failed": 1})); response.Code != http.StatusCreated {
		t.Fatalf("record a fail of k1 at the head: status=%d body=%s", response.Code, response.Body.String())
	}
	answer = readVerification(t, r.handler, "alice", r.repo, 70)
	if answer.Pass || len(answer.counted("check")) != 0 || len(answer.Missing) != 1 || answer.Missing[0].Kind != "check" ||
		!strings.HasPrefix(answer.Missing[0].Detail, "k1 reads ") {
		t.Fatalf("after a fail of k1 at the head: %+v; want k1 missing and no check counted", answer)
	}
}

func TestTheVerificationRouteAnswersNotFoundForAPullRequestNoIssueOwns(t *testing.T) {
	t.Parallel()
	r := newVerificationRig(t, gateCheck)
	store := api.ServerDepsForTest(r.served).Store
	apitest.WriteHead(t, store, r.repo, 71, apitest.HeadCommit, "open", "")
	apitest.WriteHead(t, store, r.repo, 72, apitest.HeadCommit, "closed", r.issue)
	for _, number := range []int{71, 72, 73} {
		response := verificationRequest(t, r.handler, "alice", r.repo, number)
		if response.Code != http.StatusNotFound || apitest.ResponseCode(t, response) != "NOT_FOUND" {
			t.Errorf("#%d: HTTP %d %s; want 404 NOT_FOUND", number, response.Code, response.Body.String())
		}
	}
}

func TestTheVerificationRouteDecidesAPullRequestForTheIssueThatLinksIt(t *testing.T) {
	t.Parallel()
	const linked = "acme/gadgets"
	r := newVerificationRig(t, gateCheck, linked)
	apitest.WriteHead(t, api.ServerDepsForTest(r.served).Store, linked, 5, apitest.HeadCommit, "open", "")
	if _, err := api.ServerDepsForTest(r.served).Store.Pool.Exec(t.Context(),
		`insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, r.issue, "https://github.com/"+linked+"/pull/5"); err != nil {
		t.Fatal(err)
	}
	answer := readVerification(t, r.handler, "alice", linked, 5)
	if answer.Issue == nil || *answer.Issue != r.issue || answer.Head != apitest.HeadCommit || answer.Repo != linked ||
		!slices.Contains(answer.Missing, verificationMissing{Kind: "acceptance", Detail: "no acceptance names #5"}) {
		t.Fatalf("the decision of %s#5 = %+v; want it decided for %s, which links it, at %s", linked, answer, r.issue, apitest.HeadCommit)
	}
}

// TestTheVerificationRouteAnswersNotFoundForALinkedPullRequestReadThroughAnotherRepository links
// acme/gadgets#5, whose head row names no issue, from the rig's issue: decided for that issue while
// the row was read in its own repository, the pull request is no issue's once the row was read
// through another repository (read_via), as the issue's stored heads leave such a row out
// (delivery.HeadsAttributedTo), so the route answers 404 and reads no decision.
func TestTheVerificationRouteAnswersNotFoundForALinkedPullRequestReadThroughAnotherRepository(t *testing.T) {
	t.Parallel()
	const linked = "acme/gadgets"
	r := newVerificationRig(t, gateCheck, linked)
	store := api.ServerDepsForTest(r.served).Store
	apitest.WriteHead(t, store, linked, 5, apitest.HeadCommit, "open", "")
	if _, err := store.Pool.Exec(t.Context(),
		`insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, r.issue, "https://github.com/"+linked+"/pull/5"); err != nil {
		t.Fatal(err)
	}
	if response := verificationRequest(t, r.handler, "alice", linked, 5); response.Code != http.StatusOK {
		t.Fatalf("precondition: the decision of %s#5 read in its own repository = HTTP %d %s; want 200", linked, response.Code, response.Body.String())
	}
	if _, err := store.Pool.Exec(t.Context(), `update pull_request_heads set read_via = $1 where repo = $2 and number = 5`, r.repo, linked); err != nil {
		t.Fatal(err)
	}
	if response := verificationRequest(t, r.handler, "alice", linked, 5); response.Code != http.StatusNotFound || apitest.ResponseCode(t, response) != "NOT_FOUND" {
		t.Fatalf("the decision of %s#5 read through %s = HTTP %d %s; want 404 NOT_FOUND", linked, r.repo, response.Code, response.Body.String())
	}
}

// TestVerificationPRIssueTakesTheHeadRowsIssueBeforeALink reads verification_pr_issue: the issue
// of the pull request's one head row, under any case spelling of its repository, first, then the
// least issue key of another repository that links the pull request where that row was read in its
// own repository, and null where neither names one.
func TestVerificationPRIssueTakesTheHeadRowsIssueBeforeALink(t *testing.T) {
	t.Parallel()
	const linked = "acme/gadgets"
	r := newVerificationRig(t, gateCheck, linked, "acme/docs")
	other := testserver.IssueInRepository(t, r.handler, "LINK", "acme/docs", "Links a pull request of another repository").Key
	pool, ctx := api.ServerDepsForTest(r.served).Store.Pool, t.Context()
	head := func(repo string, number int, sha, issue string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, state, issue_key, event_at)
			values ($1, $2, $3, 'open', nullif($4, ''), now())
			on conflict (repo, number) do update set head_sha = excluded.head_sha, issue_key = excluded.issue_key`, repo, number, sha, issue); err != nil {
			t.Fatalf("store the head of %s#%d: %v", repo, number, err)
		}
	}
	link := func(issue, repo string, number int) {
		t.Helper()
		if _, err := pool.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
			issue, "https://github.com/"+repo+"/pull/"+strconv.Itoa(number)); err != nil {
			t.Fatal(err)
		}
	}
	issueOf := func(repo string, number int) string {
		t.Helper()
		var issue *string
		if err := pool.QueryRow(ctx, `select verification_pr_issue($1, $2)`, repo, number).Scan(&issue); err != nil {
			t.Fatalf("verification_pr_issue(%s, %d): %v", repo, number, err)
		}
		if issue == nil {
			return "null"
		}
		return *issue
	}
	require := func(name, repo string, number int, want string) {
		t.Helper()
		if got := issueOf(repo, number); got != want {
			t.Errorf("%s: verification_pr_issue(%s, %d) = %s; want %s", name, repo, number, got, want)
		}
	}

	head(linked, 5, apitest.HeadCommit, other)
	link(r.issue, linked, 5)
	require("a head row's issue beside a link", linked, 5, other)
	head(linked, 5, apitest.HeadCommit, "")
	require("a head row with no issue beside a link", linked, 5, r.issue)
	link(other, "ACME/Gadgets", 5)
	require("two links", "ACME/Gadgets", 5, min(r.issue, other))
	link(other, linked, 6)
	require("a link and no head row", linked, 6, other)
	require("neither a head row nor a link", linked, 7, "null")
	head(linked, 9, apitest.HeadCommit, "")
	link(r.issue, linked, 9)
	require("a link to a head row read in its own repository", linked, 9, r.issue)
	if _, err := pool.Exec(ctx, `update pull_request_heads set read_via = $1 where repo = $2 and number = 9`, r.repo, linked); err != nil {
		t.Fatal(err)
	}
	require("a link to a head row read through another repository", linked, 9, "null")

	head("Acme/Gadgets", 8, apitest.HeadCommit, other)
	for _, repo := range []string{linked, "Acme/Gadgets", "ACME/GADGETS"} {
		require("a head row read under a case spelling of its repository", repo, 8, other)
	}
}

// TestTheVerificationRouteShowsAPrivateProjectAsTheCheckRunDoes reads the decision of a pull
// request of a private project as a full member who cannot see that project: the answer keeps the
// pull request, its head and its decision, names no issue, and gives each counted and missing item
// its kind alone, and a counted item its commit.
func TestTheVerificationRouteShowsAPrivateProjectAsTheCheckRunDoes(t *testing.T) {
	t.Parallel()
	r := newVerificationRig(t, gateCheck)
	r.Pass(t, "k1", apitest.HeadCommit)
	if _, err := api.ServerDepsForTest(r.served).Store.Pool.Exec(t.Context(),
		`update projects set owner = 'alice', visibility = 'private' where key = 'GATE'`); err != nil {
		t.Fatal(err)
	}
	seen := readVerification(t, r.handler, "alice", r.repo, 70)
	if seen.Issue == nil || len(seen.Counted) != 1 || seen.Counted[0].ID == "" || seen.Counted[0].Source == "" || len(seen.Missing) != 1 || seen.Missing[0].Detail == "" {
		t.Fatalf("alice, who sees GATE, read %+v; want the issue, the counted pass with its id and source, and the missing acceptance's words", seen)
	}
	hidden := readVerification(t, r.handler, "bob", r.repo, 70)
	if hidden.Issue != nil || hidden.Repo != seen.Repo || hidden.Number != seen.Number || hidden.Head != seen.Head || hidden.Pass != seen.Pass ||
		hidden.LegionPR != seen.LegionPR || len(hidden.Counted) != 1 || len(hidden.Missing) != 1 {
		t.Fatalf("bob, who does not see GATE, read %+v; want alice's decision without the issue", hidden)
	}
	counted := hidden.Counted[0]
	if counted.Kind != "check" || counted.Commit != apitest.HeadCommit || counted.ID != "" || counted.Source != "" || counted.Detail != "" || counted.Carried != nil ||
		hidden.Missing[0] != (verificationMissing{Kind: "acceptance"}) {
		t.Fatalf("bob read counted %+v and missing %+v; want each item's kind alone, and the counted pass's commit", counted, hidden.Missing[0])
	}
}

// TestTheVerificationRouteAnswersAFailedDecisionToAHiddenCallerWithNoDetail plants an element this
// build cannot read in the Verification document of a private project's issue, so the decision's
// check read fails. alice, who sees the project, reads that refusal; bob, a full member who cannot
// see it, reads 500 INTERNAL, whose body holds none of alice's words.
func TestTheVerificationRouteAnswersAFailedDecisionToAHiddenCallerWithNoDetail(t *testing.T) {
	t.Parallel()
	r := newGateRigWith(t, gateCheck, nil, func(options *testserver.TestServerOptions) { options.TestHooks = true })
	api.ServerDepsForTest(r.served).Verification = true
	ctx, pool := t.Context(), api.ServerDepsForTest(r.served).Store.Pool
	if _, err := pool.Exec(ctx, `update projects set owner = 'alice', visibility = 'private' where key = 'GATE'`); err != nil {
		t.Fatal(err)
	}
	artifact, held, err := api.ServerVerificationDocumentForTest(r.served, ctx, pool, r.issue, "")
	if err != nil || !held {
		t.Fatalf("read the Verification document of %s: held=%t, %v", r.issue, held, err)
	}
	if hook := apitest.DispatchRequest(t, r.handler, http.MethodPost, "/api/v1/artifacts/"+artifact.ID+"/_test/newer-content", nil, "alice"); hook.Code >= 300 {
		t.Fatalf("plant newer content: HTTP %d %s", hook.Code, hook.Body.String())
	}
	seen := verificationRequest(t, r.handler, "alice", r.repo, 70)
	if seen.Code == http.StatusOK || apitest.ResponseCode(t, seen) == "INTERNAL" {
		t.Fatalf("alice, who sees GATE: HTTP %d %s; want the failed read's own refusal", seen.Code, seen.Body.String())
	}
	var refusal struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(seen.Body.Bytes(), &refusal); err != nil || refusal.Error == "" {
		t.Fatalf("decode alice's refusal %s: %v", seen.Body.String(), err)
	}
	hidden := verificationRequest(t, r.handler, "bob", r.repo, 70)
	if hidden.Code != http.StatusInternalServerError || apitest.ResponseCode(t, hidden) != "INTERNAL" || strings.Contains(hidden.Body.String(), refusal.Error) {
		t.Fatalf("bob, who does not see GATE: HTTP %d %s; want 500 INTERNAL without alice's words %q", hidden.Code, hidden.Body.String(), refusal.Error)
	}
}

// TestTheVerificationRouteDecidesAMergedPullRequestAtItsHead passes #70 at its open head, then
// marks the head merged: the pass of k1 and the assignee's acceptance at that head still count.
func TestTheVerificationRouteDecidesAMergedPullRequestAtItsHead(t *testing.T) {
	t.Parallel()
	r := newVerificationRig(t, gateCheck)
	r.Pass(t, "k1", apitest.HeadCommit)
	recordAssigneeGateAcceptanceOf(t, r, 70, apitest.HeadCommit)
	want := []string{"k1 at " + apitest.HeadCommit + " by session ses-implementer (implementer)"}
	if open := readVerification(t, r.handler, "alice", r.repo, 70); !open.Pass || !slices.Equal(open.counted("check"), want) {
		t.Fatalf("#70 open: %+v; want it passing with k1 counted", open)
	}
	merged := time.Now().Add(-time.Minute)
	r.Head(t, 70, "legion/work", apitest.HeadCommit, &merged)
	if after := readVerification(t, r.handler, "alice", r.repo, 70); !after.Pass || !slices.Equal(after.counted("check"), want) || len(after.Missing) != 0 {
		t.Fatalf("#70 merged at the same head: %+v; want it passing with k1 counted", after)
	}
}

// TestTheVerificationRouteDecidesAMergedPullRequestBesideAnUnorderedMerge merges #70 at its head
// beside #71 at another commit and #72 at the same head, merged pull requests of the issue whose
// times of merge Dispatch does not hold. The decision reads #70 at its own head and asks no order of
// the issue's merges: k1's pass and c1's CI run at the head both still count. Both checks name
// #70's branch, since a check that names no branch applies only off the branches the checks name.
func TestTheVerificationRouteDecidesAMergedPullRequestBesideAnUnorderedMerge(t *testing.T) {
	t.Parallel()
	r := newVerificationRig(t, gateBranchCheck+"\n"+gateBranchCICheck)
	r.Head(t, 70, gateBranch, apitest.HeadCommit, nil)
	r.Pass(t, "k1", apitest.HeadCommit)
	r.github.Deliver(t, r.repo, apitest.HeadCommit, apitest.CompletedRun(81, "go-checks", "success"))
	want := []string{
		"c1 at " + apitest.HeadCommit + " by ci job go-checks: run go-checks (ci-run:81) in " + r.repo + ", App github-actions",
		"k1 at " + apitest.HeadCommit + " by session ses-implementer (implementer)",
	}
	decided := func(when string) {
		t.Helper()
		answer := readVerification(t, r.handler, "alice", r.repo, 70)
		got := answer.counted("check")
		slices.Sort(got)
		missing := slices.ContainsFunc(answer.Missing, func(m verificationMissing) bool { return m.Kind == "check" })
		if !slices.Equal(got, want) || missing {
			t.Fatalf("%s: %+v; want checks %q counted and no check missing", when, answer, want)
		}
	}
	decided("#70 open")
	merged := time.Now().Add(-time.Minute)
	r.Head(t, 70, gateBranch, apitest.HeadCommit, &merged)
	r.Head(t, 71, gateBranch, apitest.NewHeadCommit, &merged)
	r.Head(t, 72, gateBranch, apitest.HeadCommit, &merged)
	if _, err := api.ServerDepsForTest(r.served).Store.Pool.Exec(t.Context(),
		`update pull_request_heads set merged_at = null, attribution_rule = $2 where repo = $1 and number in (71, 72)`,
		r.repo, delivery.AttributionRuleVersion); err != nil {
		t.Fatalf("leave #71 and #72 merged at no time Dispatch holds: %v", err)
	}
	decided("#70 merged beside #71 and #72, merged at no time Dispatch holds")
}

// TestTheVerificationRouteNamesEachRunOfAMappedCICheck maps c1's job to two jobs, both passed at
// #70's head: the counted result names both runs, its own id and the repository of the commit it
// read, and names no App, as the runs of a mapped result can come from more than one App, and no
// URL, as the check's CI answer names none for two runs.
func TestTheVerificationRouteNamesEachRunOfAMappedCICheck(t *testing.T) {
	t.Parallel()
	const job, unit, race = "test / test", "go / unit", "go / race"
	r := newVerificationRig(t, apitest.CiCheckBlock("c1", `negative_control="`+apitest.CiCheckNegativeControl+`" ci_check="`+job+`"`))
	apitest.StoreCIChecksMap(t, api.ServerDepsForTest(r.served).Store, r.repo, apitest.CiMapCommit, nil, nil, map[string][]string{job: {unit, race}})
	r.github.Deliver(t, r.repo, apitest.HeadCommit, apitest.CompletedRun(62, unit, "success"), apitest.CompletedRun(61, race, "success"))
	answer := readVerification(t, r.handler, "alice", r.repo, 70)
	want := []string{"c1 at " + apitest.HeadCommit + " by ci job " + job + ": run " + unit + " + " + race + " (ci-run:62+61) in " + r.repo}
	if got := answer.counted("check"); !slices.Equal(got, want) || answer.Counted[0].Detail != "pass" {
		t.Fatalf("the decision of #70 with c1 mapped to two passing jobs counted %+v; want %q with the detail pass", answer.Counted, want)
	}
}

// TestTheVerificationRouteNamesTheRepositoryOfACIPassFromAnotherRepository: c1 names a CI job that
// did not run at acme/widgets#70's head, where an agent's pass answers it, and that passed at the
// same commit for the issue's acme/gadgets#9. The CI result counted at #70 names its run, its id
// and acme/gadgets, and no URL, as the check's CI answer at #70 is not that result.
func TestTheVerificationRouteNamesTheRepositoryOfACIPassFromAnotherRepository(t *testing.T) {
	t.Parallel()
	const block, job = "c1", "runme"
	r := newVerificationRig(t, apitest.CiCheckBlock(block, `negative_control="Make the fixture fail." ci_check="`+job+`"`))
	testserver.HoldRole(t, r.handler, r.issue, "tester", "ses-tester")
	r.github.record.Webhook("acme/widgets", apitest.HeadCommit, "lint", 21, "completed", "success", apitest.CiRunCompletedAt)
	if response := testserver.RecordResult(t, r.handler, r.issue, apitest.ResultBody(block, "pass", apitest.HeadCommit, map[string]any{"role": "tester"})); response.Code != http.StatusCreated {
		t.Fatalf("record the agent's result: %d %s", response.Code, response.Body.String())
	}
	r.headIn(t, "acme/gadgets", 9, "legion/GATE-1", apitest.HeadCommit, nil)
	r.github.record.Webhook("acme/gadgets", apitest.HeadCommit, job, 31, "completed", "success", apitest.CiRunCompletedAt)
	answer := readVerification(t, r.handler, "alice", r.repo, 70)
	index := slices.IndexFunc(answer.Counted, func(record verificationCounted) bool {
		return record.Kind == "check" && strings.Contains(record.Source, "(ci-run:31)")
	})
	if index < 0 {
		t.Fatalf("the decision of #70 counted %+v; want the CI result ci-run:31 of acme/gadgets among them", answer.Counted)
	}
	if got := answer.Counted[index]; got.ID != block || !strings.HasPrefix(got.Source, "ci job "+job+": run "+job+" (ci-run:31) in acme/gadgets") || got.Detail != "pass" {
		t.Fatalf("the decision of #70 counted the CI result %+v; want it to name run %s, ci-run:31 and acme/gadgets, with no URL", got, job)
	}
}

// TestTheVerificationRouteDecidesForTheStoredOwnerWhateverTheMergeBotsClaim gives #70, whose
// stored head row names the rig's issue and which no issue links, a merge bot claim whose body names
// another issue, so that the merge bot's claim resolver names the other issue. The decision is the
// rig's issue's, with k1's pass at the head counted, as the claim filters only the merge gate's read.
func TestTheVerificationRouteDecidesForTheStoredOwnerWhateverTheMergeBotsClaim(t *testing.T) {
	t.Parallel()
	r := newVerificationRig(t, gateCheck)
	other := testserver.IssueInRepository(t, r.handler, "OTHER", r.repo, "The issue a pull request's body names")
	r.Pass(t, "k1", apitest.HeadCommit)
	pool := api.ServerDepsForTest(r.served).Store.Pool
	if _, err := pool.Exec(t.Context(), `delete from issue_external_links where issue_key = $1 and url = $2`,
		r.issue, "https://github.com/"+r.repo+"/pull/70"); err != nil {
		t.Fatalf("unlink #70 from %s: %v", r.issue, err)
	}
	if _, err := pool.Exec(t.Context(), `
		insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
		select repo, number, head_sha, event_at, $2, true
		from pull_request_heads where repo = $1 and number = 70`, r.repo, other.Key); err != nil {
		t.Fatal(err)
	}
	var claimed string
	if err := pool.QueryRow(t.Context(), `
		select coalesce(merge_bot_claimed_issue(h), '') from pull_request_heads h where repo = $1 and number = 70`, r.repo).Scan(&claimed); err != nil || claimed != other.Key {
		t.Fatalf("the merge bot's claim resolver names %q for #70 (%v); want %s, so that the merge gate's claim filter leaves #70 out of %s", claimed, err, other.Key, r.issue)
	}
	answer := readVerification(t, r.handler, "alice", r.repo, 70)
	want := []string{"k1 at " + apitest.HeadCommit + " by session ses-implementer (implementer)"}
	if answer.Issue == nil || *answer.Issue != r.issue || !slices.Equal(answer.counted("check"), want) {
		t.Fatalf("#70 with a claim naming %s: %+v; want it decided for %s with k1 counted", other.Key, answer, r.issue)
	}
}

// TestTheVerificationRouteRefusesANumberThePullRequestRowsCannotHold refuses a number above the
// largest integer a pull request row holds, as it refuses one below 1, before any read: the query's
// own bounds refuse both. A request with no number passes those bounds, and the handler's own check
// refuses it (TestTheVerificationRouteRefusesARequestWithNoNumber). The largest such number reads
// the stored heads, which hold none of it.
func TestTheVerificationRouteRefusesANumberThePullRequestRowsCannotHold(t *testing.T) {
	t.Parallel()
	r := newVerificationRig(t, gateCheck)
	for _, number := range []int{0, 2147483648} {
		response := verificationRequest(t, r.handler, "alice", r.repo, number)
		if response.Code != http.StatusBadRequest || apitest.ResponseCode(t, response) != "INVALID_QUERY" ||
			!strings.Contains(response.Body.String(), "number must be an integer from 1 to 2147483647") {
			t.Errorf("number %d: HTTP %d %s; want 400 INVALID_QUERY from the query's bounds", number, response.Code, response.Body.String())
		}
	}
	if response := verificationRequest(t, r.handler, "alice", r.repo, 2147483647); response.Code != http.StatusNotFound || apitest.ResponseCode(t, response) != "NOT_FOUND" {
		t.Errorf("number 2147483647: HTTP %d %s; want 404 NOT_FOUND", response.Code, response.Body.String())
	}
}

// TestTheVerificationRouteRefusesARequestWithNoNumber asks with repo alone, which the query's bounds
// pass, as they require no number: the handler refuses it 400 INVALID_QUERY before it reads the
// setting, so the answer is the same while DISPATCH_VERIFICATION is off and on.
func TestTheVerificationRouteRefusesARequestWithNoNumber(t *testing.T) {
	t.Parallel()
	r := newGateRig(t, gateCheck)
	for _, on := range []bool{false, true} {
		api.ServerDepsForTest(r.served).Verification = on
		response := apitest.DispatchRequest(t, r.handler, http.MethodGet, "/api/v2/verification?"+url.Values{"repo": {r.repo}}.Encode(), nil, "alice")
		if response.Code != http.StatusBadRequest || apitest.ResponseCode(t, response) != "INVALID_QUERY" ||
			!strings.Contains(response.Body.String(), "number must be a positive pull request number (got 0)") {
			t.Errorf("no number with DISPATCH_VERIFICATION on=%t: HTTP %d %s; want 400 INVALID_QUERY from the handler", on, response.Code, response.Body.String())
		}
	}
}

// TestTheVerificationRouteReadsTheStoredHeadBranchAsLegion decides a pull request whose stored head
// branch is its issue's Legion branch as a Legion pull request before any run names it: its design
// gate, its attestations and the daemon's acceptance are required. Once the design gate is open
// and the daemon's acceptance names the head, a plan that records no attesters still holds it.
func TestTheVerificationRouteReadsTheStoredHeadBranchAsLegion(t *testing.T) {
	t.Parallel()
	r := newVerificationRig(t, gateCheck)
	r.Head(t, 70, "legion/"+r.issue, apitest.HeadCommit, nil)
	r.Pass(t, "k1", apitest.HeadCommit)
	answer := readVerification(t, r.handler, "alice", r.repo, 70)
	want := []verificationMissing{
		{Kind: "design_gate", Detail: "the design gate of " + r.issue + " is not open"},
		{Kind: "attestation", Detail: r.issue + " records no plan"},
		{Kind: "acceptance", Detail: "no acceptance names #70"},
	}
	if !answer.LegionPR || answer.Pass || !slices.Equal(answer.Missing, want) || len(answer.counted("check")) != 1 {
		t.Fatalf("the decision on %s's Legion branch = %+v; want a Legion pull request missing %+v with k1 counted", r.issue, answer, want)
	}

	if _, err := api.ServerDepsForTest(r.served).Store.Pool.Exec(t.Context(), `insert into design_gate_publications(issue, published_at, open, open_present)
		values ($1, now(), true, true)`, r.issue); err != nil {
		t.Fatal(err)
	}
	acceptancePlan(t, r, []string{"implementer", "acceptance:owner"}, 1)
	passOwnerAcceptance(t, r, apitest.HeadCommit)
	answer = readVerification(t, r.handler, "alice", r.repo, 70)
	want = []verificationMissing{{Kind: "attestation", Detail: "the plan records no attesters for task a"}}
	gate, accepted := answer.counted("design_gate"), answer.counted("acceptance")
	if !answer.LegionPR || answer.Pass || !slices.Equal(answer.Missing, want) || len(gate) != 1 || len(accepted) != 1 ||
		!strings.Contains(accepted[0], "legion-daemon:GATE") {
		t.Fatalf("with the gate open and the daemon's acceptance: %+v; want the gate and the daemon's acceptance counted and missing %+v", answer, want)
	}
}

func TestTheVerificationReaderUsesTheGatesDesignGateRule(t *testing.T) {
	t.Parallel()
	r := newVerificationRig(t, gateCheck)
	pool := api.ServerDepsForTest(r.served).Store.Pool
	reader := apiMoveDelivery.NewVerificationReader(*api.ServerDepsForTest(r.served))
	for _, row := range []struct {
		name, publish string
		open          bool
	}{
		{name: "no publication"},
		{name: "published open", publish: `insert into design_gate_publications(issue, published_at, open, open_present) values ($1, now(), true, true)`, open: true},
		{name: "published closed", publish: `update design_gate_publications set open = false where issue = $1`},
		{name: "published with no open field", publish: `update design_gate_publications set open = true, open_present = false where issue = $1`},
		{name: "published with a null open", publish: `update design_gate_publications set open = null, open_present = true where issue = $1`},
	} {
		if row.publish != "" {
			if _, err := pool.Exec(t.Context(), row.publish, r.issue); err != nil {
				t.Fatalf("%s: %v", row.name, err)
			}
		}
		open, err := reader.DesignGateOpen(t.Context(), r.issue)
		if err != nil || open != row.open {
			t.Errorf("%s: the design gate reads open=%t (%v); want %t", row.name, open, err, row.open)
		}
	}
}

// TestTheVerificationRouteCountsAPassAtANewHeadOnlyThroughAResultRecordedThere moves the head
// from A, where the check passed, to B: no pass of A counts at B, and an agent's carry recorded at
// B counts there and names A.
func TestTheVerificationRouteCountsAPassAtANewHeadOnlyThroughAResultRecordedThere(t *testing.T) {
	t.Parallel()
	options := testserver.TestServerOptions{}
	options.Verification = true
	r := testserver.NewCarryRigServing(t, apitest.TwoChecks, options)
	r.CarrySourceResult(t, apitest.FormerA, "pass")
	k1 := func(answer verificationAnswer) (counted []string, carriedFrom string, missing bool) {
		for _, record := range answer.Counted {
			if record.Kind == "check" && record.ID != "" && strings.Contains(record.Source, apitest.CarrySession) {
				counted = append(counted, record.Commit)
				if record.Carried != nil {
					carriedFrom = record.Carried.From
				}
			}
		}
		for _, item := range answer.Missing {
			missing = missing || item.Kind == "check" && strings.HasPrefix(item.Detail, "k1 ")
		}
		return counted, carriedFrom, missing
	}
	if counted, _, missing := k1(readVerification(t, r.Handler, "alice", apitest.MarksOwnRepo, 70)); !slices.Equal(counted, []string{apitest.FormerA}) || missing {
		t.Fatalf("at A: k1 counted at %v, missing=%t; want its pass at A counted", counted, missing)
	}
	r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
	if counted, _, missing := k1(readVerification(t, r.Handler, "alice", apitest.MarksOwnRepo, 70)); len(counted) != 0 || !missing {
		t.Fatalf("at B: k1 counted at %v, missing=%t; want no pass of A counted and k1 missing", counted, missing)
	}
	if res := apitest.BearerRequest(t, r.Handler, http.MethodPost, carryWritePath, carryBody(apitest.FormerA, apitest.FormerB)); res.Code != http.StatusCreated {
		t.Fatalf("carry k1 from A to B = HTTP %d %s, want 201", res.Code, res.Body)
	}
	counted, from, missing := k1(readVerification(t, r.Handler, "alice", apitest.MarksOwnRepo, 70))
	if !slices.Equal(counted, []string{apitest.FormerB}) || from != apitest.FormerA || missing {
		t.Fatalf("after the carry: k1 counted at %v carried from %q, missing=%t; want the carry at B, carried from A", counted, from, missing)
	}
	var raw struct {
		Counted []struct {
			Carried map[string]any `json:"carried"`
		} `json:"counted"`
	}
	response := verificationRequest(t, r.Handler, "alice", apitest.MarksOwnRepo, 70)
	if err := json.Unmarshal(response.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode the decision %s: %v", response.Body.String(), err)
	}
	carries := 0
	for _, record := range raw.Counted {
		if record.Carried == nil {
			continue
		}
		carries++
		if keys := slices.Sorted(maps.Keys(record.Carried)); !slices.Equal(keys, []string{"from"}) {
			t.Errorf("a carried record answers %v; want from alone, as nothing fills a conflict worker's answer", record.Carried)
		}
	}
	if carries == 0 {
		t.Fatalf("the decision %s holds no carried record", response.Body.String())
	}
}

// TestTheVerificationRouteTakesTheKnownForkFactAsTheResultsRouteDoes decides #70, whose stored head
// is on the part branch that p1 names, with the checks the merge gate applies to it. From a branch
// of acme/widgets p1 applies. Where the merge bot's claim reads #70's head from a fork, the head
// names no branch of acme/widgets, so w1, the check of the branches no check names, applies instead,
// though the stored head row still names p1's branch.
func TestTheVerificationRouteTakesTheKnownForkFactAsTheResultsRouteDoes(t *testing.T) {
	t.Parallel()
	const partBranch = "legion/GATE-1-p1"
	for _, tc := range []struct{ name, headRepo, applies string }{
		{name: "a branch of the repository", headRepo: "acme/widgets", applies: "p1"},
		{name: "a fork", headRepo: "fork/widgets", applies: "w1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var pulls gatePulls
			r := newGateRigServing(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes.\n:::\n\n"+
				":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes.\n:::\n", pulls.routes())
			api.ServerDepsForTest(r.served).Verification = true
			pulls.Set(70, "feat: change the widget", partBranch, apitest.HeadCommit, tc.headRepo, "Make the part.\n\nDispatch: "+r.issue, time.Now().Add(-time.Hour))
			r.readClaim(t, 70)
			r.Head(t, 70, partBranch, apitest.HeadCommit, nil)
			answer := readVerification(t, r.handler, "alice", r.repo, 70)
			var checks []string
			for _, item := range answer.Missing {
				if item.Kind == "check" {
					checks = append(checks, strings.Fields(item.Detail)[0])
				}
			}
			if !slices.Equal(checks, []string{tc.applies}) || len(answer.counted("check")) != 0 {
				t.Fatalf("#70 from %s: missing checks %q, counted %q; want %s alone missing", tc.headRepo, checks, answer.counted("check"), tc.applies)
			}
			r.Pass(t, tc.applies, apitest.HeadCommit)
			answer = readVerification(t, r.handler, "alice", r.repo, 70)
			if got := answer.counted("check"); len(got) != 1 || !strings.HasPrefix(got[0], tc.applies+" at "+apitest.HeadCommit) {
				t.Fatalf("#70 from %s after a pass of %s: counted checks %q; want that pass alone", tc.headRepo, tc.applies, got)
			}
		})
	}
}

// storedVerification is a row of verification_decisions, the writer's record of a decision.
type storedVerification struct {
	repo    string
	number  int
	head    string
	issue   string
	pass    bool
	legion  bool
	counted []verificationCounted
	missing []verificationMissing
}

// storeVerification writes the row as the writer stores a decision and gives its revision.
func storeVerification(t *testing.T, r gateRig, row storedVerification) int64 {
	t.Helper()
	type storedRecord struct {
		verificationCounted
		ResultID string `json:"result_id,omitempty"`
	}
	records := make([]storedRecord, len(row.counted))
	for index, record := range row.counted {
		records[index] = storedRecord{verificationCounted: record, ResultID: record.resultID}
	}
	counted, err := json.Marshal(records)
	if err != nil {
		t.Fatal(err)
	}
	missing, err := json.Marshal(row.missing)
	if err != nil {
		t.Fatal(err)
	}
	var revision int64
	if err := api.ServerDepsForTest(r.served).Store.Pool.QueryRow(t.Context(), `
		insert into verification_decisions (repo, number, head_sha, issue_key, pass, legion_pr, counted, missing)
		values ($1, $2, $3, $4, $5, $6, $7::jsonb, $8::jsonb) returning revision`,
		row.repo, row.number, row.head, row.issue, row.pass, row.legion, counted, missing).Scan(&revision); err != nil {
		t.Fatalf("store a decision of %s#%d at %s: %v", row.repo, row.number, row.head, err)
	}
	return revision
}

// sameItems reports whether the answer's items are the stored ones, compared as JSON.
func sameItems(t *testing.T, got, want any) bool {
	t.Helper()
	a, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	return string(a) == string(b)
}

// TestTheVerificationRouteAnswersTheNewestStoredDecisionAndAGivenRevision stores two decisions of
// #70, the older at another head, then one of #71 and one of acme/gadgets#70. With no revision the
// route answers #70's newest stored decision as stored, with its revision and its head, whatever the
// live decision says, under any case spelling of the repository; revision=<r> answers that stored
// decision; a revision of another pull request, or one nothing stored, answers 404 NOT_FOUND;
// live=true answers the live decision with revision 0; and revision beside live=true, or a revision
// below 1, answers 400 INVALID_QUERY.
func TestTheVerificationRouteAnswersTheNewestStoredDecisionAndAGivenRevision(t *testing.T) {
	t.Parallel()
	const gadgets = "acme/gadgets"
	r := newVerificationRig(t, gateCheck, gadgets)
	result := r.Pass(t, "k1", apitest.HeadCommit)
	if live := readVerification(t, r.handler, "alice", r.repo, 70); live.Revision != 0 || live.Pass {
		t.Fatalf("precondition: with nothing stored #70 reads %+v; want the live decision, revision 0, failing", live)
	}
	olderCounted := []verificationCounted{{Kind: "check", ID: "k0", Commit: apitest.NewHeadCommit, Source: "ci job former: run 1 (ci-run:1)", Detail: "pass"}}
	olderMissing := []verificationMissing{{Kind: "check", Detail: "k1 reads no result at the head"}}
	older := storeVerification(t, r, storedVerification{repo: r.repo, number: 70, head: apitest.NewHeadCommit, issue: r.issue,
		counted: olderCounted, missing: olderMissing})
	newestCounted := []verificationCounted{
		{Kind: "check", ID: "k1/" + result, resultID: result, Commit: apitest.HeadCommit, Source: "session ses-implementer (implementer)", Detail: "pass"},
		{Kind: "acceptance", ID: "acceptance", Commit: apitest.HeadCommit, Source: "alice through ses-stored", Detail: "accepts #70"},
	}
	newest := storeVerification(t, r, storedVerification{repo: r.repo, number: 70, head: apitest.HeadCommit, issue: r.issue, pass: true,
		counted: newestCounted, missing: []verificationMissing{}})
	otherPull := storeVerification(t, r, storedVerification{repo: r.repo, number: 71, head: apitest.HeadCommit, issue: r.issue,
		counted: []verificationCounted{}, missing: olderMissing})
	otherRepo := storeVerification(t, r, storedVerification{repo: gadgets, number: 70, head: apitest.HeadCommit, issue: r.issue,
		counted: []verificationCounted{}, missing: olderMissing})
	if older >= newest || newest >= otherPull || otherPull >= otherRepo {
		t.Fatalf("revisions %d, %d, %d, %d; want them rising in the order of their writes", older, newest, otherPull, otherRepo)
	}

	for _, repo := range []string{r.repo, "ACME/Widgets"} {
		answer := readVerification(t, r.handler, "alice", repo, 70)
		if answer.Revision != newest || answer.Repo != r.repo || answer.Number != 70 || answer.Head != apitest.HeadCommit ||
			answer.Issue == nil || *answer.Issue != r.issue || !answer.Pass || answer.LegionPR ||
			!sameItems(t, answer.Counted, newestCounted) || answer.Missing == nil || len(answer.Missing) != 0 {
			t.Fatalf("#70 read as %s with no revision = %+v; want the newest stored decision, revision %d, as stored", repo, answer, newest)
		}
	}
	given := readVerificationWith(t, r.handler, "alice", r.repo, 70, url.Values{"revision": {strconv.FormatInt(older, 10)}})
	if given.Revision != older || given.Head != apitest.NewHeadCommit || given.Issue == nil || *given.Issue != r.issue || given.Pass ||
		!sameItems(t, given.Counted, olderCounted) || !sameItems(t, given.Missing, olderMissing) {
		t.Fatalf("#70 at revision=%d = %+v; want that stored decision at %s as stored", older, given, apitest.NewHeadCommit)
	}
	for _, revision := range []int64{otherPull, otherRepo, otherRepo + 1000} {
		response := verificationRequestWith(t, r.handler, "alice", r.repo, 70, url.Values{"revision": {strconv.FormatInt(revision, 10)}})
		if response.Code != http.StatusNotFound || apitest.ResponseCode(t, response) != "NOT_FOUND" {
			t.Errorf("#70 at revision=%d, no decision of #70: HTTP %d %s; want 404 NOT_FOUND", revision, response.Code, response.Body.String())
		}
	}
	live := readVerificationWith(t, r.handler, "alice", r.repo, 70, url.Values{"live": {"true"}})
	if live.Revision != 0 || live.Head != apitest.HeadCommit || live.Pass ||
		!slices.Contains(live.Missing, verificationMissing{Kind: "acceptance", Detail: "no acceptance names #70"}) {
		t.Fatalf("#70 with live=true = %+v; want the live decision, revision 0, missing its acceptance", live)
	}
	for _, query := range []url.Values{
		{"revision": {strconv.FormatInt(older, 10)}, "live": {"true"}},
		{"revision": {"0"}},
	} {
		response := verificationRequestWith(t, r.handler, "alice", r.repo, 70, query)
		if response.Code != http.StatusBadRequest || apitest.ResponseCode(t, response) != "INVALID_QUERY" {
			t.Errorf("#70 with %v: HTTP %d %s; want 400 INVALID_QUERY", query, response.Code, response.Body.String())
		}
	}
}

// TestTheVerificationRouteRedactsAStoredDecisionOfAPrivateProject stores a decision of #70 whose
// records name ids, sessions and details, then makes GATE private to alice. alice reads it by
// revision= as stored. bob, a full member who cannot see GATE, reads it by revision= and as the
// newest: the pull request, head, revision and verdict stay, the issue is null, each counted item
// gives its kind and commit alone and each missing item its kind alone, and the body holds none of
// the stored words.
func TestTheVerificationRouteRedactsAStoredDecisionOfAPrivateProject(t *testing.T) {
	t.Parallel()
	r := newVerificationRig(t, gateCheck)
	result := r.Pass(t, "k1", apitest.HeadCommit)
	counted := []verificationCounted{{Kind: "check", ID: "k1/" + result, resultID: result, Commit: apitest.HeadCommit, Source: "session ses-implementer (implementer)",
		Detail: "pass", Carried: &struct {
			From string `json:"from"`
		}{From: apitest.NewHeadCommit}}}
	missing := []verificationMissing{{Kind: "acceptance", Detail: "no acceptance names #70 in the hidden plan"}}
	revision := storeVerification(t, r, storedVerification{repo: r.repo, number: 70, head: apitest.HeadCommit, issue: r.issue, legion: true,
		counted: counted, missing: missing})
	if _, err := api.ServerDepsForTest(r.served).Store.Pool.Exec(t.Context(),
		`update projects set owner = 'alice', visibility = 'private' where key = 'GATE'`); err != nil {
		t.Fatal(err)
	}
	byRevision := url.Values{"revision": {strconv.FormatInt(revision, 10)}}
	seen := readVerificationWith(t, r.handler, "alice", r.repo, 70, byRevision)
	if seen.Revision != revision || seen.Issue == nil || *seen.Issue != r.issue || !sameItems(t, seen.Counted, counted) || !sameItems(t, seen.Missing, missing) {
		t.Fatalf("alice, who sees GATE, read revision %d as %+v; want it as stored", revision, seen)
	}
	for _, query := range []url.Values{byRevision, nil} {
		response := verificationRequestWith(t, r.handler, "bob", r.repo, 70, query)
		if response.Code != http.StatusOK {
			t.Fatalf("bob read #70 with %v: HTTP %d %s; want 200", query, response.Code, response.Body.String())
		}
		for _, word := range []string{r.issue, result, "ses-implementer", "hidden plan", apitest.NewHeadCommit} {
			if strings.Contains(response.Body.String(), word) {
				t.Errorf("bob read #70 with %v, whose body holds %q: %s", query, word, response.Body.String())
			}
		}
		hidden := readVerificationWith(t, r.handler, "bob", r.repo, 70, query)
		want := []verificationCounted{{Kind: "check", Commit: apitest.HeadCommit}}
		if hidden.Revision != revision || hidden.Repo != r.repo || hidden.Number != 70 || hidden.Head != apitest.HeadCommit ||
			hidden.Issue != nil || hidden.Pass || !hidden.LegionPR || !sameItems(t, hidden.Counted, want) ||
			!slices.Equal(hidden.Missing, []verificationMissing{{Kind: "acceptance"}}) {
			t.Errorf("bob, who does not see GATE, read #70 with %v as %+v; want revision %d with each item's kind, a counted item's commit, and no issue", query, hidden, revision)
		}
	}
}

func TestTheVerificationRouteRedactsAStoredRevisionAfterItsIssueIsDeleted(t *testing.T) {
	t.Parallel()
	r := newVerificationRig(t, gateCheck)
	const issue = "GATE-100"
	pool := api.ServerDepsForTest(r.served).Store.Pool
	if _, err := pool.Exec(t.Context(), `insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, 'GATE', 100, 'Remove the issue after storing a decision', '{"kind":"user","id":"alice"}', 'Z')`, issue); err != nil {
		t.Fatal(err)
	}
	revision := storeVerification(t, r, storedVerification{
		repo: r.repo, number: 70, head: apitest.HeadCommit, issue: issue,
		counted: []verificationCounted{{Kind: "check", ID: "k-private/ci-run:41", Commit: apitest.HeadCommit, Source: "ci job private: run 41 (ci-run:41)", Detail: "pass"}},
		missing: []verificationMissing{{Kind: "acceptance", Detail: "no acceptance in the private plan"}},
	})
	byRevision := url.Values{"revision": {strconv.FormatInt(revision, 10)}}
	before := readVerificationWith(t, r.handler, "bob", r.repo, 70, byRevision)
	if before.Issue == nil || *before.Issue != issue || len(before.Counted) != 1 || before.Counted[0].Source != "ci job private: run 41 (ci-run:41)" {
		t.Fatalf("before deleting %s, bob read %+v; want the issue and the stored check's source", issue, before)
	}
	if _, err := pool.Exec(t.Context(), `update projects set owner = 'alice', visibility = 'private' where key = 'GATE'`); err != nil {
		t.Fatal(err)
	}
	tag, err := pool.Exec(t.Context(), `delete from issues where key = $1`, issue)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("delete %s: %d rows, %v; want 1", issue, tag.RowsAffected(), err)
	}
	after := readVerificationWith(t, r.handler, "bob", r.repo, 70, byRevision)
	if after.Repo != r.repo || after.Number != 70 || after.Head != apitest.HeadCommit || after.Revision != revision || after.Issue != nil ||
		after.Pass || after.LegionPR || !sameItems(t, after.Counted, []verificationCounted{{Kind: "check", Commit: apitest.HeadCommit}}) ||
		!slices.Equal(after.Missing, []verificationMissing{{Kind: "acceptance"}}) {
		t.Fatalf("after deleting %s, bob read %+v; want revision %d with the issue and evidence details redacted", issue, after, revision)
	}
}

// TestTheVerificationRouteAnswersAStoredRevisionAfterThePullRequestClosesUnmerged stores a decision
// of #70 and one of #71, reads #70's by revision= while #70 is open, then closes #70 unmerged. A read
// with no revision now answers 404 NOT_FOUND, so the route sees #70 closed, but the revision= read,
// the link a posted check run gives, answers the same stored decision under any case spelling of the
// repository. #71's revision, or one nothing stored, still answers 404 NOT_FOUND for #70. Once GATE
// is private to alice, alice reads the closed pull request's revision as stored and bob, who cannot
// see GATE, reads it with no issue and none of the stored words.
func TestTheVerificationRouteAnswersAStoredRevisionAfterThePullRequestClosesUnmerged(t *testing.T) {
	t.Parallel()
	r := newVerificationRig(t, gateCheck)
	pool := api.ServerDepsForTest(r.served).Store.Pool
	result := r.Pass(t, "k1", apitest.HeadCommit)
	counted := []verificationCounted{{Kind: "check", ID: "k1/" + result, resultID: result, Commit: apitest.HeadCommit, Source: "session ses-implementer (implementer)", Detail: "pass"}}
	missing := []verificationMissing{{Kind: "acceptance", Detail: "no acceptance names #70 in the closed plan"}}
	revision := storeVerification(t, r, storedVerification{repo: r.repo, number: 70, head: apitest.HeadCommit, issue: r.issue,
		counted: counted, missing: missing})
	otherPull := storeVerification(t, r, storedVerification{repo: r.repo, number: 71, head: apitest.HeadCommit, issue: r.issue,
		counted: []verificationCounted{}, missing: missing})
	byRevision := url.Values{"revision": {strconv.FormatInt(revision, 10)}}
	requireStored := func(when, login, repo string) {
		t.Helper()
		got := readVerificationWith(t, r.handler, login, repo, 70, byRevision)
		if got.Revision != revision || got.Repo != r.repo || got.Number != 70 || got.Head != apitest.HeadCommit ||
			got.Issue == nil || *got.Issue != r.issue || got.Pass || got.LegionPR ||
			!sameItems(t, got.Counted, counted) || !sameItems(t, got.Missing, missing) {
			t.Fatalf("%s read #70 as %s at revision=%d %s = %+v; want that stored decision as stored", login, repo, revision, when, got)
		}
	}
	requireStored("while #70 is open", "alice", r.repo)

	tag, err := pool.Exec(t.Context(), `update pull_request_heads set state = 'closed' where lower(repo) = $1 and number = 70`, r.repo)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("close #70 unmerged: %d rows, %v; want 1", tag.RowsAffected(), err)
	}
	if plain := verificationRequest(t, r.handler, "alice", r.repo, 70); plain.Code != http.StatusNotFound || apitest.ResponseCode(t, plain) != "NOT_FOUND" {
		t.Fatalf("precondition: closed #70 read with no revision: HTTP %d %s; want 404 NOT_FOUND, the route sees #70 closed", plain.Code, plain.Body.String())
	}
	for _, repo := range []string{r.repo, "ACME/Widgets"} {
		requireStored("after #70 closed unmerged", "alice", repo)
	}
	for _, other := range []int64{otherPull, otherPull + 1000} {
		response := verificationRequestWith(t, r.handler, "alice", r.repo, 70, url.Values{"revision": {strconv.FormatInt(other, 10)}})
		if response.Code != http.StatusNotFound || apitest.ResponseCode(t, response) != "NOT_FOUND" ||
			!strings.Contains(response.Body.String(), "stores no decision") {
			t.Errorf("closed #70 at revision=%d, no decision of #70: HTTP %d %s; want 404 NOT_FOUND naming no stored decision", other, response.Code, response.Body.String())
		}
	}

	if _, err := pool.Exec(t.Context(), `update projects set owner = 'alice', visibility = 'private' where key = 'GATE'`); err != nil {
		t.Fatal(err)
	}
	requireStored("after #70 closed and GATE turned private to alice", "alice", r.repo)
	response := verificationRequestWith(t, r.handler, "bob", r.repo, 70, byRevision)
	if response.Code != http.StatusOK {
		t.Fatalf("bob read closed #70 at revision=%d: HTTP %d %s; want 200", revision, response.Code, response.Body.String())
	}
	for _, word := range []string{r.issue, result, "ses-implementer", "closed plan"} {
		if strings.Contains(response.Body.String(), word) {
			t.Errorf("bob read closed #70 at revision=%d, whose body holds %q: %s", revision, word, response.Body.String())
		}
	}
	hidden := readVerificationWith(t, r.handler, "bob", r.repo, 70, byRevision)
	if hidden.Revision != revision || hidden.Head != apitest.HeadCommit || hidden.Issue != nil ||
		!sameItems(t, hidden.Counted, []verificationCounted{{Kind: "check", Commit: apitest.HeadCommit}}) ||
		!slices.Equal(hidden.Missing, []verificationMissing{{Kind: "acceptance"}}) {
		t.Errorf("bob, who does not see GATE, read closed #70 at revision=%d as %+v; want each item's kind, a counted item's commit, and no issue", revision, hidden)
	}
}

func TestTheVerificationRevisionHidesTheSessionOfACrossProjectResult(t *testing.T) {
	t.Parallel()
	r := newVerificationRig(t, gateCheck)
	w := newAPIWriter(t, r.served, "GATE")
	apitest.CreateTestProject(t, r.handler, "VAULT")
	child := apitest.CreatedIssue(t, "create the issue that records the result", apitest.DispatchRequest(t, r.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "VAULT", "title": "Records the passing result", "parent": r.issue, "force": true}, "alice"))
	const session = "ses-private-verification"
	const source = "session " + session + " (implementer)"
	testserver.HoldRole(t, r.handler, child.Key, "implementer", session)
	result := apitest.RecordResultAsSession(t, r.handler, child.Key, session, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil))
	if result.IssueKey != child.Key || result.CheckIssueKey != r.issue {
		t.Fatalf("result recorded on %s against %s, want %s against %s", result.IssueKey, result.CheckIssueKey, child.Key, r.issue)
	}
	w.exec(`update projects set owner = 'alice', visibility = 'private' where key = 'VAULT'`)
	recordAssigneeGateAcceptanceOf(t, r, 70, apitest.HeadCommit)
	requireHidden := func(reply verificationAnswer, revision int64, reader string) {
		t.Helper()
		if reply.Revision != revision || !reply.Pass || reply.Issue == nil || *reply.Issue != r.issue {
			t.Fatalf("%s read %+v, want the passing revision %d of the public issue", reader, reply, revision)
		}
		if checks := reply.counted("check"); !slices.Equal(checks, []string{"k1 at " + apitest.HeadCommit + " by "}) {
			t.Errorf("%s read check provenance %q at revision %d, want the check and commit without the result identifier, session or role", reader, checks, revision)
		}
	}
	requireHidden(readVerificationWith(t, r.handler, "bob", r.repo, 70, url.Values{"live": {"true"}}), 0, "Bob")
	w.pass()
	written := w.revision(70)
	if written == 0 {
		t.Fatal("the writer stored no decision for #70")
	}
	row := storedVerification{repo: r.repo, number: 70, head: apitest.HeadCommit, issue: r.issue, pass: true,
		counted: []verificationCounted{{Kind: "check", ID: "k1", Commit: apitest.HeadCommit, Source: source, Detail: "pass"}},
		missing: []verificationMissing{}}
	legacy := storeVerification(t, r, row)
	ambiguousID := "k1/" + r.Pass(t, "k1", apitest.HeadCommit)
	row.counted[0].ID = ambiguousID
	ambiguous := storeVerification(t, r, row)
	row.counted[0].ID = "k1/" + result.ID
	row.counted[0].resultID = result.ID
	referenced := storeVerification(t, r, row)
	requireHidden(readVerification(t, r.handler, "bob", r.repo, 70), referenced, "Bob")
	w.exec(`update pull_request_heads set state = 'closed' where lower(repo) = $1 and number = 70`, r.repo)
	for _, revision := range []int64{written, referenced} {
		at := url.Values{"revision": {strconv.FormatInt(revision, 10)}}
		requireHidden(readVerificationWith(t, r.handler, "bob", r.repo, 70, at), revision, "Bob")
	}
	at := url.Values{"revision": {strconv.FormatInt(referenced, 10)}}
	alice := readVerificationWith(t, r.handler, "alice", r.repo, 70, at)
	if checks := alice.counted("check"); !slices.Equal(checks, []string{"k1/" + result.ID + " at " + apitest.HeadCommit + " by " + source}) {
		t.Errorf("Alice read check provenance %q, want the source because she sees both projects", checks)
	}
	legacyAt := url.Values{"revision": {strconv.FormatInt(legacy, 10)}}
	requireHidden(readVerificationWith(t, r.handler, "alice", r.repo, 70, legacyAt), legacy, "Alice")
	ambiguousAt := url.Values{"revision": {strconv.FormatInt(ambiguous, 10)}}
	reply := readVerificationWith(t, r.handler, "bob", r.repo, 70, ambiguousAt)
	if checks := reply.counted("check"); !slices.Equal(checks, []string{ambiguousID + " at " + apitest.HeadCommit + " by "}) {
		t.Errorf("Bob read %q for a legacy block ID ending in a visible result's UUID, want the block ID preserved and no source", checks)
	}
}

func TestTheVerificationRouteRedactsARevisionWrittenAfterAccessWasRevoked(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	gate := storetest.NewStatementGate()
	r := newGateRigWith(t, gateCheck, nil, func(options *testserver.TestServerOptions) {
		options.Store = apitest.TracePublicSocketStore(t, database, gate)
		options.Verification = true
	})
	apitest.SeedExec(t, database, "make the deciding project private",
		`update projects set owner = 'alice', visibility = 'private' where key = 'GATE'`)
	apitest.SeedExec(t, database, "give Bob access to the deciding project", `
		insert into project_access (project_key, principal_kind, principal, added_by)
		values ('GATE', 'person', 'bob', '{"kind":"user","id":"alice"}')`)
	row := storedVerification{repo: r.repo, number: 70, head: apitest.HeadCommit, issue: r.issue,
		counted: []verificationCounted{},
		missing: []verificationMissing{{Kind: "check", Detail: "initial private details"}}}
	initial := storeVerification(t, r, row)
	if before := readVerification(t, r.handler, "bob", r.repo, 70); before.Revision != initial || before.Issue == nil ||
		!slices.Equal(before.Missing, row.missing) {
		t.Fatalf("before revocation Bob read %+v, want initial revision %d with private details", before, initial)
	}
	var newest int64
	gate.Arm(func(query pgx.TraceQueryStartData) bool {
		return strings.Contains(query.SQL, "from verification_decisions") && len(query.Args) >= 3 &&
			query.Args[0] == r.repo && query.Args[1] == 70
	}, func(ctx context.Context, _ *pgx.Conn) {
		if tag, err := database.Pool.Exec(ctx, `
			delete from project_access where project_key = 'GATE' and principal_kind = 'person' and principal = 'bob'`); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("revoke Bob's grant before the decision query: %v (%v)", tag, err)
		}
		row.missing[0].Detail = "written after the revocation"
		newest = storeVerification(t, r, row)
	})
	got := readVerification(t, r.handler, "bob", r.repo, 70)
	if newest <= initial || got.Revision != newest {
		t.Fatalf("the request read revision %d, want the new revision %d committed after revocation (initial %d)", got.Revision, newest, initial)
	}
	if got.Issue != nil || !slices.Equal(got.Missing, []verificationMissing{{Kind: "check"}}) {
		t.Errorf("Bob's in-flight request read revision %d with issue %v and missing items %+v, want no issue and only the missing item's kind", got.Revision, got.Issue, got.Missing)
	}
}
