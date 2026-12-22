package api

// routes_v2_tour_refusals_test.go holds each refusal the route tour draws to the committed /api/v2
// document, as R6 of dispatch://INFRA-4071 asks: the document states what the server answers, so
// the operation a refusal answers on names its code, at the status it was answered, in its
// x-refusal-codes, and declares a response of that status, or a default one, whose schema its
// body holds to. A code the document lists once for the whole of /api/v2 tells a client nothing
// about the operation it calls.

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// tourRefusal is a refusal a route answers, its handler's or a layer's in front of it (the keyed
// layer's, refusalKeyedStatusChange): the change to its
// step's request that draws it, and the code it is answered with.
type tourRefusal struct {
	Name   string
	Change func(t *testing.T, tour *routeTour, request tourRequest) tourRequest
	Code   apicode.Code
}

// tourRefusals are the refusals of tourRefusal by the route their step calls, "<method>
// /api/v2<pattern>". Each is listed in its operation's x-refusal-codes at its status, with a declared response body.
var tourRefusals = map[string][]tourRefusal{}

// AddTourRefusals adds entries to tourRefusals, each from the module file of its route (addToMap).
func AddTourRefusals(entries map[string][]tourRefusal) struct{} {
	return addToMap("tourRefusals", tourRefusals, entries, servedAsKeyed)
}

// v2RouteTourRefusalsAreListedOnTheirOperations is
// TestV2RouteTourRefusalsAreListedOnTheirOperations's walk, on a tour that looks each step's route
// up in table, the composed routes with their test hooks in (routeTour.walking). It sends, for
// each step of the route tour, the
// refusals the tour's own subtests send - a query key the route does not declare
// (unknown-keys), each path value that names no stored object (missing-objects), no credential
// on a route that is not public (unauthenticated) - and the refusals of tourRefusals, and holds
// each answer to its operation in the committed /api/v2 document (holdRefusal).
func v2RouteTourRefusalsAreListedOnTheirOperations(t *testing.T, table []apiRoute) {
	tour := newRouteTour(t).walking(table)
	contract := newTourContract(t)
	steps := tourSteps()
	first := map[string]tourStep{}
	for _, step := range steps {
		if _, seen := first[step.route()]; !seen {
			first[step.route()] = step
		}
		t.Run(step.name(), func(t *testing.T) {
			route := tour.stepRoute(t, step)
			// A refusal below changes nothing it names, so the step's refusals send what one setup
			// made, where a send that changes its objects needs a setup of its own.
			setup := step.Setup(t, tour)
			t.Run("an undeclared query key", func(t *testing.T) {
				request := setup
				request.Query = withQueryValue(request.Query, "zz_undeclared", "1")
				contract.holdRefusal(t, route, tour, request, apicode.QueryKeyUnknown)
			})
			for _, missing := range step.Missing {
				t.Run("{"+missing.Param+"} naming no stored object", func(t *testing.T) {
					request := setup
					request.Path = maps.Clone(request.Path)
					request.Path[missing.Param] = missing.Value
					contract.holdRefusal(t, route, tour, request, missing.Code)
				})
			}
			if route.Auth != authPublic {
				t.Run("no credential", func(t *testing.T) {
					request := setup
					request.As = tourCaller{}
					contract.holdRefusal(t, route, tour, request, cmp.Or(step.NoCredential, apicode.NoIdentity))
				})
			}
		})
	}
	for _, name := range slices.Sorted(maps.Keys(tourRefusals)) {
		step, stepped := first[name]
		if !stepped {
			t.Errorf("tourRefusals names %s, which no step of the route tour calls", name)
			continue
		}
		for _, refusal := range tourRefusals[name] {
			t.Run(name+": "+refusal.Name, func(t *testing.T) {
				route := tour.stepRoute(t, step)
				request := refusal.Change(t, tour, step.Setup(t, tour))
				contract.holdRefusal(t, route, tour, request, refusal.Code)
			})
		}
	}
}

// holdRefusal sends request to route and holds its answer: answered code at its status, a code
// the operation lists at that status in x-refusal-codes, and a body that holds to the response
// the operation declares at that status, or to its default response where it declares none.
func (contract *tourContract) holdRefusal(t *testing.T, route apiRoute, tour *routeTour, request tourRequest, want apicode.Code) {
	t.Helper()
	response := tour.send(t, route, request, "")
	code, words := refusalOf(t, response)
	if code != want.Name() || response.Code != want.Status() {
		t.Fatalf("answered %d %s, want %d %s", response.Code, response.Body.String(), want.Status(), want.Name())
	}
	if want == apicode.ActorSessionMismatch &&
		(!strings.Contains(words, "/api/v1/whoami") || strings.Contains(words, brokerTestSession)) {
		t.Fatalf("refusal = %q, want a pointer to whoami without naming %s", words, brokerTestSession)
	}
	method, status := strings.ToLower(route.Method), strconv.Itoa(response.Code)
	operation := openAPIAt(contract.document, "paths", route.Pattern, method)
	listed, _ := operation["x-refusal-codes"].(map[string]any)
	if at, held := listed[code]; !held || fmt.Sprint(at) != status {
		t.Errorf("%s %s answered %s %s, and its x-refusal-codes lists it at %v (absent: %v)",
			route.Method, route.Pattern, status, code, at, !held)
	}
	if openAPIAt(operation, "responses", status) != nil {
		contract.hold(t, route, response)
		return
	}
	if openAPIAt(operation, "responses", "default", "content", "application/json") == nil {
		t.Fatalf("%s %s answered the refusal %s %s, and declares neither a response at %s nor a default JSON one",
			route.Method, route.Pattern, status, code, status)
	}
	schema := contract.schemaAt(t, "paths", route.Pattern, method, "responses", "default", "content", "application/json", "schema")
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(response.Body.Bytes()))
	if err != nil {
		t.Fatalf("answered %s %s, which is no JSON: %v", status, response.Body.String(), err)
	}
	if err := schema.Validate(value); err != nil {
		t.Errorf("the refusal %s %s of %s %s holds to no default response the document declares:\n%v",
			status, code, route.Method, route.Pattern, err)
	}
}

// refusalPath changes the value of the path wildcard name to value.
func refusalPath(name, value string) func(*testing.T, *routeTour, tourRequest) tourRequest {
	return func(_ *testing.T, _ *routeTour, request tourRequest) tourRequest {
		request.Path = maps.Clone(request.Path)
		request.Path[name] = value
		return request
	}
}

// refusalQuery adds value to the query key name, after any value the step's request holds.
func refusalQuery(name, value string) func(*testing.T, *routeTour, tourRequest) tourRequest {
	return func(_ *testing.T, _ *routeTour, request tourRequest) tourRequest {
		request.Query = withQueryValue(request.Query, name, value)
		return request
	}
}

// refusalQueryReplaced sets the query key name to value alone, in place of any value the step's
// request holds: a key the route takes once is refused when given twice, whatever the value.
func refusalQueryReplaced(name, value string) func(*testing.T, *routeTour, tourRequest) tourRequest {
	return func(_ *testing.T, _ *routeTour, request tourRequest) tourRequest {
		query := url.Values{name: {value}}
		for key, values := range request.Query {
			if key != name {
				query[key] = slices.Clone(values)
			}
		}
		request.Query = query
		return request
	}
}

// refusalAsBob is a tourRefusal's change that sends its step's request as bob signed in at a
// browser, a person other than alice, who made what the step's request names (for an opened hit,
// the search it was opened from).
func refusalAsBob(_ *testing.T, _ *routeTour, request tourRequest) tourRequest {
	request.As = tourPerson("bob")
	return request
}

// refusalHeader is a tourRefusal's change that sends its step's request with the header name set
// to value, its other headers left as they were.
func refusalHeader(name, value string) func(*testing.T, *routeTour, tourRequest) tourRequest {
	return func(_ *testing.T, _ *routeTour, request tourRequest) tourRequest {
		request.Header = request.Header.Clone()
		if request.Header == nil {
			request.Header = http.Header{}
		}
		request.Header.Set(name, value)
		return request
	}
}

// refusalWithoutHeader is a tourRefusal's change that sends its step's request without the header
// name, its other headers left as they were.
func refusalWithoutHeader(name string) func(*testing.T, *routeTour, tourRequest) tourRequest {
	return func(_ *testing.T, _ *routeTour, request tourRequest) tourRequest {
		request.Header = request.Header.Clone()
		request.Header.Del(name)
		return request
	}
}

// refusalCommentSavedSince is a tourRefusal's change that saves its step's comment once more,
// through PATCH /api/v1/comments/{id}, after the step read the ETag its If-Match names: that ETag
// is then of a body the save replaced.
func refusalCommentSavedSince(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	saved := dispatchRequest(t, tour.handler, http.MethodPatch, "/api/v1/comments/"+request.Path["id"],
		map[string]any{"body": "Another tab's save of the toured comment."}, "alice")
	if saved.Code != http.StatusOK {
		t.Fatalf("the other save: %d %s", saved.Code, saved.Body.String())
	}
	return request
}

// refusalWithoutWindow is a tourRefusal's change that leaves the from and to of its step's query
// out, the rest of the query as it was.
func refusalWithoutWindow(_ *testing.T, _ *routeTour, request tourRequest) tourRequest {
	query := url.Values{}
	for name, values := range request.Query {
		if name != "from" && name != "to" {
			query[name] = slices.Clone(values)
		}
	}
	request.Query = query
	return request
}

// refusalWindowOverADay is a tourRefusal's change that sets its step's window to one second more
// than the widest the read of the search records takes (searchRecordsWindowMax), ending now.
func refusalWindowOverADay(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	request = refusalWithoutWindow(t, tour, request)
	to := time.Now().UTC()
	request.Query.Set("from", to.Add(-searchRecordsWindowMax-time.Second).Format(time.RFC3339))
	request.Query.Set("to", to.Format(time.RFC3339))
	return request
}

// withoutDeliverySettings deletes the deployment's delivery settings for the length of the
// subtest, and writes them back after it, so later steps find them as their setup left them.
func withoutDeliverySettings(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	settings, err := delivery.GetSettings(t.Context(), tour.database.Pool)
	if err != nil {
		t.Fatalf("read the delivery settings: %v", err)
	}
	if _, err := tour.database.Pool.Exec(t.Context(), `delete from delivery_settings`); err != nil {
		t.Fatalf("delete the delivery settings: %v", err)
	}
	testcleanup.Add(t, func() {
		if _, err := delivery.PutSettings(context.Background(), tour.database.Pool, settings, model.Actor{Kind: "system", ID: "tour"}); err != nil {
			t.Errorf("write the delivery settings back: %v", err)
		}
	})
	return request
}

// refusalAnotherSession is a tourRefusal's change that sends its step's request on a broker token
// that proves a session and holds the person scope (personScopedTokenAnswer), with ?session=
// naming another session than the one it proves, which actingPerson refuses 403
// ACTOR_SESSION_MISMATCH where the route acts as the person. The step's request names no slug, so
// GET /api/v2/agents/{session_id}/artifacts reads the list, which acts as the person.
func refusalAnotherSession(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	caller := newBrokerCaller(t)
	token := "a-tour-token-for-a-person-" + uuid.NewString()
	tour.brokerSays(token, personScopedTokenAnswer(caller.jkt))
	request.As = tourCaller{Token: token, Broker: caller}
	request.Query = withQueryValue(request.Query, "session", "session-tour-another")
	return request
}

// refusalCreateInAPrivateProject is a tourRefusal's change that makes the project its step's
// create names private, owned by alice, and sends the create on a broker token that names one
// other project of the tour's own (liveNamedToken, its project replaced). #4682's rule refuses it
// as a project that does not exist, the 404 NOT_FOUND of pgx.ErrNoRows (issue_create.go,
// projectVisibility), which /api/v1 answers too; force keeps the near-copy gate out of the way.
func refusalCreateInAPrivateProject(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	body := maps.Clone(request.Body.(map[string]any))
	body["force"] = true
	request.Body = body
	madePrivateUntilHeld(t, tour, body["project"].(string))
	caller := newBrokerCaller(t)
	token := "a-tour-token-naming-another-project-" + uuid.NewString()
	answer := liveNamedToken(caller.jkt)
	answer.Projects = []string{tour.project(t)}
	tour.brokerSays(token, answer)
	request.As = tourCaller{Token: token, Broker: caller}
	return request
}

// refusalGoingInAPrivateProject is a tourRefusal's change that asks its step's question of a
// project of the tour's own made private, owned by alice, on a broker token that names one other
// project (liveNamedToken, its project replaced): such a credential gets 404 PROJECT_NOT_FOUND and
// records nothing, as the route's description says and /api/v1 answers since #4682
// (going_routes.go, errProjectNotFound).
func refusalGoingInAPrivateProject(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	private := tour.project(t)
	madePrivateUntilHeld(t, tour, private)
	body := maps.Clone(request.Body.(map[string]any))
	body["project"] = private
	request.Body = body
	caller := newBrokerCaller(t)
	token := "a-tour-token-naming-another-project-" + uuid.NewString()
	answer := liveNamedToken(caller.jkt)
	answer.Projects = []string{tour.project(t)}
	tour.brokerSays(token, answer)
	request.As = tourCaller{Token: token, Broker: caller}
	return request
}

// madePrivateUntilHeld makes the tour's project key private, owned by alice, until t's refusal is
// held, and then gives it back the owner and visibility it had. The tour is one deployment, and a
// project left private holds its rows from every later caller of the tour that alice is not, so a
// later refusal of a route whose path names such a row would answer the gate's 404 of a row nobody
// holds (sightPath) instead of the refusal it names.
func madePrivateUntilHeld(t *testing.T, tour *routeTour, key string) {
	t.Helper()
	var owner *string
	var visibility string
	if err := tour.database.Pool.QueryRow(context.Background(), `select owner, visibility from projects where key = $1`, key).Scan(&owner, &visibility); err != nil {
		t.Fatalf("read the access of the tour's project %s: %v", key, err)
	}
	seedExec(t, tour.database, "the tour's project made private", `
		update projects set owner = 'alice', visibility = 'private' where key = $1
	`, key)
	testcleanup.Add(t, func() {
		seedExec(t, tour.database, "the tour's project given back its access", `
			update projects set owner = $2, visibility = $3 where key = $1
		`, key, owner, visibility)
	})
}

// tourNewerContentVersion is the markdown of a version holding an element no manifest of this
// build names (docs.UnknownElementForTest), as a newer build serving the same database renders one.
const tourNewerContentVersion = "Before.\n\n:::" + docs.UnknownElementForTest + "{#newer-1}\nWritten by a newer build.\n:::\n"

// refusalStoredVersion is a tourRefusal's change that stores markdown as the version its step's
// path names, as another build could have rendered it, and reads that version with
// include=blocks, which parses the version's own stored markdown (docs.VersionBlocks).
// The test hooks that put a document's history
// outside the schema or past this build (POST /api/v1/artifacts/{id}/_test/outside-schema and
// /_test/newer-content) write its live tree, which this read never reads.
func refusalStoredVersion(markdown string) func(*testing.T, *routeTour, tourRequest) tourRequest {
	return func(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
		t.Helper()
		seedExec(t, tour.database, "the version's stored markdown", `
			update artifact_versions set markdown = $3 where artifact_id = $1::uuid and number = $2::int
		`, request.Path["id"], request.Path["number"], markdown)
		request.Query = withQueryValue(request.Query, "include", "blocks")
		return request
	}
}
