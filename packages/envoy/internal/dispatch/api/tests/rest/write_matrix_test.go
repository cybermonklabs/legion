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

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type writeMatrixFamily struct {
	name    string
	private string
	public  string
	options func(t *testing.T) testserver.TestServerOptions
	fill    func(t *testing.T, fill writeMatrixFill) error
	cases   []writeMatrixCase
	// tests share the family's cells, each a tool as one class, and unreadableTests share its states
	// whose row a caller may not read. Each test runs its lane alone, so that none lasts long.
	tests, unreadableTests []func(*testing.T)
}

var (
	writeMatrixFamilies = map[string]writeMatrixFamily{}
	writeMatrixTests    = map[string]bool{}
)

func registerWriteMatrixFamily(family writeMatrixFamily) bool {
	if _, held := writeMatrixFamilies[family.name]; held {
		panic("the write matrix registers the family " + family.name + " twice")
	}
	if len(family.tests) == 0 {
		panic("the write matrix family " + family.name + " lists no test, so none of its cells would run")
	}
	for _, test := range slices.Concat(family.tests, family.unreadableTests) {
		if writeMatrixTests[apitest.TestName(test)] {
			panic(apitest.TestName(test) + " is listed twice, and the cells of its place in the write matrix family " + family.name + " would not run")
		}
		writeMatrixTests[apitest.TestName(test)] = true
	}
	writeMatrixFamilies[family.name] = family
	return true
}

type writeMatrixFill struct {
	ctx      context.Context
	database *store.Store
	handler  http.Handler
	deps     core.Deps
}

func (fill writeMatrixFill) AsPerson(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	fill.handler.ServeHTTP(response, apitest.WithPerson(apitest.BrokerRequest(t, method, path, body, "", ""), apitest.BrokerTestPerson))
	return response
}

func (fill writeMatrixFill) Exec(what, sql string, args ...any) error {
	if _, err := fill.database.Pool.Exec(fill.ctx, sql, args...); err != nil {
		return fmt.Errorf("write %s: %w", what, err)
	}
	return nil
}

func (fill writeMatrixFill) listOnWritingPersonalToken(projects ...string) error {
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

// writeMatrixFixture holds the rows of the named families alone, since the first test of a
// key pays for its fill. The key names the families because one template serves each key.
func writeMatrixFixture(t *testing.T, families ...string) storetest.Filled {
	t.Helper()
	base := testserver.WriteFixture(t)
	names := slices.Sorted(slices.Values(families))
	return storetest.Filled{Key: "api write matrix (" + strings.Join(names, ", ") + ")", From: &base, Fill: func(ctx context.Context, database *store.Store) error {
		fill := writeMatrixFill{ctx: ctx, database: database}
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
			if err := registeredWriteMatrixFamily(t, name).fill(t, fill); err != nil {
				return fmt.Errorf("fill the %s family's states: %w", name, err)
			}
		}
		return nil
	}}
}

var filledWriteMatrices sync.Map

// fillWriteMatrixAlone fills the fixture of the named families for the tests that share it,
// where no test did. Call it before t.Parallel(), while no other test of the shard runs: beside
// seven of them a fill gets so little CPU that it takes a third of the cap of the first test's case.
func fillWriteMatrixAlone(t *testing.T, families ...string) storetest.Filled {
	t.Helper()
	fixture := writeMatrixFixture(t, families...)
	if _, filled := filledWriteMatrices.LoadOrStore(fixture.Key, true); !filled {
		storetest.OpenFilled(t, fixture)
	}
	return fixture
}

var writeMatrixClasses = []string{
	"browser", "person-broker", "person-pod", "project-scoped", "service-broker", "box-sign-in", "results-only", "approve-only",
	"delegated", "read-only-broker", "cut", "read-only-personal", "writing-personal", "shared-agent", "service-token",
	"project-scoped-unseen", "project-scoped-restricted",
}

// walkedRefusals are the limited tokens that a test of their own sends to every route, each with the
// refusal that the token gets there before a handler. The matrix leaves out the rows that want it, and
// keeps each row where such a token is let through or is refused otherwise.
var walkedRefusals = map[string]string{
	"results-only": "RESULTS_ONLY_TOKEN", "approve-only": "APPROVE_ONLY_TOKEN",
	"read-only-broker": "READ_ONLY_TOKEN", "cut": "READ_ONLY_TOKEN", "read-only-personal": "READ_ONLY_TOKEN",
}

func walkedElsewhere(each writeMatrixCase, class string) bool {
	refusal, walked := walkedRefusals[class]
	return walked && matrixWantOf(each, apitest.CredentialClass{Name: class}) == apitest.CallRefused(refusal)
}

type writeMatrixCase struct {
	tool       string
	state      string
	targets    map[string]string
	arguments  map[string]any
	added      map[string]any
	lookup     map[string]string
	want       func(class apitest.CredentialClass) apitest.CallWant
	pod        *apitest.CallWant
	delegated  *apitest.CallWant
	unseen     *apitest.CallWant
	restricted *apitest.CallWant
}

func matrixWantOf(each writeMatrixCase, class apitest.CredentialClass) apitest.CallWant {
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
		if want := each.want(person); want.NoRoute {
			return want
		}
		return apitest.CallRefused("DELEGATION_ONLY_TOKEN")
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
		case want.NoRoute:
			return want
		case matrixRowsHiddenAtTheGate[each.tool], matrixTargetHiddenAtTheGate(each),
			each.tool == "dispatch_result" && each.targets["issue"] == "":
			return apitest.CallRefused("PROJECT_SCOPE")
		case !want.Taken && (want.Code == "PROJECT_SCOPE" || matrixBeforeTheTargets[want.Code]):
			return want
		}
		return apitest.CallWant{}
	}
	return each.want(class)
}

var matrixBeforeTheTargets = map[string]bool{
	"OAUTH_SCOPE_REQUIRED": true, "ACTOR_SESSION_MISMATCH": true, "SESSION_SCOPE": true, "ISSUE_CREATE_SCOPE_REQUIRED": true,
	"PROJECT_SCOPE_DEPLOYMENT": true,
}

func matrixBodyBeforeTheTarget(code string) *apitest.CallWant {
	return new(apitest.CallRefused(code))
}

var matrixRowsHiddenAtTheGate = map[string]bool{
	"dispatch_edit_comment": true, "dispatch_delete_comment": true, "dispatch_resolve_comment": true,
	"dispatch_edit_message": true, "dispatch_delete_message": true, "dispatch_edit_ask": true, "dispatch_resolve_ask": true,
}

func matrixTargetHiddenAtTheGate(each writeMatrixCase) bool {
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

const matrixRestrictedPerson = "matrix-restricted@example.com"

func restrictedCredentialClass(t *testing.T, project string, rig *testserver.BrokerTokenRig) apitest.CredentialClass {
	t.Helper()
	caller := testserver.NewBrokerCaller(t)
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Person, answer.Projects = matrixRestrictedPerson, []string{project}
	apitest.SeedExec(t, rig.Database, "the restricted member", `insert into people (email, member_kind) values ($1, $2)
		on conflict (email) do update set member_kind = excluded.member_kind`, matrixRestrictedPerson, string(model.MemberRestricted))
	rig.Broker.Says("restricted", answer)
	return apitest.CredentialClass{Name: "project-scoped-restricted", Session: apitest.BrokerTestSession, Request: func(t *testing.T, method, path string, body any) *http.Request {
		return caller.Presenting(t, method, path, "restricted", body)
	}}
}

// A target that its caller may not read answers 404, or the write is taken where the caller reads it.
func wantTargetNotReadable() apitest.CallWant {
	return apitest.CallWant{Taken: true, Status: http.StatusNotFound}
}

var targetHidden = apitest.CallWant{Status: http.StatusNotFound}

var matrixDelegatedTaken = apitest.CallTaken()

func runWriteMatrix(t *testing.T, family string) {
	matrix := registeredWriteMatrixFamily(t, family)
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
			for column, name := range writeMatrixClasses {
				if (row*len(writeMatrixClasses)+column)%len(matrix.tests) != lane {
					continue
				}
				cases := slices.DeleteFunc(slices.Clone(matrix.cases), func(each writeMatrixCase) bool {
					return each.tool != tool || walkedElsewhere(each, name)
				})
				if len(cases) == 0 {
					continue
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					rig := newWriteMatrixRig(t, matrix, name)
					rig.RunEach(t, cases)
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

func registeredWriteMatrixFamily(t *testing.T, family string) writeMatrixFamily {
	t.Helper()
	matrix, registered := writeMatrixFamilies[family]
	if !registered {
		t.Fatalf("no write matrix family %s is registered", family)
	}
	return matrix
}

type writeMatrixRig struct {
	testserver.WriteRig
	class apitest.CredentialClass
}

func newWriteMatrixRig(t *testing.T, family writeMatrixFamily, name string) writeMatrixRig {
	t.Helper()
	var options testserver.TestServerOptions
	if family.options != nil {
		options = family.options(t)
	}
	rig := testserver.NewWriteRigOn(t, writeMatrixFixture(t, family.name), options)
	private := family.private
	if private == "" {
		private = apitest.PrivateTestProject
	}
	public := family.public
	if public == "" {
		public = apitest.BrokerTestProject
	}
	rig.Classes = append(rig.Classes, testserver.UnseenCredentialClass(t, private, rig.BrokerTokenRig), restrictedCredentialClass(t, public, rig.BrokerTokenRig))
	var names []string
	for _, class := range rig.Classes {
		names = append(names, class.Name)
	}
	if !slices.Equal(names, writeMatrixClasses) {
		t.Fatalf("credentialClasses gives %v, and the matrix asks as %v: name each class the matrix asks as", names, writeMatrixClasses)
	}
	return writeMatrixRig{WriteRig: rig, class: rig.Class(t, name)}
}

func (rig writeMatrixRig) targets(t *testing.T, each writeMatrixCase) map[string]string {
	t.Helper()
	targets := maps.Clone(each.targets)
	for name, statement := range each.lookup {
		if targets == nil {
			targets = map[string]string{}
		}
		targets[name] = rig.RowID(t, statement)
	}
	return targets
}

var matrixRowName = regexp.MustCompile(`[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}|\bMX[A-Z]*(?:-[0-9]+)?\b`)

// matrixRowsNamed are the rows that a case names and that must be stored. A project create names the
// key it takes, and a case of a missing row says so in its state.
func matrixRowsNamed(t *testing.T, each writeMatrixCase, targets map[string]string) []string {
	t.Helper()
	if each.tool == "dispatch_project" || strings.Contains(each.state, "missing") {
		return nil
	}
	encoded, err := json.Marshal([]any{targets, each.arguments})
	if err != nil {
		t.Fatal(err)
	}
	named := matrixRowName.FindAllString(string(encoded), -1)
	return slices.DeleteFunc(named, func(id string) bool { return id == writeMissingID })
}

func (rig writeMatrixRig) Run(t *testing.T, each writeMatrixCase) {
	t.Helper()
	rig.RunEach(t, []writeMatrixCase{each})
}

// RunEach makes the call of each case in order on one server. It reads every target first, since a
// call can change the row that a later case looks up.
func (rig writeMatrixRig) RunEach(t *testing.T, cases []writeMatrixCase) {
	t.Helper()
	targets := make([]map[string]string, len(cases))
	for index, each := range cases {
		targets[index] = rig.targets(t, each)
		rig.RequireRowsHeld(t, each.tool+" on "+each.state, matrixRowsNamed(t, each, targets[index])...)
	}
	for index, each := range cases {
		want := matrixWantOf(each, rig.class)
		if want.NoRoute {
			continue
		}
		call := rig.MakeCall(t, rig.class, each.tool, callArguments(targets[index], each.arguments), each.added)
		apitest.RequireCall(t, each.tool+" on "+each.state+" as "+rig.class.Name, call, want)
	}
}
