//go:build testhooks

package checks_test

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/results"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logtest"
)

type roleAnswer struct {
	Result     displaymodel.CheckResult `json:"result"`
	Line       string                   `json:"line"`
	RoleNotice string                   `json:"role_notice"`
}

func roleIssue(t *testing.T, handler http.Handler, holders []issues.IssueRoleHolderForTest) string {
	t.Helper()
	issue := apitest.CreateInteractionIssue(t, handler, "ACME", "Role of a result", "A spec\n")
	apitest.UploadDocument(t, handler, apitest.IssueOwner(issue.Key), "verification.md", apitest.TwoChecks)
	testserver.PublishRoleHolders(t, handler, issue.Key, holders)
	return issue.Key
}

func recordAs(t *testing.T, handler http.Handler, issue, session string, body map[string]any) roleAnswer {
	t.Helper()
	response := postRoleResult(t, handler, apitest.ResultPath(issue), session, apitest.ResultFor(issue, body))
	if response.Code != http.StatusCreated {
		t.Fatalf("record a result on %s as %q: status=%d body=%s", issue, session, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[roleAnswer](t, response)
}

func unnamed(check, verdict, commit string) map[string]any {
	return apitest.ResultBody(check, verdict, commit, nil)
}

func named(check, verdict, commit, role string) map[string]any {
	body := unnamed(check, verdict, commit)
	body["role"] = role
	return body
}

func TestARoleNamedOnAResultIsRefused(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := roleIssue(t, handler, []issues.IssueRoleHolderForTest{
		{Role: "implementer", Session: "ses-impl"},
		{Role: "tester", Session: "ses-tester"},
	})
	for _, row := range []struct {
		name    string
		session string
		member  string
		value   any
	}{
		{"no role", "ses-none", "role", "tester"},
		{"other role", "ses-impl", "role", "tester"},
		{"held role", "ses-tester", "role", "tester"},
		{"alice", "", "role", "tester"},
		{"mixed case and null", "ses-tester", "RoLe", nil},
		{"empty role", "ses-tester", "role", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := apitest.DatabaseFingerprint(t, database)
			body := unnamed("k1", "pass", apitest.HeadCommit)
			body[row.member] = row.value
			response := postRoleResult(t, handler, apitest.ResultPath(issue), row.session, apitest.ResultFor(issue, body))
			assertNamedRoleRefusal(t, response)
			after := apitest.DatabaseFingerprint(t, database)
			for _, table := range []string{"check_results", "events"} {
				if before[table] == "" || after[table] != before[table] {
					t.Errorf("%s changed during a refused result: before %q, after %q", table, before[table], after[table])
				}
			}
		})
	}
}

func TestFurtherResultRoutesRefuseAndLogANamedRole(t *testing.T) {
	t.Parallel()
	logs := &logtest.Buffer{}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Logger: slog.New(slog.NewJSONHandler(logs, nil))})
	issue := roleIssue(t, handler, []issues.IssueRoleHolderForTest{})
	baseline := apitest.DatabaseFingerprint(t, database)
	for _, route := range []struct {
		version, suffix string
		carry           bool
	}{
		{"v1", "results/dry-run", false},
		{"v2", "results", false},
		{"v2", "results/dry-run", false},
		{"v1", "result-carries", true},
		{"v2", "result-carries", true},
		{"v1", "result-carries/dry-run", true},
		{"v2", "result-carries/dry-run", true},
	} {
		t.Run(route.version+"/"+route.suffix, func(t *testing.T) {
			before := len(roleRefusalLines(t, logs))
			body := named("k1", "pass", apitest.HeadCommit, "tester")
			if route.carry {
				body = map[string]any{
					"check": "k1", "role": "tester", "commit": apitest.HeadCommit,
					"carried_from": apitest.NewHeadCommit, "reason": "The change does not affect the check.",
				}
			}
			path := "/api/" + route.version + "/issues/" + issue + "/" + route.suffix
			assertNamedRoleRefusal(t, postRoleResult(t, handler, path, "ses-none", body))
			lines := roleRefusalLines(t, logs)[before:]
			if len(lines) != 1 {
				t.Fatalf("refusal log count = %d, want 1", len(lines))
			}
			line := lines[0]
			if line.Issue != issue || line.Session != "ses-none" || !strings.HasSuffix(line.Route, "/issues/{key}/"+route.suffix) {
				t.Errorf("refusal log = %+v, want issue %s, session ses-none and route %s", line, issue, path)
			}
		})
	}
	after := apitest.DatabaseFingerprint(t, database)
	for _, table := range []string{"check_results", "events"} {
		if baseline[table] == "" || after[table] != baseline[table] {
			t.Errorf("%s changed during the refused requests: before %q, after %q", table, baseline[table], after[table])
		}
	}
}

func TestAResultsOnlyCredentialRefusesAndLogsANamedRole(t *testing.T) {
	t.Parallel()
	logs := &logtest.Buffer{}
	rig := testserver.NewSpecResultsRigOn(t, testserver.TestServerOptions{Logger: slog.New(slog.NewJSONHandler(logs, nil))})
	token := rig.Token(nil)
	body := apitest.PassOf(apitest.ProbeCheck)
	body["ROLE"] = nil
	assertNamedRoleRefusal(t, rig.Post(t, apitest.SpecResultsProject, token, body))
	if count := rig.Stored(t); count != 0 {
		t.Errorf("spec_check_results holds %d rows after a refused write, want 0", count)
	}
	lines := roleRefusalLines(t, logs)
	if len(lines) != 1 {
		t.Fatalf("refusal log count for a results-only credential = %d, want 1", len(lines))
	}
	want := roleRefusalLog{
		Project: apitest.SpecResultsProject, Route: "POST /api/v1/projects/{key}/results",
		Session: "ci-results:" + apitest.SpecResultsRepository + "/.github/workflows/ci-results.yaml",
	}
	if lines[0] != want {
		t.Errorf("refusal log attributes = %+v, want %+v", lines[0], want)
	}
	apitest.Stored201(t, rig.Post(t, apitest.SpecResultsProject, token, apitest.PassOf(apitest.ProbeCheck)))
	if count := len(roleRefusalLines(t, logs)); count != 1 {
		t.Errorf("refusal log count after a legitimate results-only write = %d, want 1", count)
	}
}

func TestANamedRoleOnAResultEmitsOneRefusalLine(t *testing.T) {
	t.Parallel()
	logs := &logtest.Buffer{}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Logger: slog.New(slog.NewJSONHandler(logs, nil))})
	issue := roleIssue(t, handler, []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-tester"}})

	for _, row := range []struct {
		name, session, actor string
	}{
		{name: "session", session: "ses-tester"},
		{name: "person", actor: "alice"},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := len(roleRefusalLines(t, logs))
			postRoleResult(t, handler, apitest.ResultPath(issue), row.session, apitest.ResultFor(issue, named("k1", "pass", apitest.HeadCommit, "tester")))
			lines := roleRefusalLines(t, logs)[before:]
			if len(lines) != 1 {
				t.Fatalf("refusal log count = %d, want 1", len(lines))
			}
			want := roleRefusalLog{
				Issue: issue, Session: row.session, Actor: row.actor, Route: apitest.ResultRoute,
			}
			if lines[0] != want {
				t.Errorf("refusal log attributes = %+v, want %+v", lines[0], want)
			}
		})
	}

	for _, row := range []struct {
		name, session, role string
		fields              map[string]any
	}{
		{name: "tester without role member", session: "ses-tester", role: "tester"},
		{name: "session with no role", session: "ses-none"},
		{name: "nested role", session: "ses-tester", role: "tester", fields: map[string]any{
			"actor": map[string]any{"kind": "session", "id": "ses-tester", "role": "implementer"},
		}},
		{name: "similarly named members", session: "ses-none", fields: map[string]any{"roles": "tester", "role_x": "tester"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := len(roleRefusalLines(t, logs))
			body := unnamed("k1", "pass", apitest.HeadCommit)
			for key, value := range row.fields {
				body[key] = value
			}
			response := postRoleResult(t, handler, apitest.ResultPath(issue), row.session, apitest.ResultFor(issue, body))
			if got := len(roleRefusalLines(t, logs)) - before; got != 0 {
				t.Errorf("refusal log count for a write without a top-level role = %d, want 0", got)
			}
			apitest.RequireTaken(t, "write without a top-level role", response, http.StatusCreated)
			result := apitest.DecodeBody[roleAnswer](t, response).Result
			var role, session string
			if err := database.Pool.QueryRow(t.Context(), "select role, session from check_results where id = $1", result.ID).Scan(&role, &session); err != nil {
				t.Fatal(err)
			}
			if role != row.role || session != row.session {
				t.Errorf("stored role %q as %q, want %q as %q", role, session, row.role, row.session)
			}
		})
	}
}

func TestAKeyedNamedRoleRefusalLogsEachSubmission(t *testing.T) {
	t.Parallel()
	logs := &logtest.Buffer{}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Logger: slog.New(slog.NewJSONHandler(logs, nil))})
	issue := roleIssue(t, handler, []issues.IssueRoleHolderForTest{})
	body := named("k1", "pass", apitest.HeadCommit, "tester")
	for range 2 {
		assertNamedRoleRefusal(t, apitest.KeyedRequest(t, handler, http.MethodPost, apitest.ResultPath(issue), apitest.ResultFor(issue, body), "alice", "repeated-result"))
	}
	if count := len(roleRefusalLines(t, logs)); count != 2 {
		t.Errorf("refusal log count for two submissions with the same key = %d, want 2", count)
	}
}

func postRoleResult(t *testing.T, handler http.Handler, path, session string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	if session == "" {
		return apitest.DispatchRequest(t, handler, http.MethodPost, path, body, "alice")
	}
	if _, ok := body["actor"]; !ok {
		body["actor"] = map[string]any{"kind": "session", "id": session}
	}
	return apitest.BearerRequest(t, handler, http.MethodPost, path, body)
}

func assertNamedRoleRefusal(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code != http.StatusBadRequest {
		t.Errorf("named role status = %d, want 400 RESULT_INPUT", response.Code)
		return
	}
	answer := apitest.DecodeBody[struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}](t, response)
	if answer.Code != "RESULT_INPUT" {
		t.Errorf("named role code = %q, want RESULT_INPUT", answer.Code)
	}
	for _, text := range []string{
		"role is not an input of a result.",
		"Dispatch records the role that the session holds on the issue.",
		"pi-envoy 21.110.0 or claude-envoy 6.113.0 or later",
		"record the result again without --role.",
	} {
		if !strings.Contains(answer.Error, text) {
			t.Errorf("refusal text %q is missing %q", answer.Error, text)
		}
	}
}

type roleRefusalLog struct {
	Issue   string `json:"issue"`
	Project string `json:"project"`
	Session string `json:"session"`
	Actor   string `json:"actor"`
	Route   string `json:"route"`
}

func roleRefusalLines(t *testing.T, logs *logtest.Buffer) []roleRefusalLog {
	t.Helper()
	var lines []roleRefusalLog
	decoder := json.NewDecoder(strings.NewReader(logs.String()))
	for decoder.More() {
		var line struct {
			roleRefusalLog
			Message string `json:"msg"`
		}
		if err := decoder.Decode(&line); err != nil {
			t.Fatalf("read structured log line: %v", err)
		}
		if line.Message == "dispatch: refused a result write that named its role" {
			lines = append(lines, line.roleRefusalLog)
		}
	}
	return lines
}

const noRoleLine = "recorded with no role of the issue."

func TestTheStoredRoleIsTheRoleTheSessionHolds(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := roleIssue(t, handler, []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-tester"}})

	plain := recordAs(t, handler, issue, "ses-tester", unnamed("k1", "pass", apitest.HeadCommit))
	if plain.Result.Role != "tester" || plain.Result.Session != "ses-tester" {
		t.Fatalf("the tester's session named no role: stored role %q as %q, want tester as ses-tester", plain.Result.Role, plain.Result.Session)
	}
	if !strings.Contains(plain.Line, "recorded by tester.") || plain.RoleNotice != "" {
		t.Fatalf("the answer to a call that named no role = %+v, want the line recorded by tester and no notice", plain)
	}

	held := postRoleResult(t, handler, apitest.ResultPath(issue), "ses-tester", apitest.ResultFor(issue, named("k1", "pass", apitest.HeadCommit, "tester")))
	assertNamedRoleRefusal(t, held)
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
	if !strings.Contains(answer.RoleNotice, "record the result again in one minute") {
		t.Fatalf("the no-role reason did not say when to record again: %q", answer.RoleNotice)
	}
	if person := recordAs(t, handler, issue, "", unnamed("k1", "pass", apitest.HeadCommit)); person.Result.Role != "" || person.RoleNotice != "" {
		t.Fatalf("a person's result: stored role %q, no-role reason %q, want no role and no notice", person.Result.Role, person.RoleNotice)
	}

	stands := apitest.CheckOf(t, readResultsAt(t, handler, issue, apitest.HeadCommit), "k1").PassStands
	if stands.Answer != model.PassStandsYes || !stands.NoRole || len(stands.Roles) != 0 {
		t.Fatalf("k1 at %s reads %+v, want yes from a session with no role, and no role named", apitest.HeadCommit, stands)
	}
}

func TestTheDryRunPrintsTheRoleTheSessionHolds(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := roleIssue(t, handler, []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-tester"}})
	for _, each := range []struct{ session, want string }{
		{session: "ses-tester", want: "recorded by tester."},
		{session: "ses-none", want: noRoleLine},
	} {
		response := postRoleResult(t, handler, "/api/v1/issues/"+issue+"/results/dry-run", each.session, unnamed("k1", "pass", apitest.HeadCommit))
		if response.Code != http.StatusOK {
			t.Fatalf("the dry run as %s: status=%d body=%s", each.session, response.Code, response.Body.String())
		}
		if line := apitest.DecodeBody[results.CheckResultDryRunForTest](t, response).Line; !strings.Contains(line, each.want) {
			t.Fatalf("the dry run as %s printed %q, want %q", each.session, line, each.want)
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
	child := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues",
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
	apitest.UploadDocument(t, rig.Handler, apitest.IssueOwner(issue), "verification.md", apitest.TwoChecks)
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
	if !strings.Contains(unproven.Line, noRoleLine) || !strings.Contains(unproven.RoleNotice, "does not prove session "+apitest.BrokerTestSession) {
		t.Fatalf("the answer to the unproven call = %+v, want the no-role line and a reason about proving the session", unproven)
	}
	assertNamedRoleRefusal(t, postRoleResult(t, rig.Handler, apitest.ResultPath(issue), apitest.BrokerTestSession, apitest.ResultFor(issue, named("k1", "pass", apitest.HeadCommit, "tester"))))
	dry := unnamed("k1", "pass", apitest.HeadCommit)
	dry["actor"] = map[string]any{"kind": "session", "id": apitest.BrokerTestSession}
	dryRun := apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/results/dry-run", dry)
	apitest.RequireTaken(t, "the unproven dry run", dryRun, http.StatusOK)
	if line := apitest.DecodeBody[results.CheckResultDryRunForTest](t, dryRun).Line; !strings.Contains(line, noRoleLine) {
		t.Fatalf("the unproven dry run printed %q, want %q", line, noRoleLine)
	}

	staleDryRun := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/issues/"+issue+"/results/dry-run", token, unnamed("k1", "pass", apitest.HeadCommit)))
	apitest.RequireTaken(t, "preview with only a shared-token holder", staleDryRun, http.StatusOK)
	if line := apitest.DecodeBody[results.CheckResultDryRunForTest](t, staleDryRun).Line; !strings.Contains(line, noRoleLine) {
		t.Errorf("the stale-holder dry run printed %q, want %q", line, noRoleLine)
	}

	stale := rig.Serve(caller.Presenting(t, http.MethodPost, apitest.ResultPath(issue), token, apitest.ResultFor(issue, unnamed("k1", "pass", apitest.HeadCommit))))
	apitest.RequireTaken(t, "the tester records with only a shared-token holder", stale, http.StatusCreated)
	staleAnswer := apitest.DecodeBody[roleAnswer](t, stale)
	if staleAnswer.Result.Role != "" || staleAnswer.Result.Session != apitest.BrokerTestSession {
		t.Errorf("the tester's proven session with an unproven holder = %+v, want no role as %s", staleAnswer.Result, apitest.BrokerTestSession)
	}
	if !strings.Contains(staleAnswer.RoleNotice, "daemon must republish "+issue) {
		t.Errorf("no-role reason %q does not tell the daemon to republish %s", staleAnswer.RoleNotice, issue)
	}
	namedStale := rig.Serve(caller.Presenting(t, http.MethodPost, apitest.ResultPath(issue), token, apitest.ResultFor(issue, named("k1", "pass", apitest.HeadCommit, "tester"))))
	assertNamedRoleRefusal(t, namedStale)
	rig.PublishRoles(t, issue, issues.IssueRoleHolderForTest{Role: "tester", Session: apitest.BrokerTestSession})

	proven := rig.Serve(caller.Presenting(t, http.MethodPost, apitest.ResultPath(issue), token, apitest.ResultFor(issue, unnamed("k1", "pass", apitest.HeadCommit))))
	apitest.RequireTaken(t, "the tester's broker token records", proven, http.StatusCreated)
	if answer := apitest.DecodeBody[roleAnswer](t, proven); answer.Result.Role != "tester" || answer.Result.Session != apitest.BrokerTestSession || answer.RoleNotice != "" {
		t.Fatalf("the tester's own broker token = %+v, want role tester as %s and no notice", answer, apitest.BrokerTestSession)
	}
}
