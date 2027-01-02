//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	goingIssuePatch   = "PATCH /api/v2/issues/{key}"
	goingAskState     = "PUT /api/v2/asks/{id}/state"
	goingCatalogueFor = "build the catalogue of the served /api/v2 table"
)

func servedV2Routes() []core.ApiRouteForTest {
	return requestkit.ServedAtForTest(core.ApiV2ForTest, api.ServerRoutesForTest((&api.ServerForTest{Server: &core.Server{}})))
}

func TestServersOfOneRouteTableShareItsCatalogue(t *testing.T) {
	t.Parallel()
	first := api.ServerGoingAPIForTest(newHeaderCommandWitness(t).Server).Operations()
	second := api.ServerGoingAPIForTest(newHeaderCommandWitness(t).Server).Operations()
	if len(first) == 0 || len(second) == 0 {
		t.Fatalf("the servers' catalogues hold %d and %d operations", len(first), len(second))
	}
	if &first[0] != &second[0] {
		t.Fatal("the second server built the catalogue of the same route table again")
	}
}

func TestTheGoingCatalogueIsTheServedRouteTable(t *testing.T) {
	t.Parallel()
	served := servedV2Routes()
	catalogue, err := api.BuildGoingAPIForTest(served)
	if err != nil {
		t.Fatalf("%s: %v", goingCatalogueFor, err)
	}
	if len(catalogue.Operations()) == 0 {
		t.Fatal("the catalogue enumerated nothing: no operation was read from the served table")
	}
	operation, held := catalogue.Named(goingIssuePatch)
	if !held {
		t.Fatalf("the catalogue holds no %s, and the table serves it", goingIssuePatch)
	}
	switch {
	case operation.Description == "":
		t.Errorf("%s carries no description", goingIssuePatch)
	case len(operation.Body) == 0:
		t.Errorf("%s carries no body schema", goingIssuePatch)
	case operation.Group != "issues":
		t.Errorf("%s is grouped under %q, want issues", goingIssuePatch, operation.Group)
	case !operation.Writes():
		t.Errorf("%s is read as a read", goingIssuePatch)
	}
	var body map[string]any
	if err := json.Unmarshal(operation.Body, &body); err != nil {
		t.Fatalf("the body schema of %s is no JSON schema: %v", goingIssuePatch, err)
	}
	if len(body) == 0 {
		t.Errorf("the body schema of %s is empty", goingIssuePatch)
	}
	without := slices.DeleteFunc(slices.Clone(served), func(route core.ApiRouteForTest) bool {
		return route.Method+" "+route.Pattern == goingIssuePatch
	})
	if len(without) == len(served) {
		t.Fatalf("the control removed no route named %s", goingIssuePatch)
	}
	shorter, err := api.BuildGoingAPIForTest(without)
	if err != nil {
		t.Fatalf("%s without one route: %v", goingCatalogueFor, err)
	}
	if _, stale := shorter.Named(goingIssuePatch); stale {
		t.Fatalf("the catalogue still holds %s after the table stopped serving it, so it is not read from the table", goingIssuePatch)
	}
}

func TestEveryRouteAnUndoCallsRefusesAPlanThatChanged(t *testing.T) {
	t.Parallel()
	served := servedV2Routes()
	catalogue, err := api.BuildGoingAPIForTest(served)
	if err != nil {
		t.Fatalf("%s: %v", goingCatalogueFor, err)
	}
	byName := make(map[[2]string]core.ApiRouteForTest, len(served))
	for _, route := range served {
		byName[[2]string{route.Method, route.Pattern}] = route
	}
	mounts := catalogue.Mounts()
	walked, leftOut, unpoliced := map[[2]string]bool{}, 0, 0
	for _, operation := range catalogue.Operations() {
		for _, undo := range operation.Undo.Calls() {
			name := [2]string{undo.Method, undo.Pattern}
			if !undo.Made() || walked[name] {
				continue
			}
			walked[name] = true
			route, held := byName[name]
			if !held {
				t.Errorf("%s reverses through %s %s, which the table does not serve", operation.Name, name[0], name[1])
				continue
			}
			if _, own := catalogue.Named(name[0] + " " + name[1]); !own {
				leftOut++
			}
			if !mounts[name] {
				t.Errorf("%s %s reverses %s, and the catalogue does not mount it as a write the bar sends", name[0], name[1], operation.Name)
			}
			policed, refuses := api.PlanWritePolicyForTest(route, mounts)
			if !policed {
				unpoliced++
				continue
			}
			if !refuses {
				t.Errorf("%s %s reverses %s, and GOING_PLAN_CHANGED is not among its refusals", name[0], name[1], operation.Name)
			}
			without := maps.Clone(mounts)
			delete(without, name)
			if _, still := api.PlanWritePolicyForTest(route, without); still {
				t.Errorf("the control: %s %s still refuses a plan that changed once the catalogue does not mount it", name[0], name[1])
			}
		}
	}
	if len(walked) == 0 {
		t.Fatal("no operation of the catalogue declares an Undo, so no reversal route was walked")
	}
	t.Logf("%d reversal routes walked, %d of them not among the catalogue's own operations, %d whose refusals no list polices", len(walked), leftOut, unpoliced)
}

func TestTheGoingCatalogueHoldsOneOperationForEachArm(t *testing.T) {
	t.Parallel()
	catalogue, err := api.BuildGoingAPIForTest(servedV2Routes())
	if err != nil {
		t.Fatalf("%s: %v", goingCatalogueFor, err)
	}
	for _, state := range []string{"answered", "resolved", "retracted", "declined"} {
		name := goingAskState + " state=" + state
		operation, held := catalogue.Named(name)
		if !held {
			if slices.ContainsFunc(catalogue.LeftOut(), func(left goingapi.LeftOut) bool { return left.Name == name }) {
				continue
			}
			t.Errorf("the catalogue holds neither the operation %s nor a reason for leaving it out", name)
			continue
		}
		if operation.Picks["state"] != state {
			t.Errorf("%s picks state %v, want %q", name, operation.Picks["state"], state)
		}
		if len(operation.Body) == 0 {
			t.Errorf("%s carries no body schema of its own", name)
		}
	}
	if _, whole := catalogue.Named(goingAskState); whole {
		t.Errorf("the catalogue offers %s whole as well as by its arms", goingAskState)
	}
}

func TestTheGoingCatalogueLeavesOutWhatAPersonsSignInCannotCall(t *testing.T) {
	t.Parallel()
	served := servedV2Routes()
	catalogue, err := api.BuildGoingAPIForTest(served)
	if err != nil {
		t.Fatalf("%s: %v", goingCatalogueFor, err)
	}
	var daemon core.ApiRouteForTest
	for _, route := range served {
		if !core.CallerKindFactsPersonsOwnSignInOfForTest(core.CallerKindFactsOfForTest(route.Caller.Kind)) && route.Method != http.MethodGet {
			daemon = route
			break
		}
	}
	if daemon.Pattern == "" {
		t.Skip("the served table holds no write a person's own sign-in cannot call")
	}
	name := daemon.Method + " " + daemon.Pattern
	if _, offered := catalogue.Named(name); offered {
		t.Fatalf("the catalogue offers %s, which only %s may call", name, requestkit.CallerKindNameForTest(daemon.Caller.Kind))
	}
	left := slices.IndexFunc(catalogue.LeftOut(), func(out goingapi.LeftOut) bool { return out.Name == name })
	if left < 0 {
		t.Fatalf("the catalogue neither offers %s nor says why it leaves it out", name)
	}
	if reason := catalogue.LeftOut()[left].Reason; !strings.Contains(reason, requestkit.CallerKindNameForTest(daemon.Caller.Kind)) {
		t.Errorf("%s is left out as %q, which does not name its caller rule", name, reason)
	}
	asPerson := slices.Clone(served)
	for at, route := range asPerson {
		if route.Method+" "+route.Pattern == name {
			asPerson[at].Caller = core.CallerRuleForTest{Kind: core.CallerPersonForTest}
		}
	}
	opened, err := api.BuildGoingAPIForTest(asPerson)
	if err != nil {
		t.Fatalf("%s with that route opened to a person: %v", goingCatalogueFor, err)
	}
	if _, offered := opened.Named(name); !offered {
		if slices.ContainsFunc(opened.LeftOut(), func(out goingapi.LeftOut) bool {
			return strings.HasPrefix(out.Name, name) && out.Reason != ""
		}) {
			return
		}
		t.Fatalf("the control opened %s to a person and the catalogue still leaves it out, so the caller rule is not what it reads", name)
	}
}

func TestTheGoingCatalogueOffersTheSubscriptionRemovalsAPersonMakesInThePage(t *testing.T) {
	t.Parallel()
	catalogue, err := api.BuildGoingAPIForTest(servedV2Routes())
	if err != nil {
		t.Fatalf("%s: %v", goingCatalogueFor, err)
	}
	for _, name := range []string{"DELETE /api/v2/issues/{key}/subscribers/{session_id}", "DELETE /api/v2/artifacts/{id}/subscribers/{session_id}"} {
		if _, offered := catalogue.Named(name); !offered {
			left := slices.IndexFunc(catalogue.LeftOut(), func(out goingapi.LeftOut) bool { return out.Name == name })
			reason := "no reason"
			if left >= 0 {
				reason = catalogue.LeftOut()[left].Reason
			}
			t.Errorf("the catalogue does not offer %s, which a person sends from the page: %s", name, reason)
		}
	}
}

func TestTheGoingCatalogueOffersTheJSONFormOfAnUpload(t *testing.T) {
	t.Parallel()
	catalogue, err := api.BuildGoingAPIForTest(servedV2Routes())
	if err != nil {
		t.Fatalf("%s: %v", goingCatalogueFor, err)
	}
	for _, name := range []string{"POST /api/v2/issues/{key}/artifacts", "POST /api/v2/projects/{key}/artifacts"} {
		operation, offered := catalogue.Named(name)
		if !offered {
			t.Errorf("the catalogue does not offer %s, whose JSON body stores a markdown document", name)
			continue
		}
		var body map[string]any
		err := json.Unmarshal(operation.Body, &body)
		properties, _ := catalogue.Schema(body)["properties"].(map[string]any)
		if err != nil || properties["name"] == nil || properties["content"] == nil {
			t.Errorf("%s offers the body %s, want the JSON form with its name and content (%v)", name, operation.Body, err)
		}
	}
}

func TestTheGoingCatalogueSaysWhichOperationsReplayUnderAKey(t *testing.T) {
	t.Parallel()
	served := servedV2Routes()
	catalogue, err := api.BuildGoingAPIForTest(served)
	if err != nil {
		t.Fatalf("%s: %v", goingCatalogueFor, err)
	}
	answered, held := catalogue.Named(goingAskState + " state=answered")
	if !held || !answered.Keyed {
		t.Errorf("the answer of an ask is offered %t and keyed %t, want a keyed operation", held, answered.Keyed)
	}
	patch, held := catalogue.Named(goingIssuePatch)
	if !held || patch.Keyed {
		t.Errorf("%s, whose keying is chosen per request, is offered %t and keyed %t, want an unkeyed operation", goingIssuePatch, held, patch.Keyed)
	}
	checked := 0
	for _, route := range served {
		operation, offered := catalogue.Named(route.Method + " " + route.Pattern)
		if !offered || route.Method == http.MethodGet || !route.NoRequestKey {
			continue
		}
		checked++
		if operation.Keyed {
			t.Errorf("%s keeps no request key and is offered as keyed", operation.Name)
		}
	}
	if checked == 0 {
		t.Log("UNKNOWN: the served table offers no write that keeps no request key, so that case was not read")
	}
}

func TestTheGoingCatalogueChecksABodyAgainstTheSchemaItsRouteNames(t *testing.T) {
	t.Parallel()
	catalogue, err := api.BuildGoingAPIForTest(servedV2Routes())
	if err != nil {
		t.Fatalf("%s: %v", goingCatalogueFor, err)
	}
	for _, tc := range []struct{ call, refused string }{
		{`{"method":"POST","path":"/api/v2/issues/FERRY-1/comments","body":{"body":"The ferry is late."}}`, ""},
		{`{"method":"POST","path":"/api/v2/issues/FERRY-1/comments","body":{"words":"The ferry is late."}}`, "body.words is no member this route takes"},
		{`{"method":"POST","path":"/api/v2/issues/FERRY-1/comments","body":{"body":7}}`, "body.body must be string"},
		{`{"method":"POST","path":"/api/v2/ferries/FERRY-1/berths","body":{"body":"The ferry is late."}}`, "POST /api/v2/ferries/FERRY-1/berths is no operation of this Dispatch"},
		{`{"method":"POST","path":"/api/v2/artifacts/A1/reviews","body":{"state":"approved"}}`, ""},
		{`{"method":"POST","path":"/api/v2/artifacts/A1/reviews","body":{"state":"approved","version":3}}`, "body.version is no member a plan gives"},
	} {
		call, err := goingapi.ParseCall(json.RawMessage(tc.call))
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = catalogue.Resolve(call)
		switch {
		case tc.refused == "" && err != nil:
			names := slices.Collect(maps.Keys(catalogue.Definitions()))
			slices.Sort(names)
			t.Errorf("%s was refused: %v; the catalogue holds %d schemas, first %q", tc.call, err, len(names), names[:min(len(names), 5)])
		case tc.refused != "" && (err == nil || !strings.Contains(err.Error(), tc.refused)):
			t.Errorf("%s was answered %v, want a refusal naming %q", tc.call, err, tc.refused)
		}
	}
}

const goingAddedRoute = "POST /api/v2/issues/{key}/notes"

func goingRouteNamed(t *testing.T, routes []core.ApiRouteForTest, name string) core.ApiRouteForTest {
	t.Helper()
	at := slices.IndexFunc(routes, func(route core.ApiRouteForTest) bool { return route.Method+" "+route.Pattern == name })
	if at < 0 {
		t.Fatalf("the served table holds no %s", name)
	}
	return routes[at]
}

func goingWithAddedRoute(t *testing.T, served []core.ApiRouteForTest, going goingapi.Declared, caller core.CallerKind) []core.ApiRouteForTest {
	t.Helper()
	added := goingRouteNamed(t, served, "POST /api/v2/issues/{key}/comments")
	added.Pattern = strings.TrimPrefix(goingAddedRoute, "POST ")
	added.Description = "A route this test adds to the table and no route file declares."
	added.Going = going
	added.Caller = core.CallerRuleForTest{Kind: caller}
	return append(slices.Clone(served), added)
}

const (
	goingIssueComment   = "POST /api/v2/issues/{key}/comments"
	goingDocumentReview = "POST /api/v2/artifacts/{id}/reviews"
	goingBerthRoute     = "POST /api/v2/issues/{key}/berths"
	goingBerthRow       = "Berth the ferry at"
	goingBerthExample   = "berth the ferry at the north quay"
	goingBerthSays      = "Berth the ferry at the quay that an issue names"
)

type ferryBerth struct {
	Berth string `json:"berth"`
}

type ferryBerthQuery struct {
	Tide *string `query:"tide" description:"The tide the ferry berths at."`
}

type berthCall struct {
	body  []byte
	query url.Values
}

func withBerthRoute(t *testing.T, berthed chan<- berthCall) testserver.RegisterServer {
	t.Helper()
	table := core.ApiRegistryForTest
	builders := core.RouteRegistryRowBuildersForTest(table)
	at := slices.IndexFunc(builders, func(build func(*core.Server) core.RouteRowForTest) bool {
		row := build(&core.Server{})
		return row.Method == http.MethodPost && row.Pattern == "/issues/{key}/comments"
	})
	if at < 0 {
		t.Fatal("the package's route table holds no row of POST /issues/{key}/comments to copy")
	}
	comments := builders[at]
	berths := func(s *core.Server) core.RouteRowForTest {
		row := comments(s)
		row.Pattern, row.Resource = strings.TrimPrefix(goingBerthRoute, "POST /api/v2"), "berths"
		row.TargetsPathIssue, row.Delegation = false, ""
		row.Description = goingBerthSays + ", a route that only this test declares. " + row.Description
		row.Body, row.Shape.Response = core.RequestBodyForTest{Kind: core.BodyJSONForTest, Type: ferryBerth{}}, ferryBerth{}
		row.Query = ferryBerthQuery{}
		row.Going = goingapi.Declared{Row: goingBerthRow, Example: goingBerthExample}
		row.Handler = func(w http.ResponseWriter, r *http.Request) {
			body, err := json.Marshal(core.V2Body[ferryBerth](r))
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			berthed <- berthCall{body: body, query: r.URL.Query()}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write(body)
		}
		return row
	}
	withRow := core.NewRouteRegistryForTest(core.RouteRegistryFieldsForTest{Module: core.RouteRegistryModuleForTest(table),
		Defaults: *core.RouteRegistryDefaultsForTest(table), Rows: append(slices.Clone(builders), berths)})
	*core.RouteRegistryDeclsForTest(withRow) = *core.RouteRegistryDeclsForTest(table)
	registries := core.PackageRegistriesForTest()
	registries.Api = withRow
	return func(mux api.RouteMux, lifetime context.Context, deps core.Deps) *api.ServerForTest {
		return api.RegisterWithForTest(mux, lifetime, deps, registries)
	}
}

func optionalMembers(t *testing.T, catalogue goingapi.Catalogue, name string) []string {
	t.Helper()
	operation, held := catalogue.Named(name)
	if !held {
		t.Fatalf("the served catalogue holds no %s", name)
	}
	var schema map[string]any
	if err := json.Unmarshal(operation.Body, &schema); err != nil {
		t.Fatalf("the body schema of %s does not read: %v", name, err)
	}
	schema = catalogue.Schema(schema)
	required := map[string]bool{goingapi.TrialMember: true}
	for _, member := range slices.Concat(operation.Needs, operation.Fills, slices.Collect(maps.Keys(operation.Since.Sends))) {
		required[member] = true
	}
	listed, _ := schema["required"].([]any)
	for _, member := range listed {
		if text, isText := member.(string); isText {
			required[text] = true
		}
	}
	var members []string
	properties, _ := schema["properties"].(map[string]any)
	for member := range properties {
		if _, picked := operation.Picks[member]; !picked && !required[member] {
			members = append(members, "touch:"+member)
		}
	}
	slices.Sort(members)
	return members
}

// TestTheDecisionModelIsAskedOfTheMembersTheServedRouteDeclares: for an issue comment, a document
// review and a route that only this test declares, the decision model is asked of each member that
// the served route's body may leave out, but one the bar sends as the row shows it (the review's
// version), and of no other, so the schema a run reads is the server's current one and no fixed
// list. On the route that only this test declares, the catalogue holds
// the words and the query its declaration gives, the plan's row says the declared words and not
// its description's, the writing model is given berth, the one member of its type, and the
// approved run sends the route that member and the declared query key alone. The planner reaches
// the server only through the planner's socket, as the served planner does.
func TestTheDecisionModelIsAskedOfTheMembersTheServedRouteDeclares(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ route, words string }{
		{goingIssueComment, "comment on %s that the ferry shipped on time"},
		{goingDocumentReview, "request changes on the document %s: it misses the winter sailings"},
		{goingBerthRoute, "berth the ferry of %s at the north quay"},
	} {
		t.Run(tc.route, func(t *testing.T) {
			t.Parallel()
			berthed := make(chan berthCall, 4)
			w := testserver.NewCookieCommandWitness(t, storetest.Open(t), false, func(options *testserver.TestServerOptions) {
				if tc.route == goingBerthRoute {
					options.Register = withBerthRoute(t, berthed)
				}
			})
			catalogue := api.ServerGoingAPIForTest(w.Server)
			operation, held := catalogue.Named(tc.route)
			if !held {
				t.Fatalf("the served catalogue holds no %s", tc.route)
			}
			if tc.route == goingBerthRoute {
				requireBerthDeclared(t, catalogue, operation)
			}
			target, slot := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable"), "path:key"
			if tc.route == goingDocumentReview {
				target = apitest.UploadDocument(t, w.Alice, "/api/v1/issues/"+target, "timetable.md", "# Timetable\n\nThe ferry leaves at nine.\n").Artifact.ID
				slot = "path:id"
			}
			var mu sync.Mutex
			asked, every := map[string]bool{}, map[string]bool{}
			testserver.ScriptDecisions(t, w.Server, &apitest.ScriptedDecisions{
				Yes:   []string{"instructs", "touch:berth", "touch:query:tide"},
				Picks: map[string]string{"group": operation.Group, "route": tc.route, slot: target},
				Seen: func(body []byte) {
					var sent struct{ Questions map[string]json.RawMessage }
					if json.Unmarshal(body, &sent) != nil {
						return
					}
					mu.Lock()
					defer mu.Unlock()
					for id := range sent.Questions {
						every[id] = true
						if strings.HasPrefix(id, "touch:") && !strings.HasPrefix(id, "touch:query:") {
							asked[id] = true
						}
					}
				},
			})
			writer := &apitest.RecordedWriter{Answer: `{"berth":"North quay"}`}
			if tc.route == goingBerthRoute {
				writer.Answer = `{"berth":"North quay","query:tide":"high"}`
			}
			api.ServerDepsForTest(w.Server).ChangeWriter = writer
			socket, err := (&apiMoveGoing.Server{Server: w.Server.Server}).ListenPlannerAtItsDirectory("")
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, func() { socket.Close(clock.Real(), time.Now().Add(time.Second)) })
			socket.SetRunSlots(goingagent.RunSlots)
			testserver.RunPlanner(t, w.Server, func(agent *goingagent.Agent, _ *apiMoveGoing.AgentListener) {
				agent.Wire = agentwire.Client{Path: socket.Path(), Secret: socket.Secret()}
			})
			path := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: fmt.Sprintf(tc.words, target), Line: "do"})
			ended := w.Settled(t, path)
			mu.Lock()
			got, questions := slices.Sorted(maps.Keys(asked)), slices.Sorted(maps.Keys(every))
			mu.Unlock()
			want := optionalMembers(t, catalogue, tc.route)
			if (len(want) == 0 && tc.route != goingBerthRoute) || !slices.Equal(got, want) {
				t.Errorf("for %s the decision model was asked of %q, want each member its served route declares optional, %q; the run ended %s %q after the questions %q",
					tc.route, got, want, ended.State, ended.Reply, questions)
			}
			if tc.route == goingDocumentReview && slices.Contains(got, "touch:version") {
				t.Errorf("for %s the decision model was asked of the version, which the bar sends as the row shows it: %q", tc.route, got)
			}
			if tc.route != goingBerthRoute {
				return
			}
			if ended.State != "waiting" {
				t.Fatalf("the run of the route that only this test declares ended %s: %q, after the questions %q", ended.State, ended.Reply, questions)
			}
			if input := writer.Since(0); !strings.Contains(input, `"berth":`) {
				t.Errorf("the writing model was not given berth, the member of the type that only this test declares:\n%s", input)
			}
			if row := w.ReadPlan(t, path).Rows[0]; !strings.HasPrefix(row.Says, goingBerthRow) || strings.HasPrefix(row.Says, goingBerthSays) {
				t.Errorf("the plan's row of the route that only this test declares says %q, want the words its route declares, %q, and not its description's, %q",
					row.Says, goingBerthRow, goingBerthSays)
			}
			w.Approve(t, path)
			w.RequireRowsDone(t, w.Reaches(t, path, "done"), 1)
			select {
			case call := <-berthed:
				if !strings.Contains(string(call.body), `"berth":"North quay"`) {
					t.Errorf("the route that only this test declares was sent %s, want the berth its body declares", call.body)
				}
				if want := (url.Values{"tide": {"high"}}); !maps.EqualFunc(call.query, want, slices.Equal) {
					t.Errorf("the route that only this test declares was sent the query %q, want %q, the one key its declaration gives", call.query, want)
				}
			default:
				t.Error("the run carried out its one change, and the route that only this test declares was never reached")
			}
		})
	}
}

func requireBerthDeclared(t *testing.T, catalogue goingapi.Catalogue, operation goingapi.Operation) {
	t.Helper()
	if operation.Row != goingBerthRow || operation.Example != goingBerthExample {
		t.Errorf("the catalogue gives the route that only this test declares the words %q and the example %q, want its declaration's %q and %q",
			operation.Row, operation.Example, goingBerthRow, goingBerthExample)
	}
	copied, held := catalogue.Named(goingIssueComment)
	if !held {
		t.Fatalf("the served catalogue holds no %s, the row the route that only this test declares copies", goingIssueComment)
	}
	keys := func(query []goingapi.Parameter) []string {
		names := make([]string, 0, len(query))
		for _, key := range query {
			names = append(names, key.Name)
		}
		return slices.Sorted(slices.Values(names))
	}
	want := slices.Sorted(slices.Values(append(keys(copied.Query), "tide")))
	tide := slices.IndexFunc(operation.Query, func(key goingapi.Parameter) bool { return key.Name == "tide" })
	if got := keys(operation.Query); !slices.Equal(got, want) || tide < 0 || operation.Query[tide].Required || !strings.Contains(string(operation.Query[tide].Schema), `"string"`) {
		t.Errorf("the catalogue gives the route that only this test declares the query keys %q (%+v), want %q: those of the row it copies and tide, the one optional text key its declaration adds",
			got, operation.Query, want)
	}
}

func goingAutoEverywhere(route core.ApiRouteForTest) core.ApiRouteForTest {
	route.Going.Auto = true
	arms := slices.Clone(route.Going.Arms)
	for value := range route.Body.Arms {
		if !slices.ContainsFunc(arms, func(arm goingapi.Arm) bool { return arm.Value == value }) {
			arms = append(arms, goingapi.Arm{Value: value})
		}
	}
	for at := range arms {
		arms[at].Auto = true
	}
	route.Going.Arms = arms
	return route
}

func goingDeclaredFor(route core.ApiRouteForTest, operation goingapi.Operation) (bool, goingapi.Undo) {
	value, armed := operation.Picks[api.GoingAPIArmMemberForTest(route)]
	if !armed {
		return route.Going.Auto, route.Going.Undo
	}
	for _, arm := range route.Going.Arms {
		if arm.Value == value {
			return arm.Auto, arm.Undo
		}
	}
	return false, goingapi.Undo{}
}

func goingWriteFaults(routes []core.ApiRouteForTest, catalogue goingapi.Catalogue) (faults []string, walked int) {
	for _, route := range routes {
		if route.Method == http.MethodGet {
			continue
		}
		name := route.Method + " " + route.Pattern
		for _, operation := range catalogue.Operations() {
			if operation.Name != name && !strings.HasPrefix(operation.Name, name+" ") {
				continue
			}
			walked++
			auto, undo := goingDeclaredFor(route, operation)
			if operation.Waits() == "" && !auto {
				faults = append(faults, fmt.Sprintf("%s may run in Auto-review on the bar's own judgment, and its route does not say so",
					operation.Name))
			}
			if operation.Undo.Made() != undo.Made() || undo.Made() &&
				(operation.Undo.Method != undo.Method || operation.Undo.Pattern != api.GoingAPIServedForTest(undo.Pattern)) {
				faults = append(faults, fmt.Sprintf("%s offers the Undo %s %s, and its route declares %s %s", operation.Name,
					operation.Undo.Method, operation.Undo.Pattern, undo.Method, undo.Pattern))
			}
		}
	}
	return faults, walked
}

func TestARowSaysWhatAnUndoLeavesOfItAsItsRouteDeclares(t *testing.T) {
	t.Parallel()
	catalogue, err := api.BuildGoingAPIForTest(servedV2Routes())
	if err != nil {
		t.Fatalf("%s: %v", goingCatalogueFor, err)
	}
	declared := map[goingapi.Leaves]int{}
	for _, operation := range catalogue.Operations() {
		declared[operation.Leaves]++
		if operation.Leaves != goingapi.LeavesNothing && operation.Undo.Made() {
			t.Errorf("%s says what an Undo leaves of it (%s), and offers an Undo", operation.Name, operation.Leaves)
		}
	}
	for _, leaves := range []goingapi.Leaves{goingapi.LeavesMade, goingapi.LeavesSent} {
		if declared[leaves] == 0 {
			t.Errorf("UNKNOWN: no operation of the catalogue says that an Undo leaves it %s", leaves)
		}
	}
	lookups := goingplan.Lookups{Catalogue: &catalogue, Get: func(context.Context, string) (int, json.RawMessage, string, error) {
		return http.StatusOK, json.RawMessage(`{}`), "", nil
	}, ListOf: question.ListOf, ReadList: question.ReadList[map[string]any], FindListed: question.FindListed[map[string]any]}
	for _, tc := range []struct {
		path   string
		body   map[string]any
		leaves goingapi.Leaves
	}{
		{"/api/v2/projects/FERRY/artifacts", map[string]any{"name": "runbook.md", "content": "# Runbook\n"}, goingapi.LeavesMade},
		{"/api/v2/issues/FERRY-1/artifacts", map[string]any{"name": "notes.md", "content": "# Notes\n"}, goingapi.LeavesMade},
		{"/api/v2/issues/FERRY-1/messages", map[string]any{"body": "Rebase first."}, goingapi.LeavesSent},
		{"/api/v2/issues/FERRY-1/messages", map[string]any{"body": "Rebase first.", "target": "session:legion-ferry-1", "delivery": "aside"}, goingapi.LeavesSent},
		{"/api/v2/agents/legion-ferry-1/messages", map[string]any{"body": "Rebase first.", "delivery": "aside"}, goingapi.LeavesSent},
		{"/api/v2/broadcasts", map[string]any{"body": "Standup moves to ten.", "delivery": "aside", "session_ids": []string{"s-ana", "s-ben"}}, goingapi.LeavesSent},
		{"/api/v2/issues/FERRY-1/comments", map[string]any{"body": "Late."}, goingapi.LeavesNothing},
	} {
		arguments, _ := json.Marshal(map[string]any{"method": http.MethodPost, "path": tc.path, "body": tc.body})
		row := goingplan.Row{Tool: agentwire.ToolDispatch, Arguments: arguments}
		shown, err := goingplan.Observe(t.Context(), lookups, row)
		if err != nil {
			t.Fatalf("the row that calls %s: %v", tc.path, err)
		}
		if shown.Leaves != tc.leaves || tc.leaves != goingapi.LeavesNothing && shown.Undoable {
			t.Errorf("the row that calls %s says an Undo leaves %q and undoable %t, want %q", tc.path, shown.Leaves, shown.Undoable, tc.leaves)
		}
		effect, err := goingplan.CallEffect(lookups, row, http.StatusCreated, json.RawMessage(`{"id":"0b6c8f3e-1111-4222-8333-944455556666"}`))
		if err != nil {
			t.Fatalf("the effect of the row that calls %s: %v", tc.path, err)
		}
		if effect.Leaves != tc.leaves {
			t.Errorf("the effect of the row that calls %s says an Undo leaves %q, want %q", tc.path, effect.Leaves, tc.leaves)
		}
	}
	for _, leaves := range []goingapi.Leaves{goingapi.LeavesMade, goingapi.LeavesSent} {
		if _, err := api.BuildGoingAPIForTest(goingWithAddedRoute(t, servedV2Routes(),
			goingapi.Declared{Leaves: leaves, Undo: goingapi.Undo{Method: http.MethodDelete, Pattern: "/comments/{id}"}}, core.CallerSignedInForTest)); err == nil ||
			!strings.Contains(err.Error(), "says what an Undo leaves of it ("+string(leaves)+"), and gives it an Undo") {
			t.Errorf("%s took an added route that says an Undo leaves it %s and gives it an Undo: %v", goingCatalogueFor, leaves, err)
		}
	}
}

func TestEveryWriteWaitsForThePersonAndHasNoUndoUnlessItsRouteSays(t *testing.T) {
	t.Parallel()
	served := servedV2Routes()
	routes := goingWithAddedRoute(t, served, goingapi.Declared{}, core.CallerSignedInForTest)
	catalogue, err := api.BuildGoingAPIForTest(routes)
	if err != nil {
		t.Fatalf("%s with a route the test adds: %v", goingCatalogueFor, err)
	}
	faults, walked := goingWriteFaults(routes, catalogue)
	if walked == 0 {
		t.Fatal("UNKNOWN: the walk read no write of the catalogue")
	}
	for _, fault := range faults {
		t.Error(fault)
	}
	added, held := catalogue.Named(goingAddedRoute)
	switch {
	case !held:
		t.Fatalf("the catalogue does not offer %s, the route the test added, so the walk could not judge it", goingAddedRoute)
	case added.Waits() == "":
		t.Errorf("%s, which declares nothing, may run in Auto-review", goingAddedRoute)
	case added.Undo.Made():
		t.Errorf("%s, which declares nothing, offers an Undo", goingAddedRoute)
	}

	lookups := goingplan.Lookups{Catalogue: &catalogue, Get: func(context.Context, string) (int, json.RawMessage, string, error) {
		return http.StatusOK, json.RawMessage(`{}`), "", nil
	}, ListOf: question.ListOf, ReadList: question.ReadList[map[string]any], FindListed: question.FindListed[map[string]any]}
	for path, undoes := range map[string]bool{"/api/v2/issues/FERRY-1/notes": false, "/api/v2/issues/FERRY-1/comments": true} {
		arguments, _ := json.Marshal(map[string]any{"method": http.MethodPost, "path": path, "body": map[string]any{"body": "Late."}})
		effect, err := goingplan.CallEffect(lookups, goingplan.Row{Tool: agentwire.ToolDispatch, Arguments: arguments},
			http.StatusCreated, json.RawMessage(`{"id":"0b6c8f3e-1111-4222-8333-944455556666"}`))
		if err != nil {
			t.Fatalf("the effect of a row that calls %s: %v", path, err)
		}
		if (effect.Undo != nil) != undoes {
			t.Errorf("a row that calls %s keeps an Undo %t, want %t", path, effect.Undo != nil, undoes)
		}
	}

	if _, err := api.BuildGoingAPIForTest(goingWithAddedRoute(t, served, goingapi.Declared{Auto: true}, core.CallerSignedInForTest)); err == nil ||
		!strings.Contains(err.Error(), "checks again inside the write") {
		t.Errorf("%s took an added route that says it may run in Auto-review and keeps no issue change: %v", goingCatalogueFor, err)
	}
	withAuto, err := api.BuildGoingAPIForTest(goingWithAddedRoute(t, served, goingapi.Declared{Auto: true, Kept: goingapi.KeptFields}, core.CallerSignedInForTest))
	if err != nil {
		t.Fatalf("%s with an added kept route that says it may run in Auto-review: %v", goingCatalogueFor, err)
	}
	if faults, _ := goingWriteFaults(routes, withAuto); !slices.ContainsFunc(faults, func(fault string) bool {
		return strings.HasPrefix(fault, goingAddedRoute+" may run in Auto-review")
	}) {
		t.Errorf("the control: an operation that may run in Auto-review while its route says nothing passed the walk (%q)", faults)
	}
	undone := goingWithAddedRoute(t, served, goingapi.Declared{Undo: goingapi.Undo{Method: http.MethodDelete, Pattern: "/comments/{id}"}}, core.CallerSignedInForTest)
	withUndo, err := api.BuildGoingAPIForTest(undone)
	if err != nil {
		t.Fatalf("%s with an added route that declares an Undo: %v", goingCatalogueFor, err)
	}
	if faults, _ := goingWriteFaults(routes, withUndo); !slices.ContainsFunc(faults, func(fault string) bool {
		return strings.HasPrefix(fault, goingAddedRoute+" offers the Undo")
	}) {
		t.Errorf("the control: an Undo the route's declaration does not give passed the walk (%q)", faults)
	}
}

func TestThePersonsOwnActsWaitForThemWhateverTheirRouteSays(t *testing.T) {
	t.Parallel()
	served := servedV2Routes()
	catalogue, err := api.BuildGoingAPIForTest(served)
	if err != nil {
		t.Fatalf("%s: %v", goingCatalogueFor, err)
	}
	for name, own := range map[string]goingapi.Own{
		"POST /api/v2/artifacts/{id}/reviews":                  goingapi.OwnReview,
		"PUT /api/v2/issues/{key}/decisions/{block_id}/state":  goingapi.OwnApproval,
		goingAskState + " state=answered":                      goingapi.OwnAnswer,
		goingAskState + " state=declined":                      goingapi.OwnAnswer,
		"PUT /api/v2/projects/{key}/access/persons/{email}":    goingapi.OwnAccess,
		"POST /api/v2/broadcasts":                              goingapi.OwnBroadcast,
		"POST /api/v2/artifacts/{id}/plan-reviews":             goingapi.OwnApproval,
		"DELETE /api/v2/projects/{key}/access/persons/{email}": goingapi.OwnAccess,
		"PUT /api/v2/members/{email}":                          goingapi.OwnAccess,
		"POST /api/v2/issues/{key}/node-operations":            goingapi.OwnApproval,
		"PUT /api/v2/comments/{id}/state state=accepted":       goingapi.OwnReview,
		"PUT /api/v2/comments/{id}/state state=rejected":       goingapi.OwnReview,
		"POST /api/v2/projects":                                goingapi.OwnAccess,
	} {
		offered := 0
		for _, operation := range catalogue.Operations() {
			if operation.Name != name && !strings.HasPrefix(operation.Name, name+" ") {
				continue
			}
			offered++
			if operation.Own != own || !strings.Contains(operation.Waits(), "is the person's own act") {
				t.Errorf("%s is the person's own act %q and waits for %q, want %s", operation.Name, operation.Own, operation.Waits(), own)
			}
		}
		if offered == 0 {
			t.Errorf("UNKNOWN: the catalogue offers no operation of %s, so whether it waits was not read", name)
			continue
		}
		routeName, _, _ := strings.Cut(name, " state=")
		auto := slices.Clone(served)
		for at, route := range auto {
			if route.Method+" "+route.Pattern == routeName {
				auto[at] = goingAutoEverywhere(route)
			}
		}
		if _, err := api.BuildGoingAPIForTest(auto); err == nil || !strings.Contains(err.Error(), "waits for the person") {
			t.Errorf("%s says it may run in Auto-review and the catalogue took it: %v", name, err)
		}
	}
	approving := goingWithAddedRoute(t, served, goingapi.Declared{Auto: true}, core.CallerPersonApproveForTest)
	if _, err := api.BuildGoingAPIForTest(approving); err == nil || !strings.Contains(err.Error(), "an approval") {
		t.Errorf("a route added with the approve scope that says it may run in Auto-review was taken: %v", err)
	}
	waiting := goingWithAddedRoute(t, served, goingapi.Declared{}, core.CallerPersonApproveForTest)
	built, err := api.BuildGoingAPIForTest(waiting)
	if err != nil {
		t.Fatalf("%s with an added route that takes the approve scope: %v", goingCatalogueFor, err)
	}
	if added, held := built.Named(goingAddedRoute); !held || added.Own != goingapi.OwnApproval {
		t.Errorf("a route added with the approve scope is offered %t as %q, want an approval of the person's own", held, added.Own)
	}
}

// TestTheGoingCatalogueOffersNoRouteOnlyADaemonOrASessionMayWrite: a route whose caller rule
// takes any signed-in caller, but that refuses a caller without an issue daemon's or a session's
// own proof, is left out of the catalogue, since a call the bar makes as the person never carries
// that proof. A route whose own caller rule takes a person beside a daemon is not such a route.
// The walk fails when no served route is such a route, since it then checks nothing.
func TestTheGoingCatalogueOffersNoRouteOnlyADaemonOrASessionMayWrite(t *testing.T) {
	t.Parallel()
	served := servedV2Routes()
	catalogue, err := api.BuildGoingAPIForTest(served)
	if err != nil {
		t.Fatalf("%s: %v", goingCatalogueFor, err)
	}
	proofs := []apicode.Condition{apicode.RunReportCallerWrong, apicode.RunReportCallerProvesNoSession, apicode.UnsubscribeRequestNotTheSession}
	mounts := catalogue.Mounts()
	walked := 0
	for _, route := range served {
		if route.Caller.Kind != core.CallerSignedInForAPI ||
			!slices.ContainsFunc(route.Refusals, func(refusal apicode.Refusal) bool { return slices.Contains(proofs, refusal.Condition) }) {
			continue
		}
		walked++
		if mounts[[2]string{route.Method, route.Pattern}] {
			t.Errorf("the catalogue offers %s %s, which refuses every caller without an issue daemon's or a session's own proof", route.Method, route.Pattern)
		}
	}
	if walked == 0 {
		t.Fatal("no served route refuses a caller for lack of an issue daemon's or a session's proof, so the walk checked nothing")
	}
}

// TestTheBarWritesAnIssuesStatusOnlyByTheChangeItCanUndo: one act takes one name, so the
// catalogue offers an issue's status write only as the change whose row keeps the issue's values
// before and after it, which its Undo writes back. The walk fails when no offered write takes an
// issue's status, since it then checks nothing.
func TestTheBarWritesAnIssuesStatusOnlyByTheChangeItCanUndo(t *testing.T) {
	t.Parallel()
	catalogue, err := api.BuildGoingAPI()
	if err != nil {
		t.Fatalf("%s: %v", goingCatalogueFor, err)
	}
	walked := 0
	for _, operation := range catalogue.Operations() {
		if !operation.Writes() || !strings.HasPrefix(operation.Pattern, "/api/v2/issues/{key}") {
			continue
		}
		var schema map[string]any
		if json.Unmarshal(operation.Body, &schema) != nil {
			continue
		}
		properties, _ := catalogue.Schema(schema)["properties"].(map[string]any)
		if _, status := properties["status"]; !status {
			continue
		}
		walked++
		if operation.Kept != goingapi.KeptFields {
			t.Errorf("the catalogue offers %s, which writes an issue's status and keeps nothing for its Undo", operation.Name)
		}
	}
	if walked == 0 {
		t.Fatal("no offered write takes an issue's status, so the walk checked nothing")
	}
}

// TestTheGoingCatalogueOffersNoWriteOfARouteThatStoresNothing: a POST that computes an answer and
// stores nothing changes nothing a person could approve, so the catalogue offers it only as a read
// the bar may run at once, and the page's own record of a search hit it opened is the page's to
// make, so the catalogue offers it not at all. The walk fails when the catalogue offers no such
// route as a read, since it then checks nothing.
func TestTheGoingCatalogueOffersNoWriteOfARouteThatStoresNothing(t *testing.T) {
	t.Parallel()
	served := servedV2Routes()
	catalogue, err := api.BuildGoingAPIForTest(served)
	if err != nil {
		t.Fatalf("%s: %v", goingCatalogueFor, err)
	}
	read := 0
	for at := range served {
		route := &served[at]
		if route.Method == http.MethodGet || !core.ApiRouteStoresNothingForTest(route) {
			continue
		}
		operation, offered := catalogue.Named(route.Method + " " + route.Pattern)
		switch {
		case offered && operation.Writes():
			t.Errorf("the catalogue offers %s %s as a write, which stores nothing", route.Method, route.Pattern)
		case offered:
			read++
		}
	}
	if read == 0 {
		t.Fatal("the catalogue offers no route that stores nothing as a read, so the walk checked nothing")
	}
	if _, offered := catalogue.Named("POST /api/v2/search-records/{id}/opened-hits"); offered {
		t.Errorf("the catalogue offers POST /api/v2/search-records/{id}/opened-hits, the page's own record of a search hit it opened")
	}
}
