//go:build testhooks

package rest_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type capabilityMatrixFamily struct {
	name    string
	private string
	public  string
	options func(t *testing.T) testserver.TestServerOptions
	fill    func(t *testing.T, fill capabilityMatrixFill) error
	cases   []capabilityMatrixCase
	// tests share the family's cells, each a tool as one class, and unreadableTests share its states
	// whose row a caller may not read. Each test runs its lane alone, so that none lasts long.
	tests, unreadableTests []func(*testing.T)
}

var (
	capabilityMatrixFamilies = map[string]capabilityMatrixFamily{}
	capabilityMatrixTests    = map[string]bool{}
)

func registerCapabilityMatrixFamily(family capabilityMatrixFamily) bool {
	if _, held := capabilityMatrixFamilies[family.name]; held {
		panic("the capability matrix registers the family " + family.name + " twice")
	}
	if len(family.tests) == 0 {
		panic("the capability matrix family " + family.name + " lists no test, so none of its cells would run")
	}
	for _, test := range slices.Concat(family.tests, family.unreadableTests) {
		if capabilityMatrixTests[apitest.TestName(test)] {
			panic(apitest.TestName(test) + " is listed twice, and the cells of its place in the capability matrix family " + family.name + " would not run")
		}
		capabilityMatrixTests[apitest.TestName(test)] = true
	}
	capabilityMatrixFamilies[family.name] = family
	return true
}

type capabilityMatrixFill struct {
	ctx      context.Context
	database *store.Store
	handler  http.Handler
	deps     core.Deps
}

func (fill capabilityMatrixFill) AsPerson(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	fill.handler.ServeHTTP(response, apitest.WithPerson(apitest.BrokerRequest(t, method, path, body, "", ""), apitest.BrokerTestPerson))
	return response
}

func (fill capabilityMatrixFill) Exec(what, sql string, args ...any) error {
	if _, err := fill.database.Pool.Exec(fill.ctx, sql, args...); err != nil {
		return fmt.Errorf("write %s: %w", what, err)
	}
	return nil
}

func (fill capabilityMatrixFill) listOnWritingPersonalToken(projects ...string) error {
	hash := sha256.Sum256([]byte(testserver.WritingPersonalToken))
	listed, err := fill.database.Pool.Exec(fill.ctx, `update agent_tokens set projects = $1 where token_hash = $2`, projects, hash[:])
	if err != nil {
		return fmt.Errorf("list %v on the writing personal token: %w", projects, err)
	}
	if listed.RowsAffected() != 1 {
		return fmt.Errorf("list %v on the writing personal token: %d tokens listed them, want 1", projects, listed.RowsAffected())
	}
	return nil
}

// matrixUnreadSession is a session no row says anything of, so while a project is private nobody but
// the server reads a post of its conversation.
const matrixUnreadSession = "ses_matrix_unread"

// readableSession lets every full member read the conversations of session while a project is
// private: it acted in the public project alone, and the one person tied to it sees no private one.
func (fill capabilityMatrixFill) readableSession(session, project string) error {
	for what, statement := range map[string]string{
		"the session pairs' marker": `insert into session_projects_filled default values on conflict do nothing`,
		"the project of " + session: `insert into session_projects (session_id, project_key) values ('` + session + `', '` + project + `')`,
		"the person of " + session:  `insert into session_owners (session_id, login) values ('` + session + `', '` + apitest.UnlistedPerson + `')`,
	} {
		if err := fill.Exec(what, statement); err != nil {
			return err
		}
	}
	return nil
}

// capabilityMatrixFixture holds the rows of the named families alone, since the first test of a
// key pays for its fill. The key names the families because one template serves each key.
func capabilityMatrixFixture(t *testing.T, families ...string) storetest.Filled {
	t.Helper()
	base := testserver.CapabilityFixture(t)
	names := slices.Sorted(slices.Values(families))
	return storetest.Filled{Key: "api capability matrix (" + strings.Join(names, ", ") + ")", From: &base, Fill: func(ctx context.Context, database *store.Store) error {
		fill := capabilityMatrixFill{ctx: ctx, database: database}
		// The token lists the same projects whichever families the fixture holds, so that its rows in
		// each family are of a token that lists projects.
		if err := fill.listOnWritingPersonalToken(matrixIssueCreatesPrivate, matrixIssuesPrivate); err != nil {
			return err
		}
		if len(names) == 0 {
			return nil
		}
		handler, deps, _, stop := testserver.NewStoppableTestServer(t, testserver.TestServerOptions{Store: database})
		defer stop()
		fill.handler, fill.deps = handler, deps
		for _, name := range names {
			if err := registeredCapabilityMatrixFamily(t, name).fill(t, fill); err != nil {
				return fmt.Errorf("fill the %s family's states: %w", name, err)
			}
		}
		return nil
	}}
}

var filledCapabilityMatrices sync.Map

// fillCapabilityMatrixAlone fills the fixture of the named families for the tests that share it,
// where no test did. Call it before t.Parallel(), while no other test of the shard runs: beside
// seven of them a fill gets so little CPU that it takes a third of the cap of the first test's case.
func fillCapabilityMatrixAlone(t *testing.T, families ...string) storetest.Filled {
	t.Helper()
	fixture := capabilityMatrixFixture(t, families...)
	if _, filled := filledCapabilityMatrices.LoadOrStore(fixture.Key, true); !filled {
		storetest.OpenFilled(t, fixture)
	}
	return fixture
}

var capabilityMatrixClasses = []string{
	"browser", "person-broker", "person-pod", "project-scoped", "service-broker", "box-sign-in", "results-only", "approve-only",
	"delegated", "read-only-broker", "cut", "read-only-personal", "writing-personal", "shared-agent", "service-token",
	"project-scoped-unseen", "project-scoped-restricted",
}

type capabilityMatrixCase struct {
	tool       string
	state      string
	route      string
	targets    map[string]string
	policy     map[string]any
	added      map[string]any
	withheld   map[string]any
	lookup     map[string]string
	gaps       []string
	traced     bool
	want       func(class apitest.CredentialClass) apitest.MatrixWant
	pod        *apitest.MatrixWant
	delegated  *apitest.MatrixWant
	unseen     *apitest.MatrixWant
	restricted *apitest.MatrixWant
}

func matrixWantOf(each capabilityMatrixCase, class apitest.CredentialClass) apitest.MatrixWant {
	person := class
	person.Name = "person-broker"
	switch class.Name {
	case "person-pod":
		if each.pod != nil {
			return *each.pod
		}
		return each.want(person)
	case "delegated":
		if each.delegated != nil {
			return *each.delegated
		}
		if want := each.want(person); want.Gap != "" {
			return want
		}
		return apitest.WantDenied("DELEGATION_ONLY_TOKEN")
	case "project-scoped-unseen":
		if each.unseen != nil {
			return *each.unseen
		}
		scoped := class
		scoped.Name = "project-scoped"
		return each.want(scoped)
	case "project-scoped-restricted":
		if each.restricted != nil {
			return *each.restricted
		}
		scoped := class
		scoped.Name = "project-scoped"
		want := each.want(scoped)
		switch {
		case want.Gap != "":
			return want
		case matrixRowsHiddenAtTheGate[each.tool], matrixTargetHiddenAtTheGate(each),
			each.tool == "dispatch_result" && each.targets["issue"] == "":
			return apitest.WantDenied("PROJECT_SCOPE")
		case want.Reason == "INPUT_REFUSED",
			want.Verdict == "denied" && (want.Code == "PROJECT_SCOPE" || matrixBeforeTheTargets[want.Code]):
			return want
		}
		return wantTargetWritable()
	}
	return each.want(class)
}

var matrixBeforeTheTargets = map[string]bool{
	"OAUTH_SCOPE_REQUIRED": true, "ACTOR_SESSION_MISMATCH": true, "SESSION_SCOPE": true, "ISSUE_CREATE_SCOPE_REQUIRED": true,
	"PROJECT_SCOPE_DEPLOYMENT": true,
}

func matrixBodyBeforeTheTarget(code string) *apitest.MatrixWant {
	return new(apitest.WantDenied(code))
}

var matrixRowsHiddenAtTheGate = map[string]bool{
	"dispatch_edit_comment": true, "dispatch_delete_comment": true, "dispatch_resolve_comment": true,
	"dispatch_edit_ask": true, "dispatch_resolve_ask": true,
}

func matrixTargetHiddenAtTheGate(each capabilityMatrixCase) bool {
	switch each.tool {
	case "dispatch_edit_ask", "dispatch_resolve_ask":
		return true
	case "dispatch_follow", "dispatch_unfollow":
		return each.targets["comment"] == ""
	case "dispatch_comment", "dispatch_suggest":
		return each.targets["issue"] != ""
	}
	return false
}

var matrixUnseenTarget = wantTargetNotReadable()

var matrixUnreadableTarget = map[string]apitest.MatrixWant{"project-scoped": apitest.WantDenied("PROJECT_SCOPE")}

const matrixRestrictedPerson = "matrix-restricted@example.com"

func restrictedCredentialClass(t *testing.T, project string, rigs ...*testserver.BrokerTokenRig) apitest.CredentialClass {
	t.Helper()
	caller := testserver.NewBrokerCaller(t)
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Person, answer.Projects = matrixRestrictedPerson, []string{project}
	for _, rig := range rigs {
		apitest.SeedExec(t, rig.Database, "the restricted member", `insert into people (email, member_kind) values ($1, $2)
			on conflict (email) do update set member_kind = excluded.member_kind`, matrixRestrictedPerson, string(model.MemberRestricted))
		rig.Broker.Says("restricted", answer)
	}
	return apitest.CredentialClass{Name: "project-scoped-restricted", Session: apitest.BrokerTestSession, Request: func(t *testing.T, method, path string, body any) *http.Request {
		return caller.Presenting(t, method, path, "restricted", body)
	}}
}

func wantTargetNotReadable() apitest.MatrixWant {
	return apitest.MatrixWant{Verdict: "at-call", Reason: "TARGET_NOT_READABLE"}
}

// wantOwnerAtCall is the answer of a call that names no owner, where the call the matrix makes is
// refused with code for want of one.
func wantOwnerAtCall(code string) apitest.MatrixWant {
	return apitest.MatrixWant{Verdict: "at-call", Reason: "INPUT_NOT_RESOLVED", Input: "issue", CallCode: code}
}

func wantTargetHidden() apitest.MatrixWant {
	want := wantTargetNotReadable()
	want.Status = http.StatusNotFound
	return want
}

func wantTargetWritable() apitest.MatrixWant {
	want := wantTargetNotReadable()
	want.Writable = true
	return want
}

func wantGap(reason string) apitest.MatrixWant { return apitest.MatrixWant{Gap: reason} }

var matrixDelegatedAllowed = apitest.WantAllowed()

func runCapabilityMatrix(t *testing.T, family string) {
	matrix := registeredCapabilityMatrixFamily(t, family)
	lane := laneOf(t, matrix.tests)
	var tools []string
	for _, each := range matrix.cases {
		if !slices.Contains(tools, each.tool) {
			tools = append(tools, each.tool)
		}
	}
	for row, tool := range tools {
		t.Run(tool, func(t *testing.T) {
			t.Parallel()
			for column, name := range capabilityMatrixClasses {
				if (row*len(capabilityMatrixClasses)+column)%len(matrix.tests) != lane {
					continue
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					rig := newCapabilityMatrixRig(t, matrix, name)
					for _, each := range matrix.cases {
						if each.tool == tool {
							rig.Run(t, each)
						}
					}
				})
			}
		})
	}
}

// laneOf is the running test's place in tests, which share their cases: each runs the cases whose
// index leaves its place as the remainder of len(tests).
func laneOf(t *testing.T, tests []func(*testing.T)) int {
	t.Helper()
	lane := -1
	for index, test := range tests {
		if apitest.TestName(test) != t.Name() {
			continue
		}
		if lane >= 0 {
			t.Fatalf("%s is listed twice among the tests that share its cases, and those of its second place would not run", t.Name())
		}
		lane = index
	}
	if lane < 0 {
		t.Fatalf("%s is not listed among the tests that share its cases", t.Name())
	}
	return lane
}

func registeredCapabilityMatrixFamily(t *testing.T, family string) capabilityMatrixFamily {
	t.Helper()
	matrix, registered := capabilityMatrixFamilies[family]
	if !registered {
		t.Fatalf("no capability matrix family %s is registered", family)
	}
	return matrix
}

type capabilityMatrixRig struct {
	testserver.CapabilityRig
	class apitest.CredentialClass
}

func newCapabilityMatrixRig(t *testing.T, family capabilityMatrixFamily, name string) capabilityMatrixRig {
	t.Helper()
	var options testserver.TestServerOptions
	if family.options != nil {
		options = family.options(t)
	}
	options.Tracer = apitest.RequestTracer{}
	issuer := apitest.NewServiceTokenIssuer(t)
	options.Oidc = issuer.Verifier(t)
	check, call := testserver.CapabilityTwins(t, capabilityMatrixFixture(t, family.name), options)
	cut := asof.CutAt(apitest.DatabaseClock(t, check.Database).Add(-time.Hour))
	private := family.private
	if private == "" {
		private = apitest.PrivateTestProject
	}
	public := family.public
	if public == "" {
		public = apitest.BrokerTestProject
	}
	classes := append(testserver.CredentialClasses(t, issuer, cut, check, call), testserver.UnseenCredentialClass(t, private, check, call),
		restrictedCredentialClass(t, public, check, call))
	rig := testserver.CapabilityRig{Check: check, Call: call, Classes: classes}
	var names []string
	for _, class := range rig.Classes {
		names = append(names, class.Name)
	}
	if !slices.Equal(names, capabilityMatrixClasses) {
		t.Fatalf("credentialClasses gives %v, and the matrix asks as %v: name each class the matrix asks as", names, capabilityMatrixClasses)
	}
	return capabilityMatrixRig{CapabilityRig: rig, class: rig.Class(t, name)}
}

func matrixTargets(t *testing.T, check *testserver.BrokerTokenRig, each capabilityMatrixCase) map[string]string {
	t.Helper()
	targets := maps.Clone(each.targets)
	for name, statement := range each.lookup {
		if targets == nil {
			targets = map[string]string{}
		}
		var id string
		if err := check.Database.Pool.QueryRow(t.Context(), statement).Scan(&id); err != nil {
			t.Fatalf("%s on %s: look up the target %s: %v", each.tool, each.state, name, err)
		}
		targets[name] = id
	}
	return targets
}

var matrixRowName = regexp.MustCompile(`[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}|\bMX[A-Z]*(?:-[0-9]+)?\b`)

// matrixRowsNamed are the rows that a case names and that must be stored. A project create names the
// key it takes, and a case of a missing row says so in its state.
func matrixRowsNamed(t *testing.T, each capabilityMatrixCase, targets map[string]string) []string {
	t.Helper()
	if each.tool == "dispatch_project" || strings.Contains(each.state, "missing") {
		return nil
	}
	encoded, err := json.Marshal([]any{targets, each.policy})
	if err != nil {
		t.Fatal(err)
	}
	named := matrixRowName.FindAllString(string(encoded), -1)
	return slices.DeleteFunc(named, func(id string) bool { return id == capabilityMissingID })
}

func (rig capabilityMatrixRig) Run(t *testing.T, each capabilityMatrixCase) {
	t.Helper()
	what := each.tool + " on " + each.state + " as " + rig.class.Name
	want := matrixWantOf(each, rig.class)
	targets := matrixTargets(t, rig.Check, each)
	rig.RequireRowsHeld(t, what, matrixRowsNamed(t, each, targets)...)
	body := apitest.CapabilityRequest(rig.class, each.tool, targets, each.policy)
	var response *httptest.ResponseRecorder
	if each.traced || each.route == "POST /api/v2/issues/{key}/result-carries" {
		response, _ = rig.TracedSend(t, rig.class, body)
	} else {
		response = rig.Check.Serve(rig.class.Request(t, http.MethodPost, apitest.CapabilityChecksPath, body))
	}
	if response.Code != http.StatusOK {
		t.Errorf("%s: the check answered %d %s, want 200", what, response.Code, response.Body)
		return
	}
	apitest.RequireNoStandIn(t, response)
	answer := apitest.DecodeBody[apitest.CapabilityAnswerForTest](t, response)
	if answer.Command != each.tool {
		t.Errorf("%s: the check names command %q, want %q", what, answer.Command, each.tool)
	}
	if want.Gap != "" {
		if answer.Decision != "at-call" || len(answer.Steps) != 0 || len(answer.Gaps) != 1 ||
			answer.Gaps[0].Reason != want.Gap || answer.Gaps[0].Input != "" || answer.Gaps[0].Message == "" {
			t.Errorf("%s: the check answered %+v, want at-call, no step and one %s gap with no input", what, answer, want.Gap)
		}
		return
	}
	if len(answer.Steps) != 1 {
		t.Errorf("%s: the check answered %+v, want one step %s", what, answer, want)
		return
	}
	step := answer.Steps[0]
	var gaps []string
	for _, gap := range answer.Gaps {
		if gap.Reason != "INPUT_NOT_DECLARED" {
			t.Errorf("%s: the check names the gap %+v, want inputs no step reads alone", what, gap)
		}
		gaps = append(gaps, gap.Input)
	}
	decision := want.Verdict
	if decision == "allowed" && len(each.gaps) != 0 {
		decision = "at-call"
	}
	if answer.Decision != decision || !slices.Equal(gaps, each.gaps) {
		t.Errorf("%s: the check decided %s with the gaps %v, want %s with %v", what, answer.Decision, gaps, decision, each.gaps)
	}
	if each.route != "" && step.Method+" "+step.Route != each.route {
		t.Errorf("%s: the step takes %s %s, want %s", what, step.Method, step.Route, each.route)
	}
	if want.Reason == "RULE_AT_CALL" && step.Message == "" {
		t.Errorf("%s: the at-call step names no rule: %+v", what, step)
	}
	if want.Reason == "TARGET_NOT_READABLE" {
		apitest.RequireUnreadableStep(t, what, answer, step.Method, step.Route)
	}
	arguments := callArguments(targets, each.policy)
	delete(arguments, "actor")
	maps.Copy(arguments, each.withheld)
	call := rig.MakeCall(t, rig.class, each.tool, arguments, each.added)
	if want.Reason != "TARGET_NOT_READABLE" && (step.Method != call.Method || step.Path != call.Path || step.Input != want.Input) {
		t.Errorf("%s: the readable step names %s %s with input %q, want its real call %s %s with input %q",
			what, step.Method, step.Path, step.Input, call.Method, call.Path, want.Input)
	}
	if step.Verdict != want.Verdict || step.Code != want.Code || step.Reason != want.Reason || !strings.Contains(step.Message, want.Message) {
		t.Errorf("%s: the step is %+v, want %s; its call answered %d %s", what, step, want, call.Status, call.Body)
		return
	}
	apitest.RequireStepAsCall(t, what, step, call, want)
}
