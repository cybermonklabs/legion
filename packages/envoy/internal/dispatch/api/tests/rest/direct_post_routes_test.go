//go:build testhooks

package rest_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var directCallers = []apitest.DirectCaller{
	{Name: "a credential naming no session"},
	{Name: "a session outside the conversation", Session: apitest.StrangerSession},
	{Name: "the conversation's session", Session: apitest.DirectSession},
	{Name: "a person", Person: true},
}

var directPostAnswers = map[apitest.DirectPostRule][4]apitest.DirectAnswer{
	apitest.RuleSessionRead:   {{Status: 400, Code: "SESSION_REQUIRED"}, {Status: 403, Code: "THREAD_FORBIDDEN"}, {Status: 200, Code: ""}, {Status: 200, Code: ""}},
	apitest.RuleRefusedWrite:  {{Status: 409, Code: "NOT_AN_ISSUE_MESSAGE"}, {Status: 409, Code: "NOT_AN_ISSUE_MESSAGE"}, {Status: 409, Code: "NOT_AN_ISSUE_MESSAGE"}, {Status: 409, Code: "NOT_AN_ISSUE_MESSAGE"}},
	apitest.RuleReply:         {{Status: apitest.AnyStatus4xx, Code: ""}, {Status: 403, Code: "REPLY_FORBIDDEN"}, {Status: apitest.AnyStatus2xx, Code: ""}, {Status: 403, Code: "REPLY_FORBIDDEN"}},
	apitest.RuleRetry:         {{Status: apitest.AnyStatus4xx, Code: ""}, {Status: 403, Code: "THREAD_FORBIDDEN"}, {Status: apitest.AnyStatus2xx, Code: ""}, {Status: apitest.AnyStatus2xx, Code: ""}},
	apitest.RuleTake:          {{Status: apitest.AnyStatus4xx, Code: ""}, {Status: 403, Code: "ACCEPT_FORBIDDEN"}, {Status: apitest.AnyStatus2xx, Code: ""}, {Status: 403, Code: "ACCEPT_FORBIDDEN"}},
	apitest.RuleNotOnTheIssue: {{Status: 404, Code: ""}, {Status: 404, Code: ""}, {Status: 404, Code: ""}, {Status: 404, Code: ""}},
}

// TestEveryCommentIDRouteActsOnADirectPostByItsRule: every route of the table whose {id} the table
// names a comment's or a message's, under each method and at each version, is a row of
// directPostRoutes, which names its rule, and each row, called on a post of a direct conversation
// four ways (directCallers), answers by its rule: a read by the session rule, an answer by the
// reply rule, a Retry and the take by the conversation, and every other write refused with no text.
// Each read is asked with every option its route declares, and answers whoever reads the post
// without it. An id prefix of the post is answered by the same rule as the whole id. Every refusal
// holds none of the post's text, and a refused write stores nothing. A route the table serves and
// the list leaves out fails.
func TestEveryCommentIDRouteActsOnADirectPostByItsRule(t *testing.T) {
	t.Parallel()
	served := map[string]bool{}
	var sessionReads []core.ApiRouteForTest
	for _, route := range testserver.NoteModules("direct_post_routes", api.ServerRoutesForTest((api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{TestHooks: core.TestHooks{Enabled: true}}})))) {
		if route.IDs != nil && (route.IDs.Kind == "comment" || route.IDs.Kind == "message") {
			name := route.Method + " " + route.Pattern
			served[name] = true
			if apitest.DirectPostRoutes[name].Rule == apitest.RuleSessionRead {
				sessionReads = append(sessionReads, route)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(served)) {
		if _, listed := apitest.DirectPostRoutes[name]; !listed {
			t.Errorf("%s takes the id of a comment or a message, and directPostRoutes names no rule of it", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(apitest.DirectPostRoutes)) {
		if !served[name] {
			t.Errorf("directPostRoutes names %s, which the table does not serve as a route of a comment's or a message's id", name)
		}
	}
	rig := testserver.NewDirectPostRig(t)
	person := directCallers[len(directCallers)-1]
	t.Run("a person's token", func(t *testing.T) {
		text := apitest.DirectText("A post a person's token reads")
		post := rig.Post(t, apitest.DirectSession, text)
		token := apitest.MintPersonalToken(t, rig.Handler, "alice", "direct-post-reader", nil).Token
		read := func(route core.ApiRouteForTest, id string) *httptest.ResponseRecorder {
			return apitest.BearerTokenRequest(t, rig.Handler, route.Method, directPath(route.Pattern, id, rig.Issue), token, nil)
		}
		for _, route := range sessionReads {
			for _, id := range []string{post, post[:13]} {
				if response := read(route, id); response.Code != http.StatusOK ||
					apitest.DirectPostRoutes[route.Method+" "+route.Pattern].Text && !strings.Contains(response.Body.String(), text) {
					t.Errorf("%s %s by %s: status=%d body=%s, want 200 as the person reads it", route.Method, route.Pattern, id, response.Code, response.Body.String())
				}
			}
		}
		apitest.SeedExec(t, rig.Database, "write a post whose id starts as the first one's",
			`insert into comments (id, direct_session_id, author, body) values ($1, $2, '{"kind":"user","id":"alice"}', 'Another post to S.')`,
			post[:9]+"0000-4000-8000-000000000000", apitest.DirectSession)
		for _, route := range sessionReads {
			if response := read(route, post[:8]); response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), text) {
				t.Errorf("%s %s by the prefix of two posts: status=%d body=%s, want 409 with the post's first line", route.Method, route.Pattern, response.Code, response.Body.String())
			}
		}
	})
	written := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/messages", map[string]any{"body": "A post of the issue."}, "alice")
	if written.Code != http.StatusCreated {
		t.Fatalf("alice's post on %s: status=%d body=%s, want 201", rig.Issue, written.Code, written.Body.String())
	}
	issuePost := apitest.DecodeBody[model.Message](t, written).ID
	for _, name := range slices.Sorted(maps.Keys(apitest.DirectPostRoutes)) {
		row := apitest.DirectPostRoutes[name]
		t.Run(string(row.Rule)+" "+strings.ReplaceAll(name, "/", "."), func(t *testing.T) {
			text := apitest.DirectText("A post of " + name)
			post := rig.Post(t, apitest.DirectSession, text)
			method, pattern, _ := strings.Cut(name, " ")
			for index, caller := range directCallers {
				before := testserver.DirectPostState(t, rig, post)
				response := rig.CallAs(t, caller, method, directPath(pattern, post, rig.Issue), row, text)
				want := directPostAnswers[row.Rule][index]
				if !want.Holds(response) {
					t.Errorf("%s: status=%d body=%s, want %d %s", caller.Name, response.Code, response.Body.String(), want.Status, want.Code)
				}
				if response.Code >= 400 {
					if strings.Contains(response.Body.String(), text) {
						t.Errorf("%s: the refusal holds the post's text: %s", caller.Name, response.Body.String())
					}
					if method != http.MethodGet {
						if after := testserver.DirectPostState(t, rig, post); after != before {
							t.Errorf("%s: the refused %s wrote:\nbefore %s\nafter  %s", caller.Name, name, before, after)
						}
					}
				}
				if method == http.MethodGet && response.Code == http.StatusOK && row.Text && !strings.Contains(response.Body.String(), text) {
					t.Errorf("%s: the read answers 200 without the post's text: %s", caller.Name, response.Body.String())
				}
			}
		})
	}
	t.Run("each option of a read", func(t *testing.T) {
		text := apitest.DirectText("A post read with each option")
		post := rig.Post(t, apitest.DirectSession, text)
		cut := apitest.DatabaseCut(t, rig.Database)
		apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
		for _, route := range sessionReads {
			name := route.Method + " " + route.Pattern
			for _, variant := range directPostReadVariants(t, route, cut.String()) {
				for _, trees := range []string{"", "1"} {
					row := apitest.DirectPostRoutes[name]
					row.Header = map[string]string{"Dispatch-Trees": trees}
					asked := fmt.Sprintf("%s?%s with %s %q", name, variant.Query, "Dispatch-Trees", trees)
					onIssue := rig.CallAs(t, person, route.Method, apitest.WithQuery(directPath(route.Pattern, issuePost, rig.Issue), variant.Query), row, "")
					if onIssue.Code != http.StatusOK {
						t.Errorf("%s of an issue's post: status=%d body=%s, want 200: the option compares nothing", asked, onIssue.Code, onIssue.Body.String())
					}
					for index, caller := range directCallers {
						response := rig.CallAs(t, caller, route.Method, apitest.WithQuery(directPath(route.Pattern, post, rig.Issue), variant.Query), row, text)
						body := response.Body.String()
						if want := directPostAnswers[apitest.RuleSessionRead][index]; !want.Holds(response) {
							t.Errorf("%s of %s: status=%d body=%s, want %d %s", asked, caller.Name, response.Code, body, want.Status, want.Code)
						}
						if holds := strings.Contains(body, text); holds != (row.Text && response.Code == http.StatusOK) && (row.Text || response.Code >= 400) {
							t.Errorf("%s of %s: status=%d holds the post's text %t: %s", asked, caller.Name, response.Code, holds, body)
						}
						if response.Code == http.StatusOK && strings.Contains(variant.Query, "include=blocks") && !strings.Contains(body, `"blocks":`) {
							t.Errorf("%s of %s: the read answers 200 without the blocks it asked for: %s", asked, caller.Name, body)
						}
					}
				}
			}
		}
	})
	t.Run("an id prefix", func(t *testing.T) {
		text := apitest.DirectText("A post read by a prefix")
		post := rig.Post(t, apitest.DirectSession, text)
		for index, caller := range directCallers {
			response := rig.CallAs(t, caller, http.MethodGet, "/api/v2/comments/"+post[:13], apitest.DirectPostRoute{Rule: apitest.RuleSessionRead}, text)
			if want := directPostAnswers[apitest.RuleSessionRead][index]; !want.Holds(response) {
				t.Errorf("%s: status=%d body=%s, want %d %s", caller.Name, response.Code, response.Body.String(), want.Status, want.Code)
			}
			if response.Code >= 400 && strings.Contains(response.Body.String(), text) {
				t.Errorf("%s: the refusal holds the post's text: %s", caller.Name, response.Body.String())
			}
		}
	})
}

func directPostReadVariants(t *testing.T, route core.ApiRouteForTest, cut string) []apitest.ReadVariant {
	t.Helper()
	at := url.QueryEscape(cut)
	variants := routedrives.StoredTextVariants(route)
	add := func(query string) { variants = append(variants, apitest.ReadVariant{Name: query, Query: query}) }
	if route.Read.AsOf == core.AsOfAnswersForTest {
		add("as_of=" + at)
	}
	declared := queryKeysOf(route)
	if slices.Contains(declared, "delivery_session") {
		add("delivery_session=" + apitest.DirectSession + "&delivery_target=" + url.QueryEscape("session:"+apitest.DirectSession) + "&delivery_attempt=1")
	}
	if slices.Contains(declared, "limit") {
		add("limit=1&before=" + at + url.QueryEscape(",1"))
	} else if slices.Contains(declared, "before") {
		add("before=" + at)
	}
	for _, key := range declared {
		if route.Kind == core.KindLogForTest && (key == "offset" || key == "after") {
			continue
		}
		if !slices.ContainsFunc(variants, func(variant apitest.ReadVariant) bool {
			asked, err := url.ParseQuery(variant.Query)
			return err == nil && asked.Has(key)
		}) {
			t.Errorf("%s %s declares the option %s, which directPostReadVariants asks no read with", route.Method, route.Pattern, key)
		}
	}
	return variants
}

func queryKeysOf(route core.ApiRouteForTest) []string {
	var keys []string
	var walk func(shape reflect.Type)
	walk = func(shape reflect.Type) {
		for position := range shape.NumField() {
			field := shape.Field(position)
			if field.Anonymous {
				walk(field.Type)
				continue
			}
			if key, _, _ := strings.Cut(field.Tag.Get("query"), ","); key != "" {
				keys = append(keys, key)
			}
		}
	}
	if params := core.ApiRouteShapeForTest(route).Params; params != nil {
		walk(reflect.Indirect(reflect.ValueOf(params)).Type())
	}
	return keys
}

func directPath(pattern, post, issue string) string {
	return strings.NewReplacer("{id}", post, "{key}", issue, "{attempt}", "1", "{session_id}", apitest.StrangerSession).Replace(pattern)
}
