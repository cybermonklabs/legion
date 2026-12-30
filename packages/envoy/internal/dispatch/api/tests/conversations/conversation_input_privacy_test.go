//go:build testhooks

package conversations_test

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestHiddenConversationInputsMatchMissingInputsBeforeBodyAndKeyHandling(t *testing.T) {
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.PrivateTestProject, "Private conversation input ordering", nil)
	comment := testserver.CreatedID(t, rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "Private comment wording."}))
	message := testserver.CreatedID(t, rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{"body": "Private message wording."}))
	ask := testserver.CreatedID(t, rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Private ask wording?"}))
	rig.MakePrivate(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	for _, version := range []string{"v1", "v2"} {
		for _, source := range []struct{ kind, id string }{{"comments", comment}, {"messages", message}, {"asks", ask}} {
			inside := rig.AsPerson(t, http.MethodGet, "/api/"+version+"/"+source.kind+"/"+source.id, nil)
			apitest.RequireTaken(t, "member reads the input-order control", inside, http.StatusOK)
		}
	}
	type route struct {
		method, path, missing, id string
		body                      any
	}
	var routes []route
	for _, version := range []string{"v1", "v2"} {
		prefix := "/api/" + version
		for _, source := range []struct{ kind, id string }{{"comments", comment}, {"messages", message}, {"asks", ask}} {
			body := map[string]any{"body": ""}
			if source.kind == "asks" {
				body = map[string]any{"question": ""}
			}
			routes = append(routes, route{http.MethodPatch, prefix + "/" + source.kind + "/" + source.id, prefix + "/" + source.kind + "/" + apitest.MissingResult, source.id, body})
		}
		for _, source := range []struct{ kind, id string }{{"comments", comment}, {"messages", message}} {
			routes = append(routes, route{http.MethodPost, prefix + "/" + source.kind + "/" + source.id + "/deliveries", prefix + "/" + source.kind + "/" + apitest.MissingResult + "/deliveries", source.id, map[string]any{"delivery": "not-a-mode"}})
		}
		routes = append(routes, route{http.MethodPost, prefix + "/issues/" + issue + "/comments", prefix + "/issues/" + apitest.MissingIssue + "/comments", issue, map[string]any{"body": ""}})
		routes = append(routes, route{http.MethodPost, prefix + "/issues/" + issue + "/messages", prefix + "/issues/" + apitest.MissingIssue + "/messages", issue, map[string]any{"body": ""}})
		routes = append(routes, route{http.MethodPost, prefix + "/issues/" + issue + "/asks", prefix + "/issues/" + apitest.MissingIssue + "/asks", issue, map[string]any{"question": ""}})
	}
	routes = append(routes, route{http.MethodPut, "/api/v2/comments/" + comment + "/body", "/api/v2/comments/" + apitest.MissingResult + "/body", comment, map[string]any{"body": ""}})
	send := func(row route, path, key string) *httptest.ResponseRecorder {
		request := apitest.WithPerson(apitest.BrokerRequest(t, row.method, path, row.body, "", ""), "bob")
		if key != "" {
			request.Header.Set("Idempotency-Key", key)
		}
		return rig.Serve(request)
	}
	for index, row := range routes {
		t.Run(row.method+" "+row.path, func(t *testing.T) {
			for _, keyed := range []bool{false, true} {
				hiddenKey, missingKey := "", ""
				if keyed {
					hiddenKey = "conversation-input-order-hidden-" + strconv.Itoa(index)
					missingKey = "conversation-input-order-missing-" + strconv.Itoa(index)
				}
				for range 2 {
					hidden := send(row, row.path, hiddenKey)
					missing := send(row, row.missing, missingKey)
					missingID := apitest.MissingResult
					if row.id == issue {
						missingID = apitest.MissingIssue
					}
					want := strings.ReplaceAll(missing.Body.String(), missingID, row.id)
					if hidden.Code != missing.Code || hidden.Body.String() != want {
						t.Errorf("hidden input = %d %s; missing = %d %s", hidden.Code, hidden.Body, missing.Code, missing.Body)
					}
					if strings.Contains(hidden.Body.String(), "Private ") {
						t.Errorf("hidden input disclosed the protected row: %s", hidden.Body)
					}
				}
			}
		})
	}
}

func TestACommentOnAnIssueThatItsCallerCannotSeeIsRefusedInTheMissingIssuesWords(t *testing.T) {
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.PrivateTestProject, "Private comment target", nil)
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	comment := func(version, issue, body, key string) *httptest.ResponseRecorder {
		t.Helper()
		request := apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, "/api/"+version+"/issues/"+issue+"/comments", map[string]any{"body": body}, "", ""), "bob")
		request.Header.Set("Idempotency-Key", key)
		return rig.Serve(request)
	}
	for version, want := range map[string]int{"v1": http.StatusBadRequest, "v2": http.StatusNotFound} {
		key := "sees-every-row-" + version
		response := comment(version, apitest.MissingIssue, "", key)
		if named := response.Header().Get("Idempotency-Key"); response.Code != want || named != key {
			t.Errorf("%s, a caller who sees every row: an empty comment on a missing issue answered %d %s naming the key %q, want the handler's %d naming %q",
				version, response.Code, response.Body, named, want, key)
		}
	}
	rig.MakePrivate(t)
	for _, target := range []string{issue, apitest.MissingIssue} {
		for version, want := range map[string][2]string{"v1": {"NOT_FOUND", "not found"}, "v2": {"ISSUE_NOT_FOUND", "no issue " + target}} {
			for _, body := range []string{"", "A remark."} {
				response := comment(version, target, body, "sees-some-rows-"+version+target+strconv.Itoa(len(body)))
				code, text := testserver.RefusalOf(t, response)
				if response.Code != http.StatusNotFound || code != want[0] || text != want[1] {
					t.Errorf("%s comment %q on %s answered %d %s, want 404 %s %q", version, body, target, response.Code, response.Body, want[0], want[1])
				}
				if key := response.Header().Get("Idempotency-Key"); key != "" {
					t.Errorf("%s comment %q on %s claimed the key %q", version, body, target, key)
				}
			}
		}
	}
}
