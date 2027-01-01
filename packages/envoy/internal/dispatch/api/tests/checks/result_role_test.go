//go:build testhooks

package checks_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

type roleAnswer struct {
	Result       displaymodel.CheckResult `json:"result"`
	Line         string                   `json:"line"`
	RoleNotice   string                   `json:"role_notice"`
	RoleNotTaken string                   `json:"role_not_taken"`
}

func roleIssue(t *testing.T, handler http.Handler, holders []issues.IssueRoleHolderForTest) string {
	t.Helper()
	issue := apitest.CreateInteractionIssue(t, handler, "ACME", "Role of a result", "A spec\n")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)
	testserver.PublishRoleHolders(t, handler, issue.Key, holders)
	return issue.Key
}

func recordAs(t *testing.T, handler http.Handler, issue, session string, body map[string]any) roleAnswer {
	t.Helper()
	var response *httptest.ResponseRecorder
	if session == "" {
		response = apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/results", body, "alice")
	} else {
		body["actor"] = map[string]any{"kind": "session", "id": session}
		response = apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/results", body)
	}
	if response.Code != http.StatusCreated {
		t.Fatalf("record a result on %s as %q: status=%d body=%s", issue, session, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[roleAnswer](t, response)
}

func unnamed(check, verdict, commit string) map[string]any {
	body := apitest.ResultBody(check, verdict, commit, nil)
	delete(body, "role")
	return body
}

func named(check, verdict, commit, role string) map[string]any {
	body := unnamed(check, verdict, commit)
	body["role"] = role
	return body
}

const noRoleLine = "recorded with no role of the issue."

// A session that holds a role records with no role named, and the stored role is its own. It
// names that role, and the result is stored the same, with a notice that a later release refuses
// a named role and no role_not_taken.
func TestTheStoredRoleIsTheRoleTheSessionHolds(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := roleIssue(t, handler, []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-tester"}})

	plain := recordAs(t, handler, issue, "ses-tester", unnamed("k1", "pass", apitest.HeadCommit))
	if plain.Result.Role != "tester" || plain.Result.Session != "ses-tester" {
		t.Fatalf("the tester's session named no role: stored role %q as %q, want tester as ses-tester", plain.Result.Role, plain.Result.Session)
	}
	if !strings.Contains(plain.Line, "recorded by tester.") || plain.RoleNotice != "" || plain.RoleNotTaken != "" {
		t.Fatalf("the answer to a call that named no role = %+v, want the line recorded by tester and no notice", plain)
	}

	held := recordAs(t, handler, issue, "ses-tester", named("k1", "pass", apitest.HeadCommit, "tester"))
	if held.Result.Role != "tester" {
		t.Fatalf("the tester's session named tester: stored role %q, want tester", held.Result.Role)
	}
	if held.RoleNotice == "" || held.RoleNotTaken != "" {
		t.Fatalf("the answer to a call that named the held role: role_notice %q, role_not_taken %q, want a notice and none", held.RoleNotice, held.RoleNotTaken)
	}
}

// A session that holds no role, one that holds another role, and a person each name tester, and
// none is stored as tester: each gets the role it holds, or none. The answer names the role it
// did not take, and to a session it stored with no role it says to record again once the daemon's
// roles arrive. Dispatch counts and logs each write that named a role, by whether it was held.
// This is not the refusal of a named role, which a later change of dispatch://INFRA-3994 makes.
func TestANamedRoleThatTheSessionDoesNotHoldIsNotTaken(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Metrics: registry})
	issue := roleIssue(t, handler, []issues.IssueRoleHolderForTest{
		{Role: "implementer", Session: "ses-impl"},
		{Role: "tester", Session: "ses-tester"},
	})

	for _, recorder := range []struct {
		session, held string
	}{
		{session: "ses-none", held: ""},
		{session: "ses-impl", held: "implementer"},
		{session: "", held: ""},
	} {
		answer := recordAs(t, handler, issue, recorder.session, named("k1", "pass", apitest.HeadCommit, "tester"))
		if answer.Result.Role != recorder.held {
			t.Errorf("caller %q, which holds role %q of %s, named tester: stored role %q, want %q",
				recorder.session, recorder.held, issue, answer.Result.Role, recorder.held)
		}
		if answer.RoleNotTaken != "tester" {
			t.Errorf("caller %q: role_not_taken %q, want tester", recorder.session, answer.RoleNotTaken)
		}
		if answer.RoleNotice == "" {
			t.Errorf("caller %q: no role_notice", recorder.session)
		}
	}
	recordAs(t, handler, issue, "ses-tester", named("k1", "pass", apitest.HeadCommit, "tester"))
	recordAs(t, handler, issue, "ses-tester", unnamed("k1", "pass", apitest.HeadCommit))

	scraped := apitest.Scrape(t, registry)
	for _, want := range []string{
		issues.ResultRolesNamedMetricForTest + `{held="no"} 3`,
		issues.ResultRolesNamedMetricForTest + `{held="yes"} 1`,
	} {
		if !strings.Contains(scraped, want) {
			t.Errorf("the metrics hold no line %q: %s", want, scraped)
		}
	}
}

// A session that holds no role records its result with no role: the stored role is the empty
// string, the answer carries the stored row's role and session (which the command prints) and
// says that the session is not among the issue's role holders and when to record again, the
// pull-request body line says the result was recorded with no role of the issue, and the read says
// that a pass of a session with no role stands, in no_role and not as a role named "". A person's
// result is stored with no role too, and its answer says nothing of a role.
func TestASessionWithNoRoleRecordsItsResultWithNoRole(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := roleIssue(t, handler, []issues.IssueRoleHolderForTest{})

	answer := recordAs(t, handler, issue, "ses-none", unnamed("k1", "pass", apitest.HeadCommit))
	if answer.Result.Role != "" || answer.Result.Session != "ses-none" {
		t.Fatalf("a session with no role: stored role %q as %q, want no role as ses-none", answer.Result.Role, answer.Result.Session)
	}
	if !strings.Contains(answer.Line, noRoleLine) {
		t.Fatalf("the line = %q, want it to say %q", answer.Line, noRoleLine)
	}
	if answer.RoleNotice == "" || answer.RoleNotTaken != "" {
		t.Fatalf("a session with no role that named none got role_notice %q, role_not_taken %q, want a notice and none", answer.RoleNotice, answer.RoleNotTaken)
	}
	if person := recordAs(t, handler, issue, "", unnamed("k1", "pass", apitest.HeadCommit)); person.Result.Role != "" || person.RoleNotice != "" {
		t.Fatalf("a person's result: stored role %q, role_notice %q, want no role and no notice", person.Result.Role, person.RoleNotice)
	}

	stands := apitest.CheckOf(t, readResultsAt(t, handler, issue, apitest.HeadCommit), "k1").PassStands
	if stands.Answer != model.PassStandsYes || !stands.NoRole || len(stands.Roles) != 0 {
		t.Fatalf("k1 at %s reads %+v, want yes from a session with no role, and no role named", apitest.HeadCommit, stands)
	}
}

// The dry run prints the line the record would answer, so it names the role the session holds,
// not the one the body names.
// If this test fails because it is brittle, delete it.
func TestTheDryRunPrintsTheRoleTheSessionHolds(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := roleIssue(t, handler, []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-tester"}})
	for _, each := range []struct{ session, want string }{
		{session: "ses-tester", want: "recorded by tester."},
		{session: "ses-none", want: noRoleLine},
	} {
		body := named("k1", "pass", apitest.HeadCommit, "implementer")
		body["actor"] = map[string]any{"kind": "session", "id": each.session}
		response := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/results/dry-run", body)
		if response.Code != http.StatusOK {
			t.Fatalf("the dry run as %s: status=%d body=%s", each.session, response.Code, response.Body.String())
		}
		if line := apitest.DecodeBody[issues.CheckResultDryRunForTest](t, response).Line; !strings.Contains(line, each.want) {
			t.Fatalf("the dry run as %s that named implementer printed %q, want %q", each.session, line, each.want)
		}
	}
}

// The role comes from the recording issue, not the check's issue: a child's implementer records
// its parent's check on the child as implementer, and the parent's tester records on the child,
// where it holds no role, with no role.
func TestAChildsSessionRecordsAParentsCheckUnderItsRoleOnTheChild(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	parent := roleIssue(t, handler, []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-parent"}})
	child := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "ACME", "title": "Child", "parent": parent, "force": true}, "alice"))
	testserver.PublishRoleHolders(t, handler, child.Key, []issues.IssueRoleHolderForTest{{Role: "implementer", Session: "ses-child"}})

	own := recordAs(t, handler, child.Key, "ses-child", unnamed("k1", "pass", apitest.HeadCommit))
	if own.Result.CheckIssueKey != parent || own.Result.Role != "implementer" {
		t.Fatalf("the child's implementer recorded the parent's k1 on %s: check issue %s, role %q, want %s and implementer",
			child.Key, own.Result.CheckIssueKey, own.Result.Role, parent)
	}
	other := recordAs(t, handler, child.Key, "ses-parent", unnamed("k1", "pass", apitest.HeadCommit))
	if other.Result.Role != "" {
		t.Fatalf("the parent's tester recorded on the child %s, where it holds no role: stored role %q, want none", child.Key, other.Result.Role)
	}
}

// A relaunch gives a role a new session: the daemon's next publication names the new one, the
// old session holds no role from then, and the role it names is not taken.
func TestARelaunchedRoleSessionTakesTheRoleFromTheOldSession(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := roleIssue(t, handler, []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-1"}})
	if first := recordAs(t, handler, issue, "ses-1", unnamed("k1", "pass", apitest.HeadCommit)); first.Result.Role != "tester" {
		t.Fatalf("ses-1 holds tester: stored role %q", first.Result.Role)
	}
	testserver.PublishRoleHolders(t, handler, issue, []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-2"}})
	if old := recordAs(t, handler, issue, "ses-1", unnamed("k1", "pass", apitest.HeadCommit)); old.Result.Role != "" {
		t.Fatalf("ses-1 after the relaunch: stored role %q, want none", old.Result.Role)
	}
	if old := recordAs(t, handler, issue, "ses-1", named("k1", "pass", apitest.HeadCommit, "tester")); old.Result.Role != "" || old.RoleNotTaken != "tester" {
		t.Fatalf("ses-1 named tester after the relaunch: stored role %q, role_not_taken %q, want none and tester", old.Result.Role, old.RoleNotTaken)
	}
	if fresh := recordAs(t, handler, issue, "ses-2", unnamed("k1", "pass", apitest.HeadCommit)); fresh.Result.Role != "tester" {
		t.Fatalf("ses-2 holds tester: stored role %q", fresh.Result.Role)
	}
}

// A role ends with its claim: the daemon publishes the set without the session, and from then the
// session records with no role.
func TestAnEndedClaimsSessionRecordsWithNoRole(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := roleIssue(t, handler, []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-t"}})
	if before := recordAs(t, handler, issue, "ses-t", unnamed("k1", "pass", apitest.HeadCommit)); before.Result.Role != "tester" {
		t.Fatalf("ses-t holds tester: stored role %q", before.Result.Role)
	}
	testserver.PublishRoleHolders(t, handler, issue, []issues.IssueRoleHolderForTest{})
	after := recordAs(t, handler, issue, "ses-t", unnamed("k1", "pass", apitest.HeadCommit))
	if after.Result.Role != "" {
		t.Fatalf("ses-t after its claim ended: stored role %q, want no role", after.Result.Role)
	}
}

// The gate's answer names a pass of a session with no role in no_role, never as a role named "",
// at one basis and at each head: a head whose only pass has no role stands, and the whole answer
// says no_role only where each head holds such a pass.
func TestAPassOfASessionWithNoRoleStandsAndNamesNoRole(t *testing.T) {
	t.Parallel()
	const first, second = "f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1", "f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2"
	moved := false
	pass := func(id, role, commit string) displaymodel.CheckResult {
		return displaymodel.CheckResult{ID: id, Verdict: "pass", CommitSHA: commit, Role: role,
			CommitStands: &model.ResultCommitStands{Answer: model.CommitAtBasis}, CheckWordsMoved: &moved,
			CreatedAt: time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)}
	}
	seventy, seventyOne := 70, 71
	heads := []checkkit.HeadSubjectForTest{
		*checkkit.NewHeadSubjectForTest(core.HeadSubjectFieldsForTest{Basis: model.CheckBasis{Kind: model.CheckBasisPullRequest, Commit: first, PullRequest: &seventy}, Repo: "acme/widgets"}),
		*checkkit.NewHeadSubjectForTest(core.HeadSubjectFieldsForTest{Basis: model.CheckBasis{Kind: model.CheckBasisPullRequest, Commit: second, PullRequest: &seventyOne}, Repo: "acme/widgets"}),
	}
	compared := *checkkit.NewComparisonForTest(checkkit.ComparisonFieldsForTest{Bases: []model.CheckBasis{checkkit.HeadSubjectBasisForTest(&heads[0]), checkkit.HeadSubjectBasisForTest(&heads[1])}, Subjects: heads})
	for _, each := range []struct {
		name    string
		results []displaymodel.CheckResult
		roles   []string
		noRole  bool
	}{
		{name: "no role at both heads", results: []displaymodel.CheckResult{pass("a", "", first), pass("b", "", second)}, noRole: true},
		{name: "tester and no role at both heads", results: []displaymodel.CheckResult{pass("a", "", first), pass("b", "tester", first), pass("c", "tester", second), pass("d", "", second)}, roles: []string{"tester"}, noRole: true},
		{name: "no role at one head only", results: []displaymodel.CheckResult{pass("a", "", first), pass("b", "tester", second)}},
	} {
		stands := checkkit.PassStandsOfForTest(displaymodel.CheckBlock{BlockID: "k1", When: docs.CheckWhenBeforeMerge, Results: each.results}, compared)
		if stands.Answer != model.PassStandsYes || !slices.Equal(stands.Roles, each.roles) || stands.NoRole != each.noRole {
			t.Errorf("%s: %+v, want yes with roles %v and no_role %v", each.name, stands, each.roles, each.noRole)
		}
		for _, subject := range stands.Subjects {
			if slices.Contains(subject.Roles, "") {
				t.Errorf("%s: subject %s names the role \"\": %+v", each.name, subject.Basis.Commit, subject)
			}
		}
	}
	at := *checkkit.NewComparisonForTest(checkkit.ComparisonFieldsForTest{Bases: []model.CheckBasis{{Kind: model.CheckBasisNamed, Commit: first}}})
	if stands := checkkit.PassStandsOfForTest(displaymodel.CheckBlock{BlockID: "k1", When: docs.CheckWhenBeforeMerge, Results: []displaymodel.CheckResult{pass("a", "", first)}}, at); stands.Answer != model.PassStandsYes || !stands.NoRole || len(stands.Roles) != 0 {
		t.Errorf("at one basis: %+v, want yes with no_role and no roles", stands)
	}
}

// On a project whose proven-sessions setting is on, a result takes a session's role only from a
// credential that proves that session, as the P0 check of a new child takes an architect's
// (RefuseNewChildP0WithoutScope). The shared token, which proves no session, names the tester's
// session: the record and its dry run take no role, and the answer says why. The
// tester's own broker token records as tester only once the daemon has proved the tester's
// holder row. Before the setting is on, the shared-token call records as tester.
func TestAProvenSessionsProjectTakesARoleOnlyFromACredentialThatProvesTheSession(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-tester-token"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
	issue := rig.PersonIssue(t, map[string]any{"spec": "A spec\n"}).Key
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue, "verification.md", apitest.TwoChecks)
	apitest.RequireTaken(t, "publish the tester's session", apitest.PutRoleHoldersAs(t, rig.Handler, issue, map[string]any{
		"holders": []issues.IssueRoleHolderForTest{{Role: "tester", Session: apitest.BrokerTestSession}},
		"actor":   apitest.DaemonSessionOf(apitest.BrokerTestProject),
	}), http.StatusOK)

	if off := recordAs(t, rig.Handler, issue, apitest.BrokerTestSession, unnamed("k1", "pass", apitest.HeadCommit)); off.Result.Role != "tester" {
		t.Fatalf("the shared token named the tester's session before the setting was on: stored role %q, want tester", off.Result.Role)
	}

	apitest.RequireTaken(t, "turn proven sessions on", rig.AsPerson(t, http.MethodPatch, "/api/v2/projects/"+apitest.BrokerTestProject, map[string]any{"proven_sessions": true}), http.StatusOK)
	unproven := recordAs(t, rig.Handler, issue, apitest.BrokerTestSession, unnamed("k1", "pass", apitest.HeadCommit))
	if unproven.Result.Role != "" || unproven.Result.Session != apitest.BrokerTestSession {
		t.Fatalf("the shared token named the tester's session on a proven-sessions project: stored role %q as %q, want no role as %s",
			unproven.Result.Role, unproven.Result.Session, apitest.BrokerTestSession)
	}
	if !strings.Contains(unproven.Line, noRoleLine) || unproven.RoleNotice == "" || unproven.RoleNotTaken != "" {
		t.Fatalf("the answer to the unproven call = %+v, want the no-role line and a role_notice", unproven)
	}
	namedTester := recordAs(t, rig.Handler, issue, apitest.BrokerTestSession, named("k1", "pass", apitest.HeadCommit, "tester"))
	if namedTester.Result.Role != "" || namedTester.RoleNotice == "" || namedTester.RoleNotTaken != "tester" {
		t.Fatalf("the unproven call that named tester = %+v, want no role, a role_notice and role_not_taken tester", namedTester)
	}
	dry := unnamed("k1", "pass", apitest.HeadCommit)
	dry["actor"] = map[string]any{"kind": "session", "id": apitest.BrokerTestSession}
	dryRun := apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/results/dry-run", dry)
	apitest.RequireTaken(t, "the unproven dry run", dryRun, http.StatusOK)
	if line := apitest.DecodeBody[issues.CheckResultDryRunForTest](t, dryRun).Line; !strings.Contains(line, noRoleLine) {
		t.Fatalf("the unproven dry run printed %q, want %q", line, noRoleLine)
	}

	staleDryRun := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/issues/"+issue+"/results/dry-run", token, unnamed("k1", "pass", apitest.HeadCommit)))
	apitest.RequireTaken(t, "preview with only a shared-token holder", staleDryRun, http.StatusOK)
	if line := apitest.DecodeBody[issues.CheckResultDryRunForTest](t, staleDryRun).Line; !strings.Contains(line, noRoleLine) {
		t.Errorf("the stale-holder dry run printed %q, want %q", line, noRoleLine)
	}

	stale := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/issues/"+issue+"/results", token, unnamed("k1", "pass", apitest.HeadCommit)))
	apitest.RequireTaken(t, "the tester records with only a shared-token holder", stale, http.StatusCreated)
	staleAnswer := apitest.DecodeBody[roleAnswer](t, stale)
	if staleAnswer.Result.Role != "" || staleAnswer.Result.Session != apitest.BrokerTestSession {
		t.Errorf("the tester's proven session with an unproven holder = %+v, want no role as %s", staleAnswer.Result, apitest.BrokerTestSession)
	}
	if !strings.Contains(staleAnswer.RoleNotice, "daemon must republish "+issue) {
		t.Errorf("role notice %q does not tell the daemon to republish %s", staleAnswer.RoleNotice, issue)
	}
	namedStale := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/issues/"+issue+"/results", token, named("k1", "pass", apitest.HeadCommit, "tester")))
	apitest.RequireTaken(t, "the tester names the role from an unproven publication", namedStale, http.StatusCreated)
	if answer := apitest.DecodeBody[roleAnswer](t, namedStale); answer.Result.Role != "" || answer.RoleNotTaken != "tester" ||
		!strings.Contains(answer.RoleNotice, "daemon must republish "+issue) || strings.Contains(answer.RoleNotice, "the session holds") {
		t.Errorf("the named result = %+v, want no stored role and a notice to republish %s without denying the held role", answer, issue)
	}
	rig.PublishRoles(t, issue, issues.IssueRoleHolderForTest{Role: "tester", Session: apitest.BrokerTestSession})

	proven := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/issues/"+issue+"/results", token, unnamed("k1", "pass", apitest.HeadCommit)))
	apitest.RequireTaken(t, "the tester's broker token records", proven, http.StatusCreated)
	if answer := apitest.DecodeBody[roleAnswer](t, proven); answer.Result.Role != "tester" || answer.Result.Session != apitest.BrokerTestSession || answer.RoleNotice != "" {
		t.Fatalf("the tester's own broker token = %+v, want role tester as %s and no notice", answer, apitest.BrokerTestSession)
	}
}
