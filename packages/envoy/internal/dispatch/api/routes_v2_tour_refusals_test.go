package api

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

type tourRefusal struct {
	Name   string
	Change func(t *testing.T, tour *routeTour, request tourRequest) tourRequest
	Code   apicode.Code
}

var tourRefusals = map[string][]tourRefusal{}

// AddTourRefusals adds entries to tourRefusals, each from the module file of its route (addToMap).
func AddTourRefusals(entries map[string][]tourRefusal) struct{} {
	return addToMap("tourRefusals", tourRefusals, entries, servedAsKeyed)
}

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

func refusalPath(name, value string) func(*testing.T, *routeTour, tourRequest) tourRequest {
	return func(_ *testing.T, _ *routeTour, request tourRequest) tourRequest {
		request.Path = maps.Clone(request.Path)
		request.Path[name] = value
		return request
	}
}

func refusalQuery(name, value string) func(*testing.T, *routeTour, tourRequest) tourRequest {
	return func(_ *testing.T, _ *routeTour, request tourRequest) tourRequest {
		request.Query = withQueryValue(request.Query, name, value)
		return request
	}
}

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

func refusalAsBob(_ *testing.T, _ *routeTour, request tourRequest) tourRequest {
	request.As = tourPerson("bob")
	return request
}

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

func refusalWithoutHeader(name string) func(*testing.T, *routeTour, tourRequest) tourRequest {
	return func(_ *testing.T, _ *routeTour, request tourRequest) tourRequest {
		request.Header = request.Header.Clone()
		request.Header.Del(name)
		return request
	}
}

func refusalCommentSavedSince(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	saved := dispatchRequest(t, tour.handler, http.MethodPatch, "/api/v1/comments/"+request.Path["id"],
		map[string]any{"body": "Another tab's save of the toured comment."}, "alice")
	if saved.Code != http.StatusOK {
		t.Fatalf("the other save: %d %s", saved.Code, saved.Body.String())
	}
	return request
}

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

func refusalWindowOverADay(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	request = refusalWithoutWindow(t, tour, request)
	to := time.Now().UTC()
	request.Query.Set("from", to.Add(-searchRecordsWindowMax-time.Second).Format(time.RFC3339))
	request.Query.Set("to", to.Format(time.RFC3339))
	return request
}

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

func refusalAnotherSession(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	caller := newBrokerCaller(t)
	token := "a-tour-token-for-a-person-" + uuid.NewString()
	tour.brokerSays(token, personScopedTokenAnswer(caller.jkt))
	request.As = tourCaller{Token: token, Broker: caller}
	request.Query = withQueryValue(request.Query, "session", "session-tour-another")
	return request
}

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

const tourNewerContentVersion = "Before.\n\n:::" + docs.UnknownElementForTest + "{#newer-1}\nWritten by a newer build.\n:::\n"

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
