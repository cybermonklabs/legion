//go:build testhooks

package sharedcatalogue

import (
	"context"
	"crypto/sha256"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestMain runs the tests under cmdtest.Run, which removes the servers that they built.
func TestMain(m *testing.M) {
	os.Exit(cmdtest.Run(func() int { return testserver.RunTests(m) }))
}

const (
	sharedCatalogueMember = "catalogue-limited@example.com"
	sharedCatalogueEntry  = "dispatch://lens_kind/botec"
	sharedCatalogueOther  = "dispatch://lens_kind/five-whys"
)

var sharedCatalogueViewer = store.Viewer{Person: sharedCatalogueMember, Sees: []string{"CATALOGUE", "CATOTHER"}}

var sharedCatalogueRoutes = []string{
	"GET /api/v1/lenses",
	"GET /api/v1/reference-targets",
	"GET /api/v1/references",
	"GET /api/v2/nodes",
	"GET /api/v2/references",
	"POST /api/v1/issues/{key}/nodes/{id}/pointers",
	"POST /api/v1/issues/{key}/nodes/{id}/state",
	"POST /api/v1/issues/{key}/risks",
	"POST /api/v2/issues/{key}/lenses",
}

type sharedCatalogueNode struct {
	kind, id, reason string
}

func (n sharedCatalogueNode) address() string { return "dispatch://" + n.kind + "/" + n.id }

type sharedCatalogueText struct {
	words, reference string
}

type sharedCatalogueFixture struct {
	tour          *testserver.RouteTour
	answering     *api.ServerForTest
	requests      *http.ServeMux
	roles         storetest.RequestRoles
	issue         string
	otherIssue    string
	unseenIssue   string
	requirement   string
	source        string
	otherSource   string
	fullLens      string
	probeLens     string
	unseenLens    string
	cookie        *http.Cookie
	personal      string
	scoped        string
	scopeless     string
	agentCaller   testserver.TourCaller
	denied        []sharedCatalogueNode
	readable      []sharedCatalogueNode
	protectedRows []int64
	texts         map[string]sharedCatalogueText
}

// TestALimitedMemberUsesTheSharedCatalogueAlone holds a limited member to the one exception of the row policies: they read
// the kinds of lens and the sources that those name, and point at both, while every other row of the deployment stays
// closed to them. It runs while nothing is private and beside a private project that the member does not see.
//
// The handlers of sharedCatalogueRoutes work on a request pool with row security on, behind the gates of the served
// server. The gate that refuses a limited member a read of the graph is off for them, so the policies alone answer.
//
// The case every-other-deployment-row gives each relation of the row-security registry one outcome. A table that can hold
// a row of the deployment, or a relation that ends at one, is a subtest: it plants such a row and reads it under the
// request role as a limited and as a full member. A table that the registry leaves without a policy is logged by name. A
// view is proved where it reads its tables as its caller and each table with a policy is proved. The planted rows hold
// stored keys alone, in a database of their own whose constraints and triggers are off, so they show what a policy answers
// for the keys and not that a writer stores them.
//
// With -shared-catalogue-control, which names a way to break the rule, the test must fail.
func TestALimitedMemberUsesTheSharedCatalogueAlone(t *testing.T) {
	t.Parallel()
	for _, private := range []bool{false, true} {
		t.Run(fmt.Sprintf("private=%t", private), func(t *testing.T) {
			f := newSharedCatalogueFixture(t, private)
			for _, credential := range []struct {
				name   string
				as     testserver.TourCaller
				source string
			}{
				{"sign-in", testserver.TourCaller{Cookie: f.cookie}, f.source},
				{"personal-token", testserver.TourBearer(f.personal), f.otherSource},
			} {
				t.Run(credential.name, func(t *testing.T) {
					if *sharedCatalogueControl == sharedCatalogueSignInOnly && credential.as.Cookie == nil {
						defer f.withoutException(t)()
					}
					t.Run("uses-the-catalogue", func(t *testing.T) { f.uses(t, credential.as, credential.source) })
					t.Run("later-operator-entry", func(t *testing.T) { f.later(t, credential.as) })
					t.Run("excluded-nodes", func(t *testing.T) { f.excluded(t, credential.as) })
					t.Run("forbidden-writes", func(t *testing.T) { f.forbiddenWrites(t, credential.as) })
				})
			}
			t.Run("raw-excluded-rows", func(t *testing.T) { f.rawExcluded(t) })
			t.Run("raw-forbidden-writes", func(t *testing.T) { f.rawForbiddenWrites(t) })
			t.Run("every-other-deployment-row", func(t *testing.T) { sharedCatalogueCensus(t, private) })
			t.Run("agent-credentials", func(t *testing.T) { f.agent(t) })
			t.Run("retired-kind", func(t *testing.T) { f.retired(t) })
			t.Run("other-callers", func(t *testing.T) { f.otherCallers(t) })
		})
	}
}

func newSharedCatalogueFixture(t *testing.T, private bool) *sharedCatalogueFixture {
	t.Helper()
	tour := testserver.NewRouteTour(t)
	database := tour.Database
	issue := apitest.CreateInteractionIssue(t, tour.Handler, "CATALOGUE", "Uses the catalogue", ":::requirement{#r1}\nUse the shared catalogue.\n:::\n")
	other := apitest.CreateInteractionIssue(t, tour.Handler, "CATOTHER", "Another project of the member", "Other work.\n")
	unseen := apitest.CreateInteractionIssue(t, tour.Handler, "CATUNSEEN", "A project that the member does not see", "Unseen work.\n")
	apitest.CreateTestProject(t, tour.Handler, "CATPRIVATE")
	testserver.AwaitSettled(t, database, issue.PrimaryArtifactID, other.PrimaryArtifactID, unseen.PrimaryArtifactID)
	for _, project := range []string{"CATALOGUE", "CATOTHER"} {
		testserver.SeedMember(t, database, tour.Served.Deps, sharedCatalogueMember, model.MemberAnswerRestricted, project)
	}
	if private {
		apitest.SeedExec(t, database, "an unrelated private project", `update projects set visibility = 'private' where key = 'CATPRIVATE'`)
	}
	f := &sharedCatalogueFixture{tour: tour, issue: issue.Key, otherIssue: other.Key, unseenIssue: unseen.Key}
	if err := database.Pool.QueryRow(t.Context(), `select ref_key || '#r1' from artifacts where id = $1::uuid`, issue.PrimaryArtifactID).Scan(&f.requirement); err != nil {
		t.Fatal(err)
	}
	f.signIn(t)

	f.requireUnfilledClosed(t)
	storetest.AsFilled(t, database)
	f.serveOnRequests(t)
	const sourceOf = `select to_id from graph_tuples where from_kind = 'lens_kind' and from_id = $1 and kind = 'constrained_by'`
	if err := database.Pool.QueryRow(t.Context(), sourceOf, "botec").Scan(&f.source); err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(t.Context(), sourceOf, "five-whys").Scan(&f.otherSource); err != nil {
		t.Fatal(err)
	}
	f.texts = map[string]sharedCatalogueText{
		sharedCatalogueEntry: {words: "BOTEC, the back-of-the-envelope calculation"},
		sharedCatalogueOther: {words: "the five whys: ask why until the root cause shows"},
		"dispatch://constraint/" + f.source: {
			words:     `Jon Bentley, "Programming Pearls: The Back of the Envelope", Communications of the ACM, March 1984`,
			reference: "Communications of the ACM 27(3), March 1984, pp. 180–184; doi:10.1145/357994.381168",
		},
		"dispatch://constraint/" + f.otherSource: {
			words:     "Taiichi Ohno, Toyota Production System: Beyond Large-Scale Production, Productivity Press, 1988; first published in Japanese as Toyota seisan hoshiki, Diamond, 1978",
			reference: `ch. 2 "Evolution of the Toyota Production System", first section "Repeating Why Five Times", p. 17; ISBN 0-915299-14-3`,
		},
	}
	f.fullLens = f.lens(t, testserver.TourPerson("alice"), f.issue, "pre-mortem")
	f.probeLens = f.lens(t, testserver.TourPerson("alice"), f.otherIssue, "botec")
	f.unseenLens = f.lens(t, testserver.TourPerson("alice"), f.unseenIssue, "botec")
	priority := f.call(t, testserver.TourPerson("alice"), http.MethodPost, "/api/v2/priorities", map[string]any{"id": "catalogue-priority", "title": "A priority of the deployment"})
	requireSharedCatalogueStatus(t, "write a priority of the deployment", priority, http.StatusCreated)
	f.seedExcluded(t)
	breakSharedCatalogue(t, database)
	return f
}

type sessionOrHeader struct {
	cookie identity.CookieIdentity
	header identity.HeaderIdentity
}

func (signIn sessionOrHeader) Login(r *http.Request) (string, error) {
	if _, ok := auth.SessionFromRequest(r, signIn.cookie.SigningKey); ok {
		return signIn.cookie.Login(r)
	}
	return signIn.header.Login(r)
}

func (f *sharedCatalogueFixture) signIn(t *testing.T) {
	t.Helper()
	database, served := f.tour.Database, f.tour.Served
	f.personal = testserver.PersonalTokenOwnedBy(t, database, sharedCatalogueMember, model.ScopePerson)
	f.scoped = testserver.PersonalTokenOwnedBy(t, database, sharedCatalogueMember, model.ScopePerson)
	f.scopeless = testserver.PersonalTokenOwnedBy(t, database, sharedCatalogueMember)
	hash := sha256.Sum256([]byte(f.scoped))
	apitest.SeedExec(t, database, "a token's project list", `update agent_tokens set projects = '{CATALOGUE}' where token_hash = $1`, hash[:])

	people := peoplestore.NewPgPeopleStore(database.Pool, apitest.TestSigningKey, nil)
	if err := people.SignIn(t.Context(), sharedCatalogueMember, "catalogue-refresh-token", "Limited Member"); err != nil {
		t.Fatal(err)
	}
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	generation, err := sessions.EnsureSession(t.Context(), sharedCatalogueMember)
	if err != nil {
		t.Fatal(err)
	}
	if f.cookie, err = http.ParseSetCookie(auth.IssueSessionCookie(sharedCatalogueMember, generation, apitest.TestSigningKey, false)); err != nil {
		t.Fatal(err)
	}
	deps := api.ServerDepsForTest(served)
	previous := deps.Identity
	deps.Identity = sessionOrHeader{
		cookie: identity.CookieIdentity{
			SigningKey: apitest.TestSigningKey, Sessions: sessions,
			Membership: &identity.Membership{People: people},
		},
		header: apitest.HeaderIdentity(database),
	}
	testcleanup.Add(t, func() { deps.Identity = previous })

	caller := testserver.NewBrokerCaller(t)
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Person, answer.Projects = sharedCatalogueMember, []string{"CATALOGUE"}
	f.tour.BrokerSays("catalogue-agent-token", answer)
	f.agentCaller = testserver.TourCaller{Token: "catalogue-agent-token", Broker: caller}
}

func (f *sharedCatalogueFixture) serveOnRequests(t *testing.T) {
	t.Helper()
	deps := f.tour.Served.Deps
	deps.Store = storetest.Request(t, f.tour.Database)
	deps.Requests = deps.Store
	f.answering = testserver.DirectServer(deps)
	// A server runs what a request leaves for after its answer on the store of the tables' owner. This one has the request store alone.
	api.ServerDetachedForTest(f.answering).Close()
	answers := map[string]core.ApiRoute{}
	for _, route := range api.ServerRoutesForTest(f.answering) {
		answers[route.Method+" "+route.Pattern] = route
	}
	f.requests = http.NewServeMux()
	f.requests.Handle("/", f.tour.Handler)
	var mounted []string
	for _, route := range api.ServerRoutesForTest(f.tour.Served) {
		name := route.Method + " " + route.Pattern
		if !slices.Contains(sharedCatalogueRoutes, name) {
			continue
		}
		answer := answers[name]
		if route.Sight == routing.SightOpenOnly {
			route.Sight = routing.SightFiltered
		}
		route.OnRequestPool = true
		route.Handler = func(w http.ResponseWriter, r *http.Request) {
			answer.Handler(w, r.WithContext(f.roles.Watch(r.Context(), name)))
		}
		f.requests.HandleFunc(name, api.ServerRouteHandlerForTest(f.tour.Served, route))
		mounted = append(mounted, name)
	}
	slices.Sort(mounted)
	if !slices.Equal(mounted, sharedCatalogueRoutes) {
		t.Fatalf("the request pool serves %v, want %v", mounted, sharedCatalogueRoutes)
	}
}

func personalTokenActorBody(fields map[string]any) map[string]any {
	body := map[string]any{"actor": map[string]any{"kind": "session", "id": apitest.ActingSession}}
	maps.Copy(body, fields)
	return body
}

func (f *sharedCatalogueFixture) call(t *testing.T, as testserver.TourCaller, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	if as.Token != "" && as.Broker == nil && method == http.MethodPost {
		body = personalTokenActorBody(body.(map[string]any))
	}
	route := core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: method, Pattern: path}})
	request := f.tour.Request(t, *route, testserver.TourRequest{As: as, Body: body}, "")
	_, pattern := f.requests.Handler(request)
	f.roles.Take()
	response := httptest.NewRecorder()
	f.requests.ServeHTTP(response, request)
	if pattern != "/" && response.Code < http.StatusMultipleChoices {
		f.roles.Take().Require(t, method+" "+path, store.RequestRole)
	}
	return response
}

func requireSharedCatalogueStatus(t *testing.T, what string, response *httptest.ResponseRecorder, status int) {
	t.Helper()
	if response.Code != status {
		t.Fatalf("%s: status=%d body=%s, want %d", what, response.Code, response.Body.String(), status)
	}
}

func (f *sharedCatalogueFixture) invoke(t *testing.T, as testserver.TourCaller, issue, kind string) *httptest.ResponseRecorder {
	t.Helper()
	return f.call(t, as, http.MethodPost, "/api/v2/issues/"+issue+"/lenses", map[string]any{"on": "dispatch://" + issue, "kind": kind})
}

func (f *sharedCatalogueFixture) lens(t *testing.T, as testserver.TourCaller, issue, kind string) string {
	t.Helper()
	response := f.invoke(t, as, issue, kind)
	requireSharedCatalogueStatus(t, "invoke a "+kind+" lens on "+issue, response, http.StatusCreated)
	return apitest.DecodeBody[issuekit.LensInvoked](t, response).ID
}

func (f *sharedCatalogueFixture) point(t *testing.T, as testserver.TourCaller, issue, node string, pointer map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return f.call(t, as, http.MethodPost, "/api/v1/issues/"+issue+apitest.NodePath(node, "pointers"), pointer)
}

func (f *sharedCatalogueFixture) edges(t *testing.T, as testserver.TourCaller, version, from, kind string) []string {
	t.Helper()
	response := f.call(t, as, http.MethodGet, "/api/"+version+"/references?"+url.Values{"from": {from}, "kind": {kind}}.Encode(), nil)
	requireSharedCatalogueStatus(t, "read the "+kind+" of "+from, response, http.StatusOK)
	var edges []graph.GraphEdgeRead
	if version == "v1" {
		edges = apitest.DecodeBody[graph.GraphReferencesRead](t, response).Edges
	} else {
		for _, item := range apitest.DecodeBody[graph.ReferencesV2ForTest](t, response).Items {
			edges = append(edges, item.GraphEdgeRead)
		}
	}
	ends := make([]string, len(edges))
	for index, edge := range edges {
		if want, known := f.texts[edge.Node.Ref]; known && (edge.Excerpt == nil || edge.Excerpt.Text != want.words) {
			t.Fatalf("the %s of %s at %s on %s reads %+v, want the words %q", kind, from, edge.Node.Ref, version, edge.Excerpt, want.words)
		}
		ends[index] = edge.Node.Ref
	}
	return ends
}

func (f *sharedCatalogueFixture) requireEdge(t *testing.T, as testserver.TourCaller, from, kind, to string) {
	t.Helper()
	for _, version := range []string{"v1", "v2"} {
		if ends := f.edges(t, as, version, from, kind); !slices.Contains(ends, to) {
			t.Fatalf("the member reads the %s of %s at %v on %s, want %s among them", kind, from, ends, version, to)
		}
	}
}

func (f *sharedCatalogueFixture) requireNode(t *testing.T, as testserver.TourCaller, node sharedCatalogueNode) {
	t.Helper()
	response := f.call(t, as, http.MethodGet, "/api/v1/references?"+url.Values{"from": {node.address()}, "view": {"node"}}.Encode(), nil)
	requireSharedCatalogueStatus(t, "read "+node.address(), response, http.StatusOK)
	if read := apitest.DecodeBody[graph.GraphReferencesRead](t, response).Node; read.Ref != node.address() || read.Kind != node.kind || read.ID != node.id {
		t.Fatalf("%s reads without its identity: %s", node.address(), response.Body.String())
	}
	want, known := f.texts[node.address()]
	if !known {
		t.Fatalf("the fixture holds no expected words for %s", node.address())
	}
	response = f.call(t, as, http.MethodGet, "/api/v1/reference-targets?"+url.Values{"ref": {node.address()}}.Encode(), nil)
	requireSharedCatalogueStatus(t, "read the words of "+node.address(), response, http.StatusOK)
	targets := apitest.DecodeBody[displaymodel.ReferenceTargets](t, response).Targets
	if len(targets) != 1 || targets[0].Ref != node.address() || targets[0].Kind != node.kind || targets[0].Gone || targets[0].Name != want.words {
		t.Fatalf("%s reads as %s, want its identity and the words %q", node.address(), response.Body.String(), want.words)
	}
}

func (f *sharedCatalogueFixture) under(t *testing.T, viewer *store.Viewer, read func(pgx.Tx)) {
	t.Helper()
	tx, err := f.tour.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(t.Context()))
	if viewer != nil {
		if err := store.SetViewer(t.Context(), tx, *viewer); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(t.Context(), `set local role `+store.RequestRole); err != nil {
		t.Fatal(err)
	}
	read(tx)
}

func (f *sharedCatalogueFixture) requireUnfilledClosed(t *testing.T) {
	t.Helper()
	const count = `select count(*) from graph_nodes where kind in ('lens_kind', 'constraint')`
	var unfilled, seen int
	if err := f.tour.Database.Pool.QueryRow(t.Context(), count+` and subject_project is null and owner is null`).Scan(&unfilled); err != nil || unfilled == 0 {
		t.Fatalf("the seeded catalogue holds %d nodes with no stored key (%v), so the fixture proves nothing of them", unfilled, err)
	}
	f.under(t, &sharedCatalogueViewer, func(tx pgx.Tx) {
		if err := tx.QueryRow(t.Context(), count).Scan(&seen); err != nil || seen != 0 {
			t.Fatalf("the member reads %d nodes of a catalogue with no stored key: %v", seen, err)
		}
	})
}

var sharedCatalogueState = []string{
	"graph_nodes", "graph_tuples", "refs", "block_refs", "ask_block_refs", "comment_block_refs", "message_block_refs",
	"priority_nodes", "priority_tuples", "events",
}

func (f *sharedCatalogueFixture) settle(t *testing.T) {
	t.Helper()
	testserver.AwaitBackgroundWrites(t, f.tour.Served)
	testserver.AwaitBackgroundWrites(t, f.answering)
}

func (f *sharedCatalogueFixture) state(t *testing.T) map[string][]string {
	t.Helper()
	f.settle(t)
	state := map[string][]string{}
	for _, table := range sharedCatalogueState {
		rows, err := f.tour.Database.Pool.Query(t.Context(), `select to_jsonb(t)::text from public.`+table+` t order by 1`)
		if err != nil {
			t.Fatal(err)
		}
		if state[table], err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			t.Fatal(err)
		}
	}
	return state
}

func (f *sharedCatalogueFixture) requireState(t *testing.T, before map[string][]string) {
	t.Helper()
	after := f.state(t)
	for _, table := range sharedCatalogueState {
		for _, row := range after[table] {
			if !slices.Contains(before[table], row) {
				t.Errorf("a refused write left a row in %s: %s", table, row)
			}
		}
		for _, row := range before[table] {
			if !slices.Contains(after[table], row) {
				t.Errorf("a refused write changed or removed a row of %s: %s", table, row)
			}
		}
	}
}

func (f *sharedCatalogueFixture) add(t *testing.T, id string) (source string) {
	t.Helper()
	kind := graphstore.LensKind{
		ID: id, Words: "The words of " + id, Source: "The source of " + id, Reference: "The reference of " + id,
	}
	if err := pgx.BeginFunc(t.Context(), f.tour.Database.Pool, func(tx pgx.Tx) (err error) {
		source, err = graphstore.AddLensKind(t.Context(), tx, kind, time.Now().UTC())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.texts["dispatch://lens_kind/"+id] = sharedCatalogueText{words: kind.Words}
	f.texts["dispatch://constraint/"+source] = sharedCatalogueText{words: kind.Source, reference: kind.Reference}
	return source
}
