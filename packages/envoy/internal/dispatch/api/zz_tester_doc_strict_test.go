package api

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"testing"
)

// TestZZTesterTheV2DocumentListsTheIssueListRefusals is the INFRA-7548 tester's throwaway probe,
// never merged: in the served /api/v2 document, each issue-list GET's own entry lists under
// x-refusal-codes each refusal c-filters cites, 400 INVALID_QUERY (an offset beside changed_after,
// key= past its cap), 400 QUERY_KEY_UNKNOWN (as_of) and 403 AS_OF_TOKEN_NOT_SERVED (a cut token),
// and its description names each.
func TestZZTesterTheV2DocumentListsTheIssueListRefusals(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	register(mux, t.Context(), Deps{})
	response := readServedOpenAPI(t, mux, "", "")
	var document struct {
		Paths map[string]map[string]struct {
			Description string                     `json:"description"`
			Responses   map[string]json.RawMessage `json:"responses"`
			Refusals    map[string]any             `json:"x-refusal-codes"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &document); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/v2/issues", "/api/v2/projects/{key}/issues"} {
		operation, ok := document.Paths[path]["get"]
		if !ok {
			t.Errorf("the document has no GET %s", path)
			continue
		}
		statuses := make([]string, 0, len(operation.Responses))
		for status := range operation.Responses {
			statuses = append(statuses, status)
		}
		sort.Strings(statuses)
		t.Logf("GET %s lists responses %v", path, statuses)
		for code, status := range map[string]float64{"INVALID_QUERY": 400, "QUERY_KEY_UNKNOWN": 400, "AS_OF_TOKEN_NOT_SERVED": 403} {
			if got, ok := operation.Refusals[code].(float64); !ok || got != status {
				t.Errorf("GET %s's x-refusal-codes name %s as %v, want %v", path, code, operation.Refusals[code], status)
			} else {
				t.Logf("GET %s's x-refusal-codes: %s %v (of %d codes)", path, code, got, len(operation.Refusals))
			}
		}
		for _, phrase := range []string{"an offset other than 0 beside it is 400 INVALID_QUERY", "more is 400 INVALID_QUERY", "as_of among them, with 400 QUERY_KEY_UNKNOWN", "403 AS_OF_TOKEN_NOT_SERVED"} {
			if at := strings.Index(operation.Description, phrase); at < 0 {
				t.Errorf("GET %s's description does not say %q", path, phrase)
			} else {
				t.Logf("GET %s says: ...%s...", path, operation.Description[max(0, at-120):min(len(operation.Description), at+len(phrase)+40)])
			}
		}
	}
}
