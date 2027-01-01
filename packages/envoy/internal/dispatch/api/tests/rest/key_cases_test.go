//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

// If this test fails because it is brittle, delete it.
func TestEveryRouteThatReadsAKeyReadsTheKeyCasesByOneRule(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../text/testdata/cases/keys.json")
	if err != nil {
		t.Fatalf("read the key cases: %v", err)
	}
	var cases []struct {
		Input      string   `json:"input"`
		IssueKey   bool     `json:"issue_key"`
		ProjectKey bool     `json:"project_key"`
		AsWord     []string `json:"as_word"`
		ResultWord bool     `json:"result_word"`
		Written    []string `json:"written"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("read %d key cases: %v", len(cases), err)
	}
	handler, database := testserver.NewTestHandlerWithStore(t)
	const project = "KEYCASE"
	apitest.CreateSuggestionProject(t, handler, project)
	words := checkkit.LineWordsForForTest([]string{"INFRA", "CORE"}, text.Origins{})
	titleKeys := `select coalesce((select array_agg(m[1] order by n)
	                 from ` +
		graphkit.DuplicateTitleKeysForTest("$1::text") + ` with ordinality r(m, n)), '{}'),
	              ` + graphkit.DuplicateNamesAnotherIssueForTest("$1::text") + `
	         from (select 'ZZ-9 is another issue'::text as title, 'ZZ-9'::text as key) i`
	verification := testserver.NewBrokerTokenRig(t)
	verifier := testserver.NewBrokerCaller(t)
	const verifierToken = "key-cases-ci-verification-reader"
	verification.Broker.Says(verifierToken, apitest.ReadOnlyToken(verifier.Jkt))
	statusProjects := map[string]string{
		"CORE-0":           "CORE",
		"INFRA-007":        "INFRA",
		"INFRA-1":          "INFRA",
		"INFRA-431":        "INFRA",
		"AB-1":             "AB",
		"ABCDEFGHIJ-1":     "ABCDEFGHIJ",
		"INFRA-1234567890": "INFRA",
	}

	for _, c := range cases {
		t.Run(c.Input, func(t *testing.T) {
			refused := func(response *httptest.ResponseRecorder, code string) bool {
				return response.Code == http.StatusBadRequest && strings.Contains(response.Body.String(), `"`+code+`"`)
			}

			resolve := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/resolve?"+url.Values{"ref": {c.Input}}.Encode(), nil, "alice")
			if c.IssueKey && resolve.Code != http.StatusNotFound || !c.IssueKey && !refused(resolve, "INVALID_ISSUE_REF") {
				t.Errorf("GET /api/v1/issues/resolve?ref=%s: status=%d body=%s, want 404 as a key no issue holds: %t (issue_key), else 400 INVALID_ISSUE_REF",
					c.Input, resolve.Code, resolve.Body.String(), c.IssueKey)
			}
			listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues?"+url.Values{"ref": {c.Input}}.Encode(), nil, "alice")
			if c.IssueKey && listed.Code != http.StatusOK || !c.IssueKey && !refused(listed, "INVALID_ISSUE_REF") {
				t.Errorf("GET /api/v2/issues?ref=%s: status=%d body=%s, want 200 as a key: %t (issue_key), else 400 INVALID_ISSUE_REF",
					c.Input, listed.Code, listed.Body.String(), c.IssueKey)
			}

			excluded := map[string]*httptest.ResponseRecorder{
				"GET exclude_issue": apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/"+project+"/related?"+url.Values{
					"title": {"Zymurgy ledger"}, "exclude_issue": {c.Input},
				}.Encode(), nil, "alice"),
				"POST exclude_issue": apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/"+project+"/related", map[string]any{
					"title": "Zymurgy ledger", "exclude_issue": c.Input,
				}, "alice"),
				"POST exclude_issues": apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/"+project+"/related", map[string]any{
					"title": "Zymurgy ledger", "exclude_issues": []string{c.Input},
				}, "alice"),
			}
			for read, response := range excluded {
				body := response.Body.String()
				if !refused(response, "EXCLUDE_ISSUE_INPUT") || strings.Contains(body, "is not an issue key") == c.IssueKey {
					t.Errorf("%s %s: status=%d body=%s, want 400 EXCLUDE_ISSUE_INPUT for its shape: %t (issue_key %t), else as no issue of %s",
						read, c.Input, response.Code, body, !c.IssueKey, c.IssueKey, project)
				}
			}

			if roots, err := documents.ParseSpecRootsForTest(c.Input); c.IssueKey && (err != nil || !slices.Equal(roots, []string{c.Input})) || !c.IssueKey && err == nil {
				t.Errorf("parseSpecRoots(%q) = %q, %v, want it taken as the one root exactly where issue_key is %t", c.Input, roots, err, c.IssueKey)
			}

			path := "/api/v2/ci-verification?" + apitest.CiVerificationQueryValues(c.Input, apitest.CiVerificationHead()).Encode()
			response := verification.Serve(verifier.Presenting(t, http.MethodGet, path, verifierToken, nil))
			if refused(response, "INVALID_QUERY") == c.IssueKey {
				t.Errorf("GET %s: status=%d body=%s, want 400 INVALID_QUERY exactly where the issue is no key, issue_key being %t",
					path, response.Code, response.Body.String(), c.IssueKey)
			}

			checks := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/related-checks?"+url.Values{"project": {c.Input}}.Encode(), nil, "alice")
			if c.ProjectKey && checks.Code != http.StatusOK || !c.ProjectKey && !refused(checks, "INVALID_PROJECT") {
				t.Errorf("GET /api/v1/related-checks?project=%s: status=%d body=%s, want 200 as a project key: %t (project_key), else 400 INVALID_PROJECT",
					c.Input, checks.Code, checks.Body.String(), c.ProjectKey)
			}

			if c.Input == strings.ToUpper(c.Input) {
				lexeme := strings.ToLower(c.Input)
				kept, _ := graphkit.NearCopyScoreTermsForTest(searchkit.RelatedTermsForTest{Terms: []searchkit.RelatedTermForTest{{Lexeme: lexeme, IDF: 1}}}, map[string]bool{})
				if dropped := len(kept) == 0; dropped != c.IssueKey {
					t.Errorf("nearCopyScoreTerms leaves out the lexeme %q: %t, want issue_key %t", lexeme, dropped, c.IssueKey)
				}
			}

			var found []string
			var namesAnother bool
			if err := database.Pool.QueryRow(context.Background(), titleKeys, c.Input).Scan(&found, &namesAnother); err != nil {
				t.Fatalf("read the title rule's keys of %q: %v", c.Input, err)
			}
			if !slices.Equal(found, c.AsWord) {
				t.Errorf("duplicateTitleKeys finds %q in the title %q, want as_word %q", found, c.Input, c.AsWord)
			}
			if namesAnother != (len(c.AsWord) > 0) {
				t.Errorf("duplicateNamesAnotherIssue of the title %q against a candidate titled for ZZ-9 = %t, want %t, as_word being %q",
					c.Input, namesAnother, len(c.AsWord) > 0, c.AsWord)
			}

			if dropped := checkkit.LineWordsKeepForTest(words, c.Input) != c.Input; dropped != c.ResultWord {
				t.Errorf("a result line keeps %q of %q: it drops the input %t, want result_word %t", checkkit.LineWordsKeepForTest(words, c.Input), c.Input, dropped, c.ResultWord)
			}

			if keys, _ := searchkit.SearchKeyFormsForTest(c.Input); !slices.Equal(keys, c.Written) {
				t.Errorf("searchKeyForms(%q) = %q, want written %q", c.Input, keys, c.Written)
			}

			var childKey bool
			if err := database.Pool.QueryRow(context.Background(), `select $1::text ~ $2`, c.Input, core.ChildEventIssueKeyPatternForTest).Scan(&childKey); err != nil {
				t.Fatalf("match %q against childEventIssueKeyPattern: %v", c.Input, err)
			}
			if childKey != c.IssueKey {
				t.Errorf("childEventIssueKeyPattern matches %q: %t, want issue_key %t", c.Input, childKey, c.IssueKey)
			}

			status := "- " + c.Input + " moved from `todo` to `done` (`include_children`)"
			wantProject := statusProjects[c.Input]
			wantStatus := status
			if wantProject != "" {
				wantStatus = "- an issue moved (`include_children`)"
			}
			var gotProject string
			goProjected, _ := contracts.RedactDispatchStatusComment(status, func(project string) bool {
				gotProject = project
				return project == "TEST"
			})
			if gotProject != wantProject {
				t.Errorf("Go status projection reads project %q from %q, want %q", gotProject, c.Input, wantProject)
			}
			if goProjected != wantStatus {
				t.Errorf("Go status projection of %q = %q, want %q", status, goProjected, wantStatus)
			}
			var projected string
			if err := database.Pool.QueryRow(context.Background(), `select `+refs.StatusCommentBodySQL("$1::text", "$2::jsonb", "$3"),
				status, core.ParentStatusRuleActor, access.VisibilityArgument(model.Viewer{Sees: []string{"TEST"}})).Scan(&projected); err != nil {
				t.Fatalf("project the status line %q: %v", status, err)
			}
			if projected != wantStatus {
				t.Errorf("SQL status projection of %q = %q, want %q", status, projected, wantStatus)
			}
			if projected != goProjected {
				t.Errorf("status projection of %q differs: SQL %q, Go %q", status, projected, goProjected)
			}
		})
	}
}
