//go:build testhooks

// Every reader of a parent's pull request answers one check alike at its head: the results route,
// whose subject's basis names the parent's pull request, the check states settler, which publishes
// at the head's commit repository (the fork), and the merge gate (planB.md, "Test matrix
// (readers)", under main's naming of a head by its commit repository).
package checks_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	apiMoveDelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
)

type parentEachHeadAnswer struct {
	Checks []parentEachHeadCheck `json:"checks"`
}

type parentEachHeadCheck struct {
	BlockID    string `json:"block_id"`
	PassStands struct {
		Answer   string                  `json:"answer"`
		Reason   string                  `json:"reason"`
		Roles    []string                `json:"roles"`
		Results  []string                `json:"results"`
		Subjects []parentEachHeadSubject `json:"subjects"`
	} `json:"pass_stands"`
}

type parentEachHeadSubject struct {
	Basis struct {
		Kind        string `json:"kind"`
		Commit      string `json:"commit"`
		PullRequest *int   `json:"pull_request"`
		Merged      bool   `json:"merged"`
		Repo        string `json:"repo"`
	} `json:"basis"`
	Answer  string          `json:"answer"`
	Reason  string          `json:"reason"`
	Roles   []string        `json:"roles"`
	Results []string        `json:"results"`
	CI      json.RawMessage `json:"ci"`
}

const (
	matrixFork   = "acme/widgets"
	matrixParent = "acme-upstream/widgets"
	matrixThird  = "acme/third"
)

type parentMatrixRig struct {
	*testserver.CheckStatesRig
	route  http.Handler
	served *api.ServerForTest
	gate   *apiMoveDelivery.GateReader
}

func newParentMatrixRig(t *testing.T, verification string) *parentMatrixRig {
	t.Helper()
	rig := testserver.NewCheckStatesRig(t, verification)
	route, served := newRouteServerServed(t, rig)
	return &parentMatrixRig{CheckStatesRig: rig, route: route, served: served, gate: apiMoveDelivery.NewGateReader(*api.ServerDepsForTest(served), nil)}
}

type matrixShape struct {
	name     string
	headRepo string
	readVia  string
}

var matrixShapes = []matrixShape{
	{"installed", matrixFork, ""},
	{"uninstalled", matrixFork, matrixFork},
	{"uninstalled-legacy", "", matrixFork},
}

func (s matrixShape) installed() bool { return s.readVia == "" }

type matrixHolder struct {
	name       string
	attributed bool
	issueRepo  string
}

var matrixHolders = []matrixHolder{
	{"attributed, issue in the fork", true, matrixFork},
	{"linked, issue in the fork", false, matrixFork},
	{"linked, issue in a third repository", false, matrixThird},
	{"issue in the parent, which links the pull request", false, matrixParent},
}

type matrixResult struct {
	id, name   string
	commitRepo string
	ci         bool
}

var matrixResults = []matrixResult{
	{"rf", "pass with commit_repo the fork", matrixFork, false},
	{"rp", "pass with commit_repo the parent", matrixParent, false},
	{"rn", "pass with no commit_repo", "", false},
	{"rc", "a derived CI result", "", true},
}

type matrixScope struct {
	id, name   string
	attributes string
	applies    bool
	ciRepo     string
}

var matrixScopes = []matrixScope{
	{"sf", "ci_repo the fork", ` ci_repo="` + matrixFork + `"`, true, matrixFork},
	{"sp", "ci_repo the parent", ` ci_repo="` + matrixParent + `"`, true, matrixParent},
	{"sn", "no ci_repo", "", true, ""},
	{"bf", `branches="acme/widgets:fix"`, ` branches="` + matrixFork + `:fix"`, true, ""},
	{"bp", `branches="acme-upstream/widgets:fix"`, ` branches="` + matrixParent + `:fix"`, false, ""},
	{"bu", `branches="fix"`, ` branches="fix"`, false, ""},
}

func matrixCheckID(result matrixResult, scope matrixScope) string { return result.id + scope.id }

var matrixScopeGroups = [][]matrixScope{matrixScopes[:3], matrixScopes[3:]}

func matrixVerification(scopes []matrixScope) string {
	var blocks []string
	for _, result := range matrixResults {
		for _, scope := range scopes {
			attributes := apitest.CiCheckOrdinary + scope.attributes
			if result.ci {
				attributes += ` ci_check="` + apitest.CheckStatesJob + `"`
			}
			blocks = append(blocks, apitest.CheckStatesBlock(matrixCheckID(result, scope), attributes, fmt.Sprintf("The server answers %s under %s.", result.name, scope.name)))
		}
	}
	return strings.Join(blocks, "\n")
}

type matrixAnswers struct {
	route, settler, gate string
}

func routeLine(subject *parentEachHeadSubject, answer, reason string) string {
	if subject == nil {
		return "none " + answer + "/" + reason
	}
	got := stateAt{state: subject.Answer, reason: subject.Reason, roles: subject.Roles}
	if len(subject.CI) > 0 && string(subject.CI) != "null" {
		var ci struct {
			Case string `json:"case"`
		}
		_ = json.Unmarshal(subject.CI, &ci)
		got.ciCase = ci.Case
	}
	return "subject " + stateLine(got)
}

func stateLine(state stateAt) string {
	roles := slices.Sorted(slices.Values(state.roles))
	return fmt.Sprintf("%s/%s ci_case %q roles %v", state.state, state.reason, state.ciCase, roles)
}

func (r *parentMatrixRig) readAll(t *testing.T) map[string]matrixAnswers {
	t.Helper()
	response := apitest.DispatchRequest(t, r.route, http.MethodGet, "/api/v1/issues/"+r.Issue+"/results", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s: status=%d body=%s", r.Issue, response.Code, response.Body.String())
	}
	var read parentEachHeadAnswer
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode the results of %s: %v", r.Issue, err)
	}
	gate, gateErr := r.gate.ResultsAt(t.Context(), r.Issue, apitest.EachHeadH1, matrixParent, "main", 70)
	answers := map[string]matrixAnswers{}
	for _, check := range read.Checks {
		var at *parentEachHeadSubject
		for index := range check.PassStands.Subjects {
			subject := &check.PassStands.Subjects[index]
			if subject.Basis.Commit == apitest.EachHeadH1 && strings.EqualFold(subject.Basis.Repo, matrixParent) {
				at = subject
			}
		}
		var answer matrixAnswers
		answer.route = routeLine(at, check.PassStands.Answer, check.PassStands.Reason)
		answer.settler = "none"
		if row, held := apitest.PublishedRow(t, r.Database, r.Issue, matrixFork, apitest.EachHeadH1, check.BlockID); held {
			answer.settler = "state " + stateLine(stateAt{row.State, row.Reason, row.CiCase, row.Roles})
		}
		switch {
		case gateErr != nil:
			answer.gate = "error"
		case slices.Contains(gate.Failing, check.BlockID):
			answer.gate = "failing"
		default:
			answer.gate = "not failing"
		}
		answers[check.BlockID] = answer
	}
	return answers
}

func matrixWant(shape matrixShape, holder matrixHolder, result matrixResult, scope matrixScope) matrixAnswers {
	gateOf := func(state stateAt) string {
		if !scope.applies || state.state == "yes" {
			return "not failing"
		}
		return "failing"
	}
	if holder.issueRepo == matrixParent {
		route := "none no/"
		if strings.HasPrefix(scope.id, "b") {
			route += "no_pull_request_on_branches"
		}
		gate := gateOf(matrixHeldState(shape, holder, result, scope))
		switch matrixCheckID(result, scope) {
		case "rnsn", "rnbf":
			gate = "not failing"
		}
		return matrixAnswers{route: route, settler: "none", gate: gate}
	}
	if !scope.applies {
		return matrixAnswers{route: "none no/no_pull_request_on_branches", settler: "none", gate: "not failing"}
	}
	state := matrixHeldState(shape, holder, result, scope)
	return matrixAnswers{route: "subject " + stateLine(state), settler: "state " + stateLine(state), gate: gateOf(state)}
}

func matrixHeldState(shape matrixShape, holder matrixHolder, result matrixResult, scope matrixScope) stateAt {
	if result.ci {
		switch {
		case shape.installed() && scope.ciRepo == matrixFork:
			return stateAt{state: "no", reason: "fail", ciCase: apiMoveDelivery.CiCaseFailureForTest}
		case !shape.installed() && scope.ciRepo == matrixParent:
			return stateAt{state: "unknown", reason: "read_failed", ciCase: string(checkkit.CiCaseReadFailed)}
		}
		return stateAt{state: "yes", ciCase: "success", roles: []string{core.CiResultRoleForTest}}
	}
	// A recorded result stands at the head where it names the head's commit repository, the fork,
	// or names the parent for an issue of the fork that holds the parent's pull request it does not
	// link (parentReadThroughOwn), or names the parent the issue links, as the results writer names a
	// result there (linkedParentHeadRecorded), under a ci_repo of the parent or none; under a ci_repo
	// of the parent it stands nowhere else, since the head is named by its commit repository.
	resultRepo := result.commitRepo
	if resultRepo == "" {
		resultRepo = holder.issueRepo
	}
	switch {
	case !holder.attributed && holder.issueRepo != matrixParent && result.commitRepo == matrixParent && scope.ciRepo != matrixFork:
		return routeYes
	case scope.ciRepo == matrixParent:
		return routeNoResult
	case resultRepo == matrixFork, resultRepo == matrixParent && holder.attributed && holder.issueRepo == matrixFork:
		return routeYes
	}
	return routeNoResult
}

func (r *parentMatrixRig) seedParentHead(t *testing.T, shape matrixShape, holder matrixHolder) {
	t.Helper()
	testserver.SetDefaultRepository(t, r.Handler, apitest.CiJobProject, holder.issueRepo)
	issue := ""
	if holder.attributed {
		issue = r.Issue
	} else {
		r.Exec(t, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
			r.Issue, "https://github.com/"+matrixParent+"/pull/70")
	}
	apitest.WriteHead(t, r.Database, matrixParent, 70, apitest.EachHeadH1, "open", issue)
	r.Exec(t, `update pull_request_heads set head_ref = 'fix', head_repo = nullif($1, ''), head_repo_id = case when $1 = '' then null else 4242 end,
		read_via = nullif($2, '') where repo = $3 and number = 70`, shape.headRepo, shape.readVia, matrixParent)
}

func (r *parentMatrixRig) seedCI(shape matrixShape) {
	if shape.installed() {
		r.Ci.Webhook(matrixParent, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
		r.Ci.Webhook(matrixFork, apitest.EachHeadH1, apitest.CheckStatesJob, 902, "completed", "failure", apitest.CiRunCompletedAt)
		return
	}
	r.Ci.Webhook(matrixFork, apitest.EachHeadH1, apitest.CheckStatesJob, 902, "completed", "success", apitest.CiRunCompletedAt)
}

func (r *parentMatrixRig) seedResults(t *testing.T, scopes []matrixScope) {
	t.Helper()
	for _, result := range matrixResults {
		if result.ci {
			continue
		}
		for _, scope := range scopes {
			storedResult(t, r.CheckStatesRig, matrixCheckID(result, scope), "tester", "pass", apitest.EachHeadH1, result.commitRepo)
		}
	}
}

func (r *parentMatrixRig) settle(t *testing.T) {
	t.Helper()
	r.Owe(t, r.Issue)
	testserver.SettleOwed(t, r.CheckStatesRig)
}

// TestEveryReaderAgreesAtAParentPullRequestsHead: 3 parents × 4 holders × 4 results × 6 scopes × 2
// in_repo shapes, 576 cases, each read from the results route, the settler and the gate, which must
// each answer the case's want (matrixWant). One rig holds the 12 checks of a parent, holder, in_repo
// shape and scope group (matrixScopeGroups). The two cases planB.md names as the controls that fail at the base are
// "installed/attributed, issue in the fork/rnsn/fork head, no claim" and
// "installed/linked, issue in a third repository/rfbf/fork head, no claim".
func TestEveryReaderAgreesAtAParentPullRequestsHead(t *testing.T) {
	t.Parallel()
	for group, scopes := range matrixScopeGroups {
		verification := matrixVerification(scopes)
		for _, shape := range matrixShapes {
			for _, holder := range matrixHolders {
				for _, claim := range []bool{false, true} {
					inRepo := "fork head, no claim"
					if claim {
						inRepo = "claim false"
					}
					t.Run(fmt.Sprintf("%s/%s/%s/scopes %d", shape.name, holder.name, inRepo, group), func(t *testing.T) {
						t.Parallel()
						rig := newParentMatrixRig(t, verification)
						rig.seedParentHead(t, shape, holder)
						if claim {
							rig.Exec(t, `insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
							values ($1, 70, $2, now(), '', false)`, matrixParent, apitest.EachHeadH1)
						}
						rig.seedCI(shape)
						rig.seedResults(t, scopes)
						rig.settle(t)
						answers := rig.readAll(t)
						for _, result := range matrixResults {
							for _, scope := range scopes {
								check := matrixCheckID(result, scope)
								want := matrixWant(shape, holder, result, scope)
								got, read := answers[check]
								if !read {
									t.Errorf("%s (%s, %s): the results route holds no check %s", check, result.name, scope.name, check)
									continue
								}
								for _, reader := range []struct{ name, got, want string }{
									{"the results route", got.route, want.route},
									{"the settler", got.settler, want.settler},
									{"the gate", got.gate, want.gate},
								} {
									if reader.got != reader.want {
										t.Errorf("%s (%s, %s): %s answers %q, want %q", check, result.name, scope.name, reader.name, reader.got, reader.want)
									}
								}
							}
						}
					})
				}
			}
		}
	}
}

// TestEveryReaderAgreesAtAParentPullRequestsHeadInItsOtherShapes: the matrix's other shapes, each a
// named case on the same rig and readers (planB.md, "Test matrix", its second table).
func TestEveryReaderAgreesAtAParentPullRequestsHeadInItsOtherShapes(t *testing.T) {
	t.Parallel()
	ciCheck := apitest.CiCheckOrdinary + ` ci_check="` + apitest.CheckStatesJob + `"`
	success := stateAt{state: "yes", ciCase: "success", roles: []string{core.CiResultRoleForTest}}
	failure := stateAt{state: "no", reason: "fail", ciCase: apiMoveDelivery.CiCaseFailureForTest}
	seedTwo := func(t *testing.T, rig *parentMatrixRig, low int) {
		t.Helper()
		testserver.SetDefaultRepository(t, rig.Handler, apitest.CiJobProject, matrixFork)
		apitest.WriteHead(t, rig.Database, matrixFork, low, apitest.EachHeadH1, "open", rig.Issue)
		apitest.WriteHead(t, rig.Database, matrixParent, 70, apitest.EachHeadH1, "open", rig.Issue)
		rig.Exec(t, `update pull_request_heads set head_ref = 'fix' where repo = $1 and number = $2`, matrixFork, low)
		rig.Exec(t, `update pull_request_heads set head_ref = 'fix', head_repo = $1, head_repo_id = 4242 where repo = $2 and number = 70`, matrixFork, matrixParent)
		rig.Ci.Webhook(matrixParent, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
		rig.Ci.Webhook(matrixFork, apitest.EachHeadH1, apitest.CheckStatesJob, 902, "completed", "failure", apitest.CiRunCompletedAt)
	}
	everyReader := func(t *testing.T, rig *parentMatrixRig, check string, want stateAt, keys ...string) {
		t.Helper()
		rig.settle(t)
		for _, key := range keys {
			row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, key, apitest.EachHeadH1, check)
			if !held || !(stateAt{row.State, row.Reason, row.CiCase, row.Roles}).same(want) {
				t.Errorf("the settler publishes %s at %s@%.7s %+v (held %v), want %s", check, key, apitest.EachHeadH1, row, held, want)
			}
			if row.State == "conflicted" {
				t.Errorf("the settler publishes %s conflicted at %s", check, key)
			}
		}
		subjects := routeSubjects(t, rig.route, rig.Issue, check, matrixFork)
		for key, subject := range subjects {
			if strings.HasSuffix(key, "@"+apitest.EachHeadH1) && !subject.same(want) {
				t.Errorf("the results route answers %s at %s %s, want %s", check, key, subject, want)
			}
		}
		gate, err := rig.gate.ResultsAt(t.Context(), rig.Issue, apitest.EachHeadH1, matrixParent, "main", 70)
		if err != nil {
			t.Fatalf("the gate's read at the parent's #70: %v", err)
		}
		// The gate reads its own pull request's CI record at its commit (gateRow): #70's, the parent's
		// success, whichever record the route and the settler choose for the issue.
		if slices.Contains(gate.Failing, check) {
			t.Errorf("the gate at #70 lists %s failing, want #70's own record's success", check)
		}
	}
	t.Run("two pull requests at one commit, opposite records", func(t *testing.T) {
		t.Parallel()
		rig := newParentMatrixRig(t, apitest.CheckStatesBlock("k3", ciCheck, "CI builds the server."))
		seedTwo(t, rig, 5)
		everyReader(t, rig, "k3", failure, matrixFork)
	})
	t.Run("the same with #5 replaced by #90", func(t *testing.T) {
		t.Parallel()
		rig := newParentMatrixRig(t, apitest.CheckStatesBlock("k3", ciCheck, "CI builds the server."))
		seedTwo(t, rig, 90)
		everyReader(t, rig, "k3", failure, matrixFork)
	})
	t.Run("a former head of the lower number", func(t *testing.T) {
		t.Parallel()
		rig := newParentMatrixRig(t, apitest.CheckStatesBlock("k3", ciCheck, "CI builds the server."))
		seedTwo(t, rig, 5)
		apitest.WriteHead(t, rig.Database, matrixFork, 5, eachHeadH2, "open", rig.Issue)
		rig.Exec(t, `insert into pull_request_former_heads (repo, number, head_sha, event_at) values ($1, 5, $2, now())`, matrixFork, apitest.EachHeadH1)
		everyReader(t, rig, "k3", success, matrixFork)
	})
	t.Run("two checks, Table B rows B6 and B20", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct{ name, attributes string }{
			{"B6", ` branches="fix" ci_repo="` + matrixFork + `"`},
			{"B20", ` branches="` + matrixFork + `:fix" ci_repo="` + matrixThird + `"`},
		} {
			rig := newParentMatrixRig(t, apitest.CheckStatesBlock("p", apitest.CiCheckOrdinary+row.attributes, "The server answers.")+"\n"+
				apitest.CheckStatesBlock("w", apitest.CiCheckOrdinary, "The server answers again."))
			testserver.SetDefaultRepository(t, rig.Handler, apitest.CiJobProject, matrixFork)
			apitest.WriteHead(t, rig.Database, matrixParent, 70, apitest.EachHeadH1, "open", rig.Issue)
			rig.Exec(t, `update pull_request_heads set head_ref = 'fix', head_repo = $1, head_repo_id = 4242 where repo = $2 and number = 70`, matrixFork, matrixParent)
			storedResult(t, rig.CheckStatesRig, "p", "tester", "pass", apitest.EachHeadH1, matrixFork)
			storedResult(t, rig.CheckStatesRig, "w", "tester", "pass", apitest.EachHeadH1, matrixFork)
			rig.settle(t)
			answers := rig.readAll(t)
			if got := answers["p"]; got.settler != "none" || got.gate != "not failing" || !strings.HasPrefix(got.route, "none ") {
				t.Errorf("%s: check p answers %+v, want it not applying in every reader", row.name, got)
			}
			if got := answers["w"]; got.settler != "state "+stateLine(routeYes) || got.gate != "not failing" || got.route != "subject "+stateLine(routeYes) {
				t.Errorf("%s: check w answers %+v, want its pass standing in every reader", row.name, got)
			}
		}
	})
	t.Run("a former head", func(t *testing.T) {
		t.Parallel()
		rig := newParentMatrixRig(t, apitest.CheckStatesTwoChecks)
		testserver.SetDefaultRepository(t, rig.Handler, apitest.CiJobProject, matrixFork)
		apitest.WriteHead(t, rig.Database, matrixParent, 70, eachHeadH2, "open", rig.Issue)
		rig.Exec(t, `update pull_request_heads set head_repo = $1, head_repo_id = 4242 where repo = $2 and number = 70`, matrixFork, matrixParent)
		rig.Exec(t, `insert into pull_request_former_heads (repo, number, head_sha, event_at) values ($1, 70, $2, now())`, matrixParent, apitest.EachHeadH1)
		storedResult(t, rig.CheckStatesRig, "k1", "tester", "pass", apitest.EachHeadH1, matrixFork)
		rig.settle(t)
		if row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, matrixFork, apitest.EachHeadH1, "k1"); !held || row.State != "yes" {
			t.Errorf("the settler publishes k1 at the former head %+v (held %v), want yes", row, held)
		}
	})
	t.Run("a merged head", func(t *testing.T) {
		t.Parallel()
		rig := newParentMatrixRig(t, apitest.CheckStatesTwoChecks)
		testserver.SetDefaultRepository(t, rig.Handler, apitest.CiJobProject, matrixFork)
		apitest.WriteHead(t, rig.Database, matrixParent, 70, apitest.EachHeadH1, "merged", rig.Issue)
		rig.Exec(t, `update pull_request_heads set head_repo = $1, head_repo_id = 4242 where repo = $2 and number = 70`, matrixFork, matrixParent)
		storedResult(t, rig.CheckStatesRig, "k1", "tester", "pass", apitest.EachHeadH1, matrixFork)
		subjects := routeSubjects(t, rig.route, rig.Issue, "k1", matrixFork)
		if subject, held := subjects[matrixParent+"@"+apitest.EachHeadH1]; !held || subject.state != "yes" {
			t.Errorf("the results route answers k1 at the merged head %s (held %v), want yes", subject, held)
		}
	})
}
