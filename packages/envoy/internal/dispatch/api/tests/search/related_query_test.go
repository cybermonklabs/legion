//go:build testhooks

package search_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestTheRelatedSearchReadsItsQueryAndItsBody sends the check for related items each form of its query
// and of its body: what it finds, and with which code it refuses the rest.
func TestTheRelatedSearchReadsItsQueryAndItsBody(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateSuggestionProject(t, handler, "RQUERY")
	apitest.CreateSuggestionProject(t, handler, "RAWAY")
	target := apitest.CreateSearchIssue(t, handler, "RQUERY", "Zymurgy ledger drifts", "")
	second := apitest.CreateSearchIssue(t, handler, "RQUERY", "Zymurgy ledger totals", "")
	elsewhere := apitest.CreateSearchIssue(t, handler, "RAWAY", "Zymurgy ledger drifts", "")
	before := relatedWrites(t, database)
	const path, check = "/api/v2/projects/RQUERY/related-searches", `{"title":"Zymurgy ledger"}`
	send := func(t *testing.T, target, body, contentType string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
		request.Header.Set("X-Dispatch-User", "alice")
		request.Header.Set("Content-Type", contentType)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}

	for _, test := range []struct {
		name, query, body string
		want              []string
	}{
		{"a title", "", check, []string{target, second}},
		{"a text", "", `{"text":"Zymurgy ledger"}`, []string{target, second}},
		{"every member", "", `{"title":"Zymurgy","text":"ledger","exclude_issue":"","exclude_issues":[],"keywords_only":false}`, []string{target, second}},
		{"an issue that is left out", "", `{"title":"Zymurgy ledger","exclude_issue":" ` + target + ` "}`, []string{second}},
		{"issues that are left out", "", `{"title":"Zymurgy ledger","exclude_issues":["` + target + `"," "]}`, []string{second}},
		{"no member", "", `{}`, nil},
		{"a title of the most characters", "", `{"title":"` + strings.Repeat("a", contracts.IssueTitleMax) + `"}`, nil},
		{"the other projects", "?include=other_projects", check, []string{target, second}},
		{"the other projects two times", "?include=other_projects,other_projects", check, []string{target, second}},
		{"the other projects in two values", "?include=other_projects&include=other_projects", check, []string{target, second}},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := send(t, path+test.query, test.body, "application/json")
			if response.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s, want 200", response.Code, response.Body)
			}
			found := apitest.RelatedOwners(apitest.DecodeBody[apitest.TestSuggestions](t, response))
			slices.Sort(found)
			if !slices.Equal(found, slices.Sorted(slices.Values(test.want))) {
				t.Errorf("found %v, want %v: %s", found, test.want, response.Body)
			}
		})
	}

	many := make([]string, 51)
	for index := range many {
		many[index] = fmt.Sprintf("%q", target)
	}
	for _, test := range []struct {
		name, target, body, contentType string
		status                          int
		code, input                     string
	}{
		{"an include that it does not have", path + "?include=scores", check, "", http.StatusBadRequest, "INVALID_INPUT", "include"},
		{"an include of no value", path + "?include=", check, "", http.StatusBadRequest, "INVALID_INPUT", "include"},
		{"a key that it does not have", path + "?limit=1", check, "", http.StatusBadRequest, "QUERY_KEY_UNKNOWN", "limit"},
		{"no body", path, "", "", http.StatusBadRequest, "INVALID_INPUT", ""},
		{"a body that is no JSON", path, `{"title":`, "", http.StatusBadRequest, "INVALID_INPUT", ""},
		{"a body that is a list", path, `[]`, "", http.StatusBadRequest, "INVALID_INPUT", ""},
		{"a title that is a number", path, `{"title":1}`, "", http.StatusBadRequest, "INVALID_INPUT", "title"},
		{"a title that is null", path, `{"title":null}`, "", http.StatusBadRequest, "INVALID_INPUT", "title"},
		{"a title two times", path, `{"title":"Zymurgy","title":"ledger"}`, "", http.StatusBadRequest, "INVALID_INPUT", ""},
		{"a member that it does not have", path, `{"title":"Zymurgy","limit":1}`, "", http.StatusBadRequest, "INVALID_INPUT", ""},
		{"a title with a NUL", path, `{"title":"a\u0000"}`, "", http.StatusBadRequest, "INVALID_INPUT", ""},
		{"a title over the most characters", path, `{"title":"` + strings.Repeat("a", contracts.IssueTitleMax+1) + `"}`, "", http.StatusBadRequest, "CAP_EXCEEDED", ""},
		{"an issue of another project", path, `{"title":"Zymurgy","exclude_issue":"` + elsewhere + `"}`, "", http.StatusBadRequest, "EXCLUDE_ISSUE_INPUT", ""},
		{"a left-out issue that is no key", path, `{"title":"Zymurgy","exclude_issue":"ledger"}`, "", http.StatusBadRequest, "EXCLUDE_ISSUE_INPUT", ""},
		{"more left-out issues than it takes", path, `{"title":"Zymurgy","exclude_issues":[` + strings.Join(many, ",") + `]}`, "", http.StatusBadRequest, "EXCLUDE_ISSUE_INPUT", ""},
		{"a project that does not exist", "/api/v2/projects/GONE/related-searches", check, "", http.StatusNotFound, "PROJECT_NOT_FOUND", ""},
		{"a title over the most characters in a project that does not exist", "/api/v2/projects/GONE/related-searches", `{"title":"` + strings.Repeat("a", contracts.IssueTitleMax+1) + `"}`, "", http.StatusNotFound, "PROJECT_NOT_FOUND", ""},
		{"a body of another type", path, check, "text/plain", http.StatusUnsupportedMediaType, "UNSUPPORTED_MEDIA_TYPE", ""},
	} {
		t.Run("refuses "+test.name, func(t *testing.T) {
			if test.contentType == "" {
				test.contentType = "application/json"
			}
			response := send(t, test.target, test.body, test.contentType)
			var refusal struct{ Code, Error, Input string }
			if err := json.Unmarshal(response.Body.Bytes(), &refusal); err != nil {
				t.Fatalf("status=%d body=%s: %v", response.Code, response.Body, err)
			}
			if response.Code != test.status || refusal.Code != test.code || refusal.Input != test.input || refusal.Error == "" {
				t.Errorf("status=%d body=%s, want %d %s of the input %q", response.Code, response.Body, test.status, test.code, test.input)
			}
		})
	}
	expectNothingWritten(t, database, before)
}
