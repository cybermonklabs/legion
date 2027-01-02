//go:build testhooks

package requests_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

var credentialDecisionPatterns = map[string]string{
	http.MethodPut:   "/credential-requests/{id}/state",
	http.MethodPatch: "/me/credential-requests/{id}",
}

func TestTheCredentialStateAnswersItsOwnRecordAlone(t *testing.T) {
	t.Parallel()
	for method, pattern := range credentialDecisionPatterns {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			assertAnswersItsOwnRecordAlone(t, method, pattern)
		})
	}
}

func assertAnswersItsOwnRecordAlone(t *testing.T, method, pattern string) {
	t.Helper()
	tour := testserver.NewRouteTour(t)
	route := tour.RequireMounted(t, method, pattern)
	approve := func(t *testing.T, record string) (status int, code, body string) {
		t.Helper()
		tour.Secrets.Answer(http.MethodPost, "/v1/credential-requests/"+record+"/approve", http.StatusOK,
			map[string]any{"credential_id": "tour-credential", "state": "approved"})
		response := tour.Send(t, route, testserver.TourRequest{
			Path: map[string]string{"id": record}, Body: map[string]any{"state": "approved", "code": "ABCD-1234"}, As: testserver.TourPerson("alice"),
		}, "")
		code, _ = testserver.RefusalOf(t, response)
		return response.Code, code, response.Body.String()
	}

	t.Run("a code that reads another record", func(t *testing.T) {
		own, other := "tour-record-"+uuid.NewString(), "tour-record-"+uuid.NewString()
		tour.Secrets.Answer(http.MethodPost, "/v1/machine-logins/lookup", http.StatusOK, apitest.TourLoginRecord(other, "pending"))
		status, code, body := approve(t, own)
		if method == http.MethodPatch {
			// It answers from the decision, which names no record, so no word of the other one can be in it.
			// The server itself adds write_recipients to the answer of each write.
			want := `{"record_id":"` + own + `","state":"approved","decided_at":null,"credential_id":"tour-credential",` +
				`"write_recipients":{"known":true,"items":[],"event_ids":[]}}`
			if status != http.StatusOK || strings.TrimSpace(body) != want {
				t.Fatalf("an approval whose code reads another record answered %d %s, want 200 %s", status, body, want)
			}
			return
		}
		if status != http.StatusInternalServerError || code != "INTERNAL" {
			t.Fatalf("an approval whose code reads another record answered %d %s, want 500 INTERNAL", status, code)
		}
	})

	t.Run("a lookup Dispatch cannot read", func(t *testing.T) {
		tour.Secrets.Answer(http.MethodPost, "/v1/machine-logins/lookup", http.StatusOK, []string{"no record"})
		if status, code, _ := approve(t, "tour-record-"+uuid.NewString()); status != http.StatusInternalServerError || code != "INTERNAL" {
			t.Fatalf("an approval whose lookup answered no record Dispatch reads answered %d %s, want 500 INTERNAL", status, code)
		}
	})
}

// If this test fails because it is brittle, delete it.
func TestTheCredentialStateNoOpAdmitsWhomTheBrokerLetsDecide(t *testing.T) {
	t.Parallel()
	for method, pattern := range credentialDecisionPatterns {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			assertNoOpAdmitsWhomTheBrokerLetsDecide(t, method, pattern)
		})
	}
}

func assertNoOpAdmitsWhomTheBrokerLetsDecide(t *testing.T, method, pattern string) {
	t.Helper()
	tour := testserver.NewRouteTour(t)
	route := tour.RequireMounted(t, method, pattern)
	service := "legion-daemon"
	for _, test := range []struct {
		name, approver string
		service        *string
		caller         string
		unchanged      bool
	}{
		{"a person's login whose approver is anyone, sent by a person", "anyone", nil, "bob", false},
		{"a service's login, sent by a person other than its stored approver", "alice", &service, "bob", true},
		{"a person's login, sent by its approver", "alice", nil, "alice", true},
		{"a person's login whose approver is a group, sent by a person", "group:eng@example.com", nil, "alice", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			id := "tour-record-" + uuid.NewString()
			stored := apitest.TourLoginRecord(id, "approved")
			stored.Approver, stored.Service = test.approver, test.service
			tour.Secrets.Answer(http.MethodPost, "/v1/machine-logins/lookup", http.StatusOK, stored)
			approve := "/v1/credential-requests/" + id + "/approve"
			tour.Secrets.Answer(http.MethodPost, approve, http.StatusForbidden, map[string]string{
				"code": "NOT_APPROVER", "error": "not an approver of this record",
			})
			response := tour.Send(t, route, testserver.TourRequest{
				Path: map[string]string{"id": id}, Body: map[string]any{"state": "approved", "code": "ABCD-1234"}, As: testserver.TourPerson(test.caller),
			}, "")
			relayed := tour.Secrets.CallsTo(http.MethodPost, approve)
			if test.unchanged {
				if answered := apitest.DecodeBody[cipherwire.RecordResponse](t, response); response.Code != http.StatusOK || answered.RecordID != id || relayed != 0 {
					t.Fatalf("%s's approval answered %d %s and was relayed %d times, want 200 with the request as it stands, relayed never",
						test.caller, response.Code, response.Body.String(), relayed)
				}
				return
			}
			if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusForbidden || code != "NOT_APPROVER" || relayed != 1 {
				t.Fatalf("%s's approval answered %d %s and was relayed %d times, want the broker's 403 NOT_APPROVER, relayed once",
					test.caller, response.Code, response.Body.String(), relayed)
			}
		})
	}

	t.Run("a person's login, sent by its approver's broker token", func(t *testing.T) {
		caller := testserver.NewBrokerCaller(t)
		const token = "a-tour-token-that-would-approve-again"
		tour.BrokerTokens.Says(token, apitest.PersonScopedTokenAnswer(caller.Jkt))
		id := "tour-record-" + uuid.NewString()
		stored := apitest.TourLoginRecord(id, "approved")
		stored.Approver = apitest.BrokerTestPerson
		tour.Secrets.Answer(http.MethodPost, "/v1/machine-logins/lookup", http.StatusOK, stored)
		approve, lookups := "/v1/credential-requests/"+id+"/approve", tour.Secrets.CallsTo(http.MethodPost, "/v1/machine-logins/lookup")
		response := tour.Serve(caller.Presenting(t, route.Method, "/api/v2"+strings.Replace(pattern, "{id}", id, 1), token,
			map[string]any{"state": "approved", "code": "ABCD-1234"}))
		testserver.AssertGateRefused(t, "the approval sent again by its approver's broker token", response, model.ScopeApprove, "state approved")
		if relayed, looked := tour.Secrets.CallsTo(http.MethodPost, approve),
			tour.Secrets.CallsTo(http.MethodPost, "/v1/machine-logins/lookup")-lookups; relayed != 0 || looked != 0 {
			t.Fatalf("the refused approval was relayed %d times and looked up %d times, want never", relayed, looked)
		}
	})

	t.Run("a service's login denied again", func(t *testing.T) {
		for _, broker := range []struct {
			name, code string
			status     int
		}{
			{"by a caller the broker admits", "RECORD_TERMINAL", http.StatusConflict},
			{"by a restricted member", "NOT_APPROVER", http.StatusForbidden},
		} {
			t.Run(broker.name, func(t *testing.T) {
				id := "tour-record-" + uuid.NewString()
				stored := apitest.TourLoginRecord(id, "denied")
				stored.Approver, stored.Service = "alice", &service
				tour.Secrets.Answer(http.MethodPost, "/v1/machine-logins/lookup", http.StatusOK, stored)
				deny := "/v1/credential-requests/" + id + "/deny"
				tour.Secrets.Answer(http.MethodPost, deny, broker.status, map[string]string{
					"code": broker.code, "error": "the broker's refusal",
				})
				response := tour.Send(t, route, testserver.TourRequest{
					Path: map[string]string{"id": id}, Body: map[string]any{"state": "denied", "code": "ABCD-1234"}, As: testserver.TourPerson("bob"),
				}, "")
				relayed := tour.Secrets.CallsTo(http.MethodPost, deny)
				if broker.status == http.StatusConflict {
					if answered := apitest.DecodeBody[cipherwire.RecordResponse](t, response); response.Code != http.StatusOK || answered.RecordID != id || answered.State != "denied" || relayed != 1 {
						t.Fatalf("the deny sent again answered %d %s and was relayed %d times, want 200 with the login as it stands, relayed once",
							response.Code, response.Body.String(), relayed)
					}
					return
				}
				if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusForbidden || code != "NOT_APPROVER" || relayed != 1 {
					t.Fatalf("the deny sent again answered %d %s and was relayed %d times, want the broker's 403 NOT_APPROVER, relayed once",
						response.Code, response.Body.String(), relayed)
				}
			})
		}
	})
}

func TestAPersonsPodLoginNamesItsPersonOnV2(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	route := tour.RequireMounted(t, http.MethodGet, "/machine-logins")
	tour.Secrets.Answer(http.MethodGet, "/v1/launcher-credentials", http.StatusOK,
		cipherwire.LauncherCredentialsResponse{Credentials: apitest.TourMachineLogins("alice")})
	response := tour.Send(t, route, testserver.TourRequest{As: testserver.TourPerson("alice")}, "")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/machine-logins answered %d %s, want 200", response.Code, response.Body.String())
	}
	persons := map[any]any{}
	for _, login := range apitest.DecodeBody[core.PageForTest[map[string]any]](t, response).Items {
		person, named := login["person"]
		if !named {
			t.Errorf("GET /api/v2/machine-logins answered a login with no person: %v", login)
		}
		persons[login["credential_id"]] = person
	}
	if want := map[any]any{"tour-person-pod-login": "alice", "tour-service-login": nil}; !reflect.DeepEqual(persons, want) {
		t.Errorf("GET /api/v2/machine-logins answered the persons %v, want %v: %s", persons, want, response.Body.String())
	}
}

func TestAnAskSourceThatIsNoIDIsRefused(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	route := tour.RequireMounted(t, http.MethodGet, "/asks")
	for _, source := range []string{"ask:abc", "comment:not-an-id"} {
		response := tour.Send(t, route, testserver.TourRequest{Query: url.Values{"source": {source}}, As: testserver.TourPerson("alice")}, "")
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != "INVALID_QUERY" {
			t.Errorf("GET /api/v2/asks?source=%s answered %d %s, want 400 INVALID_QUERY", source, response.Code, response.Body.String())
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAV2HandoffReadCarriesTheFieldTreesOfItsV1Read(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	contract := testserver.NewTourContract(t)
	recordHandoff := func(t *testing.T, key, phase string, body map[string]any) string {
		t.Helper()
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode the %s handoff body: %v", phase, err)
		}
		created := apitest.SessionRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues/"+key+"/handoffs/"+phase, map[string]any{
			"actor": map[string]any{"kind": "session", "id": apitest.TourRecipient}, "body": string(encoded),
		})
		if created.Code != http.StatusCreated {
			t.Fatalf("record the %s handoff: %d %s", phase, created.Code, created.Body.String())
		}
		return apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, created).ID
	}
	fieldTrees := func(t *testing.T, raw json.RawMessage) map[string]any {
		t.Helper()
		var decoded map[string]any
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("decode the field_trees %s: %v", raw, err)
		}
		return decoded
	}
	issue := tour.Issue(t)
	id := recordHandoff(t, issue.Key, "implement", map[string]any{
		"summary": "Shipped the **parser**.", "count": 3,
		"proof": []any{"`go test ./...` passes.", map[string]string{"command": "go test"}},
	})
	alice := testserver.TourPerson("alice")
	for _, read := range []struct {
		name, pattern, v1, trees string
		request                  testserver.TourRequest
	}{
		{
			name: "one handoff by id", pattern: "/handoffs/{id}", v1: "/api/v1/handoffs/" + id, trees: "field_trees",
			request: testserver.TourRequest{Path: map[string]string{"id": id}, As: alice},
		},
		{
			name: "a phase's latest, with its body", pattern: "/issues/{key}/handoffs",
			v1: "/api/v1/issues/" + issue.Key + "/handoffs/implement/latest", trees: "items.0.field_trees",
			request: testserver.TourRequest{
				Path:  map[string]string{"key": issue.Key},
				Query: url.Values{"phase": {"implement"}, "sort": {"-version"}, "limit": {"1"}, "include": {"body"}}, As: alice,
			},
		},
	} {
		t.Run(read.name, func(t *testing.T) {
			route := tour.RequireMounted(t, http.MethodGet, read.pattern)
			answered := func(trees bool) *httptest.ResponseRecorder {
				t.Helper()
				sending := tour.Request(t, route, read.request, "")
				if trees {
					sending.Header.Set(texttrees.Header, "1")
				}
				response := tour.Serve(sending)
				if response.Code != http.StatusOK {
					t.Fatalf("GET %s (trees=%v) answered %d %s, want 200", route.Pattern, trees, response.Code, response.Body.String())
				}
				contract.Hold(t, route, response)
				return response
			}
			if bare := answered(false); strings.Contains(bare.Body.String(), "field_trees") {
				t.Errorf("GET %s without the header carries field_trees: %s", route.Pattern, bare.Body.String())
			}
			got, held := apitest.ValueAt(t, answered(true), read.trees)
			if !held {
				t.Fatalf("GET %s with the header carries no %s", route.Pattern, read.trees)
			}
			want, _ := apitest.ValueAt(t, apitest.TreesRequest(t, tour.Handler, read.v1, true), "field_trees")
			gotTrees, wantTrees := fieldTrees(t, got), fieldTrees(t, want)
			if _, summary := wantTrees["/summary"]; !summary || len(wantTrees) != 2 {
				t.Fatalf("GET %s answers the field_trees %s, want the trees of /summary and /proof/0 alone", read.v1, want)
			}
			if !reflect.DeepEqual(gotTrees, wantTrees) {
				t.Errorf("GET %s answers the field_trees\n\t%s\nwant those GET %s answers\n\t%s", route.Pattern, got, read.v1, want)
			}
		})
	}

	t.Run("two versions of one phase and a handoff of another", func(t *testing.T) {
		issue := tour.Issue(t)
		first := recordHandoff(t, issue.Key, "implement", map[string]any{"summary": "Wrote the **parser**."})
		second := recordHandoff(t, issue.Key, "implement", map[string]any{"summary": "Shipped the _parser_."})
		review := recordHandoff(t, issue.Key, "review", map[string]any{"summary": "Read the `parser`."})
		v1Trees := map[string]map[string]any{}
		for _, id := range []string{first, second, review} {
			raw, _ := apitest.ValueAt(t, apitest.TreesRequest(t, tour.Handler, "/api/v1/handoffs/"+id, true), "field_trees")
			v1Trees[id] = fieldTrees(t, raw)
			if _, summary := v1Trees[id]["/summary"]; !summary {
				t.Fatalf("GET /api/v1/handoffs/%s answers the field_trees %s, want the tree of /summary", id, raw)
			}
		}
		if reflect.DeepEqual(v1Trees[first], v1Trees[second]) || reflect.DeepEqual(v1Trees[first], v1Trees[review]) ||
			reflect.DeepEqual(v1Trees[second], v1Trees[review]) {
			t.Fatalf("the three handoffs' /api/v1 field_trees are not each their own: %v", v1Trees)
		}
		route := tour.RequireMounted(t, http.MethodGet, "/issues/{key}/handoffs")
		type listedHandoff struct {
			ID         string          `json:"id"`
			Version    int             `json:"version"`
			FieldTrees json.RawMessage `json:"field_trees"`
		}
		list := func(query url.Values) []listedHandoff {
			t.Helper()
			sending := tour.Request(t, route, testserver.TourRequest{Path: map[string]string{"key": issue.Key}, Query: query, As: alice}, "")
			sending.Header.Set(texttrees.Header, "1")
			response := tour.Serve(sending)
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s?%s answered %d %s, want 200", route.Pattern, query.Encode(), response.Code, response.Body.String())
			}
			contract.Hold(t, route, response)
			return apitest.DecodeBody[core.PageForTest[listedHandoff]](t, response).Items
		}

		listed := map[string]bool{}
		for _, item := range list(url.Values{"include": {"body"}}) {
			want, known := v1Trees[item.ID]
			if !known || listed[item.ID] {
				t.Fatalf("GET %s?include=body lists the handoff %s, want each of %s, %s and %s once", route.Pattern, item.ID, first, second, review)
			}
			listed[item.ID] = true
			if got := fieldTrees(t, item.FieldTrees); !reflect.DeepEqual(got, want) {
				t.Errorf("GET %s?include=body answers handoff %s's field_trees %s, want those GET /api/v1/handoffs/%s answers: %v",
					route.Pattern, item.ID, item.FieldTrees, item.ID, want)
			}
		}
		if len(listed) != 3 {
			t.Fatalf("GET %s?include=body lists %d of the issue's 3 handoffs", route.Pattern, len(listed))
		}

		latest := list(url.Values{"phase": {"implement"}, "sort": {"-version"}, "limit": {"1"}, "include": {"body"}})
		if len(latest) != 1 || latest[0].ID != second || latest[0].Version != 2 {
			t.Fatalf("GET %s?phase=implement&sort=-version&limit=1&include=body answers %+v, want version 2 (%s) alone", route.Pattern, latest, second)
		}
		raw, _ := apitest.ValueAt(t, apitest.TreesRequest(t, tour.Handler, "/api/v1/issues/"+issue.Key+"/handoffs/implement/latest", true), "field_trees")
		if got, want := fieldTrees(t, latest[0].FieldTrees), fieldTrees(t, raw); !reflect.DeepEqual(got, want) || !reflect.DeepEqual(want, v1Trees[second]) {
			t.Errorf("the phase's latest answers the field_trees %s, want version 2's, those GET /api/v1/issues/%s/handoffs/implement/latest answers: %s",
				latest[0].FieldTrees, issue.Key, raw)
		}
	})
}
