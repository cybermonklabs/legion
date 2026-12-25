package api

import (
	"encoding/json"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// TestZZTesterTheV2DocumentListsTheIssueListRefusals is the INFRA-7548 tester's throwaway probe,
// never merged: the served /api/v2 document's GET operations of both issue-list routes list the
// refusals c-filters names: 400 INVALID_QUERY (changed_after with offset, key= past 250), 400
// QUERY_KEY_UNKNOWN (as_of) and 403 AS_OF_TOKEN_NOT_SERVED (a cut token).
var refPattern = regexp.MustCompile(`"\$ref":\s*"#/components/([A-Za-z]+)/([^"]+)"`)

func TestZZTesterTheV2DocumentListsTheIssueListRefusals(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	register(mux, t.Context(), Deps{})
	response := readServedOpenAPI(t, mux, "", "")
	var document struct {
		Paths map[string]map[string]struct {
			Responses map[string]json.RawMessage `json:"responses"`
		} `json:"paths"`
		Components map[string]map[string]json.RawMessage `json:"components"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &document); err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{"400": {"INVALID_QUERY", "QUERY_KEY_UNKNOWN"}, "403": {"AS_OF_TOKEN_NOT_SERVED"}}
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
		for status, codes := range want {
			body := string(operation.Responses[status])
			for _, ref := range refPattern.FindAllStringSubmatch(body, -1) {
				body += string(document.Components[ref[1]][ref[2]])
			}
			if body == "" {
				t.Errorf("GET %s lists no %s response", path, status)
				continue
			}
			for _, code := range codes {
				if !strings.Contains(body, code) {
					t.Errorf("GET %s's %s response names no %s: %.400s", path, status, code, body)
				}
			}
			t.Logf("GET %s %s: %.600s", path, status, body)
		}
	}
}
