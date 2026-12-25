package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"testing"
)

// TestZZTesterTheV2DocumentListsTheIssueListRefusals is the INFRA-7548 tester's throwaway probe,
// never merged: it reads the served /api/v2 document and reports every place that names each
// refusal code c-filters cites (INVALID_QUERY, QUERY_KEY_UNKNOWN, AS_OF_TOKEN_NOT_SERVED), the
// responses each issue-list GET lists, and the default response's text. It fails when a code is
// named nowhere in the document.
func TestZZTesterTheV2DocumentListsTheIssueListRefusals(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	register(mux, t.Context(), Deps{})
	response := readServedOpenAPI(t, mux, "", "")
	var document any
	if err := json.Unmarshal(response.Body.Bytes(), &document); err != nil {
		t.Fatal(err)
	}
	found := map[string][]string{}
	var walk func(path string, node any)
	walk = func(path string, node any) {
		switch v := node.(type) {
		case map[string]any:
			for k, child := range v {
				walk(path+"/"+k, child)
			}
		case []any:
			for i, child := range v {
				walk(fmt.Sprintf("%s/%d", path, i), child)
			}
		case string:
			for _, code := range []string{"INVALID_QUERY", "QUERY_KEY_UNKNOWN", "AS_OF_TOKEN_NOT_SERVED"} {
				if strings.Contains(v, code) {
					at := strings.Index(v, code)
					from := max(0, at-160)
					found[code] = append(found[code], path+": ..."+v[from:min(len(v), at+len(code)+80)])
				}
			}
		}
	}
	walk("", document)
	for _, code := range []string{"INVALID_QUERY", "QUERY_KEY_UNKNOWN", "AS_OF_TOKEN_NOT_SERVED"} {
		places := found[code]
		sort.Strings(places)
		t.Logf("%s is named at %d places", code, len(places))
		for _, place := range places {
			if strings.Contains(place, "/api/v2/issues") || strings.Contains(place, "{key}~1issues") || strings.Contains(place, "/info/") || strings.Contains(place, "/components/") || len(places) <= 12 {
				t.Logf("  %s", strings.ReplaceAll(place, "\n", " "))
			}
		}
		if len(places) == 0 {
			t.Errorf("the /api/v2 document names %s nowhere", code)
		}
	}
	paths := document.(map[string]any)["paths"].(map[string]any)
	for _, path := range []string{"/api/v2/issues", "/api/v2/projects/{key}/issues"} {
		get := paths[path].(map[string]any)["get"].(map[string]any)
		description, _ := get["description"].(string)
		t.Logf("GET %s description: %s", path, strings.ReplaceAll(description, "\n", " "))
		raw, _ := json.Marshal(get["responses"].(map[string]any)["default"])
		t.Logf("GET %s default response: %.600s", path, raw)
	}
}
