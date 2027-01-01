//go:build testhooks

package sight_test

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestARouteForFullMembersAloneGivesALimitedMemberOneAnswer sends each route whose declaration sets FullMembersOnly as a
// limited member, at their own sign-in and with their personal token, at a project that they see, at one that they don't and
// at one that doesn't exist. Each route gives one answer for all three, 403 RESTRICTED_MEMBER unless its caller rule refuses
// the caller before. Such a rule can name the key that was sent, which is no difference. A full member is never refused so.
// A route that has an address under /api/internal beside its public one is asked at both.
func TestARouteForFullMembersAloneGivesALimitedMemberOneAnswer(t *testing.T) {
	t.Parallel()
	fixture := testserver.NewSightFixtureServing(t, apptest.RegisterModules)
	handler := fixture.Rig.Handler
	token := apitest.DecodeBody[apitest.AgentTokenResponse](t, apitest.WantStatus(t, "a limited member's token", apitest.DispatchRequest(t, handler, http.MethodPost,
		"/api/v2/me/agent-tokens", map[string]any{"name": "an agent", "scopes": []string{model.ScopePerson}, "projects": []string{apitest.SightSeen}}, apitest.SightRestricted), http.StatusCreated)).Token
	restricted := apicode.RestrictedMember.Name()
	marked, secondAddresses, refused := 0, 0, map[string]int{}
	for _, route := range apitest.RightsRows(testserver.ServedRoutes(fixture.Rig.Served)) {
		if !route.FullMembersOnly {
			continue
		}
		marked++
		if route.AtSecondAddress() {
			secondAddresses++
		}
		name := route.TableName()
		signedIn := func(path, login string) *httptest.ResponseRecorder {
			asked := fixture.At(route, path, testserver.RouteProbeBodyValue(route))
			request := httptest.NewRequest(asked.Method, asked.Target, strings.NewReader(apitest.AsJSON(t, asked.Body)))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("X-Dispatch-User", login)
			request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			return response
		}
		seen, key := fixture.Path(route, fixture.Seen, false), "NOSUCH"
		if !strings.Contains(route.Pattern, "/projects/{key}") {
			key += "-404"
		}
		seenKey := fixture.Value(route, "key", fixture.Seen)
		rows := []struct{ what, key, path string }{
			{"a row that they see", seenKey, seen},
			{"a row that they don't see", fixture.Value(route, "key", fixture.Hidden), fixture.Path(route, fixture.Hidden, false)},
			{"a row that doesn't exist", key, strings.Replace(seen, "/"+seenKey, "/"+key, 1)},
		}
		for caller, send := range map[string]func(path string) *httptest.ResponseRecorder{
			"at their sign-in": func(path string) *httptest.ResponseRecorder { return signedIn(path, apitest.SightRestricted) },
			"with their token": func(path string) *httptest.ResponseRecorder {
				asked := fixture.At(route, path, testserver.RouteProbeBodyValue(route))
				return apitest.AgentRequest(t, handler, asked.Method, asked.Target, asked.Body, token)
			},
		} {
			answers, codes := map[string][]string{}, map[string]bool{}
			for _, row := range rows {
				response := send(row.path)
				answer := response.Body.String()
				project, _, _ := strings.Cut(row.key, "-")
				for _, sent := range []struct{ text, as string }{{row.key, "<key>"}, {project, "<project>"}} {
					answer = regexp.MustCompile(`\b`+regexp.QuoteMeta(sent.text)+`\b`).ReplaceAllLiteralString(answer, sent.as)
				}
				answers[answer] = append(answers[answer], row.what)
				codes[apitest.GateRefusalOf(response).Code] = true
				if response.Code != http.StatusForbidden {
					t.Errorf("%s, a limited member %s, %s: %d %.300s, want a 403", name, caller, row.what, response.Code, response.Body)
				}
			}
			if len(answers) != 1 {
				t.Errorf("%s, a limited member %s: %d answers, want one: %v", name, caller, len(answers), answers)
			}
			for code := range codes {
				if code == restricted {
					refused[caller]++
				} else if !refusesEveryBrowser(route.Caller) {
					t.Errorf("%s, a limited member %s: %s, want %s", name, caller, code, restricted)
				}
			}
		}
		if control := signedIn(seen, apitest.SightControl); apitest.GateRefusalOf(control).Code == restricted {
			t.Errorf("%s, a full member: %d %.300s", name, control.Code, control.Body)
		}
	}
	t.Logf("%d addresses are for full members alone, %d of them under /api/internal beside a public one: %v refused a limited member by that", marked, secondAddresses, refused)
	if secondAddresses == 0 || refused["at their sign-in"] == 0 || refused["with their token"] == 0 {
		t.Fatal("want each kind of address and each way to sign in")
	}
}
