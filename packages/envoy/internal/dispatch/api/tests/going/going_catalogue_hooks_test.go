//go:build testhooks

package going_test

import (
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// TestTheV2ClaimFollowAndResolveRunThroughTheCallerAgainstV2: the /api/v2 catalogue's claim action,
// both its rows, its follow and unfollow of an ask, and the ask resolve with its fixed state, performed by
// GoingCaller against /api/v2 of a running server, each send the row's method to the path its
// arguments fill, are answered the status the route answers, and send no body member their route
// does not declare: the argument that picks the row stays out, and the state is the row's own.
func TestTheV2ClaimFollowAndResolveRunThroughTheCallerAgainstV2(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	ask := tour.Ask(t, issue)
	doer := &handlerDoer{handler: tour.Handler, login: "alice"}
	caller := core.GoingCaller{Catalogue: api.ServerGoingV2ForTest(tour.Served), BaseURL: "https://dispatch.invalid", Session: apitest.TourRecipient, Doer: doer}
	for _, call := range []struct {
		action    string
		arguments map[string]any
		route     string
		path      string
		status    int
	}{
		{"dispatch_claim", map[string]any{"issue": issue.Key, "release": false}, "PUT /api/v2/issues/{key}/claim", "/api/v2/issues/" + issue.Key + "/claim", http.StatusOK},
		{"dispatch_claim", map[string]any{"issue": issue.Key, "release": true}, "DELETE /api/v2/issues/{key}/claim", "/api/v2/issues/" + issue.Key + "/claim", http.StatusOK},
		{"dispatch_follow", map[string]any{"ask": ask}, "PUT /api/v2/asks/{id}/followers/{session_id}",
			"/api/v2/asks/" + ask + "/followers/" + apitest.TourRecipient, http.StatusOK},
		{"dispatch_unfollow", map[string]any{"ask": ask}, "DELETE /api/v2/asks/{id}/followers/{session_id}",
			"/api/v2/asks/" + ask + "/followers/" + apitest.TourRecipient, http.StatusNoContent},
		{"dispatch_resolve_ask", map[string]any{"ask": ask, "kind": "retracted", "reason": "The tour has its answer elsewhere."},
			"PUT /api/v2/asks/{id}/state", "/api/v2/asks/" + ask + "/state", http.StatusOK},
	} {
		method, pattern, _ := strings.Cut(call.route, " ")
		route := tour.RequireMounted(t, method, strings.TrimPrefix(pattern, "/api/v2"))
		response, err := caller.Do(t.Context(), call.action, call.arguments)
		if err != nil {
			t.Fatalf("%s %v: %v", call.action, call.arguments, err)
		}
		answer, _ := io.ReadAll(response.Body)
		if sent := response.Request.Method + " " + response.Request.URL.Path; response.StatusCode != call.status ||
			sent != route.Method+" "+call.path {
			t.Fatalf("%s %v: %s answered %d %s, want %s %s answered %d", call.action, call.arguments, sent, response.StatusCode, answer,
				route.Method, call.path, call.status)
		}
		declared := jsonMembersOf(route.Body)
		for member := range doer.sent[len(doer.sent)-1] {
			if !declared[member] {
				t.Errorf("%s %v sent the member %q, which %s does not declare", call.action, call.arguments, member, call.route)
			}
		}
	}
	var kind string
	if err := tour.Database.Pool.QueryRow(t.Context(), `select resolution->>'kind' from asks where id = $1`, ask).Scan(&kind); err != nil {
		t.Fatalf("read the ask: %v", err)
	}
	if kind != "retracted" {
		t.Fatalf("the ask's resolution is %q, want retracted by the resolve sent with kind retracted", kind)
	}
}

// TestAGoingLinkRemovalIsRefusedWithNoRequestAndTheLinksStay: remove_external_link is CLI-only.
// Through either catalogue, GoingCaller answers 400 GOING_INPUT naming the command before any
// request, so no PATCH is sent and the issue keeps every link it had.
func TestAGoingLinkRemovalIsRefusedWithNoRequestAndTheLinksStay(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	links := []map[string]string{{"url": "https://ci.example/run/1"}, {"url": "https://docs.example/guide"}}
	if linked := apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, "/api/v1/issues/"+issue.Key,
		map[string]any{"external_links": links}, "alice"); linked.Code != http.StatusOK {
		t.Fatalf("link the issue: %d %s", linked.Code, linked.Body.String())
	}
	read := func() []model.ExternalLink {
		t.Helper()
		answer := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, "alice")
		if answer.Code != http.StatusOK {
			t.Fatalf("read the issue: %d %s", answer.Code, answer.Body.String())
		}
		return apitest.DecodeBody[model.Issue](t, answer).ExternalLinks
	}
	before := read()
	if len(before) != len(links) {
		t.Fatalf("the issue links %v, want the %d links written", before, len(links))
	}
	for name, catalogue := range map[string]core.GoingCatalogue{"v1": api.ServerGoingForTest(tour.Served), "v2": api.ServerGoingV2ForTest(tour.Served)} {
		doer := &handlerDoer{handler: tour.Handler, login: "alice"}
		caller := core.GoingCaller{Catalogue: catalogue, BaseURL: "https://dispatch.invalid", Doer: doer}
		response, err := caller.Do(t.Context(), "dispatch_issue_update", map[string]any{
			"issue": issue.Key, "remove_external_link": links[0]["url"],
		})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var refusal routing.ErrorBody
		if err := json.NewDecoder(response.Body).Decode(&refusal); err != nil {
			t.Fatalf("%s: read the refusal: %v", name, err)
		}
		if response.StatusCode != http.StatusBadRequest || refusal.Code != "GOING_INPUT" ||
			!strings.Contains(refusal.Error, "dispatch issue-update --remove-external-link") {
			t.Fatalf("%s: answered %d %+v, want 400 GOING_INPUT naming the command", name, response.StatusCode, refusal)
		}
		if len(doer.sent) != 0 {
			t.Fatalf("%s: the caller sent %d request(s), want none", name, len(doer.sent))
		}
	}
	if after := read(); !reflect.DeepEqual(after, before) {
		t.Fatalf("the issue links %v after the refusals, want %v", after, before)
	}
}

func jsonMembersOf(body routing.RequestBody) map[string]bool {
	members := map[string]bool{}
	types := []any{body.Type}
	for _, arm := range body.Arms {
		types = append(types, arm)
	}
	for _, value := range types {
		if value == nil {
			continue
		}
		for name := range core.MembersDeclaredByForTest(reflect.TypeOf(value)) {
			members[name] = true
		}
	}
	return members
}

func TestAGoingCallWritesWhatItsArgumentsName(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	toured := tour.Issue(t)
	issue, ask := toured.Key, tour.Ask(t, toured)
	project, _, _ := strings.Cut(issue, "-")
	filed := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": project, "title": "Another issue of the board", "force": true}, "alice")
	apitest.RequireTaken(t, "file another issue", filed, http.StatusCreated)
	other := apitest.DecodeBody[model.Issue](t, filed).Key
	perform := func(t *testing.T, catalogue core.GoingCatalogue, status int, action string, arguments map[string]any) map[string]any {
		t.Helper()
		caller := core.GoingCaller{Catalogue: catalogue, BaseURL: "https://dispatch.invalid", Doer: &handlerDoer{handler: tour.Handler, login: "alice"}}
		response, err := caller.Do(t.Context(), action, arguments)
		if err != nil {
			t.Fatal(err)
		}
		answer, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != status {
			t.Fatalf("%s %v answered %d %s (%v), want %d", action, arguments, response.StatusCode, answer, err, status)
		}
		var body map[string]any
		if err := json.Unmarshal(answer, &body); err != nil {
			t.Fatal(err)
		}
		return body
	}
	for name, catalogue := range map[string]core.GoingCatalogue{"v1": api.ServerGoingForTest(tour.Served), "v2": api.ServerGoingV2ForTest(tour.Served)} {
		t.Run(name+" board move", func(t *testing.T) {
			for _, move := range [][2]string{{issue, other}, {other, issue}} {
				perform(t, catalogue, http.StatusOK, "dispatch_issue_update", map[string]any{"issue": move[0], "before": move[1]})
				var above bool
				if err := tour.Database.Pool.QueryRow(t.Context(), `select moved.rank collate "C" < stays.rank collate "C"
					from issues moved, issues stays where moved.key = $1 and stays.key = $2`, move[0], move[1]).Scan(&above); err != nil {
					t.Fatal(err)
				}
				if !above {
					t.Errorf("%s stands below %s after a move above it", move[0], move[1])
				}
			}
		})
	}
	for _, call := range []struct {
		name, action string
		arguments    map[string]any
		member, want string
	}{
		{"a comment's quote", "dispatch_comment", map[string]any{"body": "On these words.", "artifact": "spec", "quote": "the tour reads"},
			"anchor.quote", "the tour reads"},
		{"a suggestion's replacement", "dispatch_suggest", map[string]any{"artifact": "spec", "quote": "A passage", "replace_with": "Some words"},
			"suggestion.replace_with", "Some words"},
		{"a reply to an ask", "dispatch_comment", map[string]any{"body": "It goes west.", "reply_to_ask": ask}, "ask_id", ask},
	} {
		t.Run("v2 "+call.name, func(t *testing.T) {
			call.arguments["issue"] = issue
			answer := perform(t, api.ServerGoingV2ForTest(tour.Served), http.StatusCreated, call.action, call.arguments)
			parent, member, nested := strings.Cut(call.member, ".")
			got := answer[parent]
			if object, _ := got.(map[string]any); nested {
				got = object[member]
			}
			if got != call.want {
				t.Errorf("the stored comment has %s %v, want %q; the call answered %v", call.member, got, call.want, answer)
			}
		})
	}
}
