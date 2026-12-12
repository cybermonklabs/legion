package api

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestV2PeopleDirectoryKeepsAgentAuthorityNamesAndExactPageTotals(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedExec(t, database, "signed-in directory names", `insert into people (email, name) values
		('sam.one@example.com', 'Sam One'), ('sam.two@example.com', 'Sam Two'), ('unnamed@example.com', null)`)
	v1 := agentRequest(t, handler, http.MethodGet, "/api/v1/people", nil, "agent-token")
	if v1.Code != http.StatusOK {
		t.Fatalf("v1 directory: %d %s", v1.Code, v1.Body)
	}
	want := decodeBody[[]map[string]any](t, v1)
	if len(want) < 3 {
		t.Fatalf("directory fixture = %s", v1.Body)
	}
	for index := 1; index < len(want); index++ {
		if want[index-1]["email"].(string) >= want[index]["email"].(string) {
			t.Fatalf("directory is not ordered by email: %s", v1.Body)
		}
	}
	for offset := 0; offset <= len(want)+1; offset++ {
		target := fmt.Sprintf("/api/v2/people?limit=1&offset=%d", offset)
		response := agentRequest(t, handler, http.MethodGet, target, nil, "agent-token")
		if response.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", target, response.Code, response.Body)
		}
		got := decodeBody[page[map[string]any]](t, response)
		if got.Total != len(want) || got.Limit != 1 || got.Offset != offset || got.Items == nil {
			t.Fatalf("%s: %s", target, response.Body)
		}
		if offset >= len(want) {
			if len(got.Items) != 0 {
				t.Fatalf("beyond end: %s", response.Body)
			}
			continue
		}
		if len(got.Items) != 1 || !reflect.DeepEqual(got.Items[0], want[offset]) {
			t.Fatalf("%s: %s, want %#v", target, response.Body, want[offset])
		}
		if _, present := got.Items[0]["name"]; !present {
			t.Fatalf("nullable name was omitted: %s", response.Body)
		}
	}
	defaults := agentRequest(t, handler, http.MethodGet, "/api/v2/people", nil, "agent-token")
	if defaults.Code != http.StatusOK || decodeBody[page[directoryPerson]](t, defaults).Limit != 50 {
		t.Fatalf("default page: %d %s", defaults.Code, defaults.Body)
	}
	maximum := agentRequest(t, handler, http.MethodGet, "/api/v2/people?limit=200", nil, "agent-token")
	if maximum.Code != http.StatusOK {
		t.Fatalf("maximum page: %d %s", maximum.Code, maximum.Body)
	}
	for _, tc := range []struct{ query, code string }{
		{"?limit=201", "INVALID_LIMIT"}, {"?limit=0", "INVALID_LIMIT"},
		{"?offset=-1", "INVALID_OFFSET"}, {"?as_of=2026-01-01T00:00:00Z", "QUERY_KEY_UNKNOWN"},
		{"?project=TEST", "QUERY_KEY_UNKNOWN"}, {"?unknown=1", "QUERY_KEY_UNKNOWN"},
	} {
		response := agentRequest(t, handler, http.MethodGet, "/api/v2/people"+tc.query, nil, "agent-token")
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"`+tc.code+`"`) {
			t.Fatalf("%s: %d %s, want %s", tc.query, response.Code, response.Body, tc.code)
		}
	}
	anonymous := dispatchRequest(t, handler, http.MethodGet, "/api/v2/people", nil, "")
	if anonymous.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous directory: %d %s", anonymous.Code, anonymous.Body)
	}
	if !strings.Contains(v1.Header().Get("Link"), "/api/v2/people") {
		t.Fatalf("directory successor: %s", v1.Header().Get("Link"))
	}
}
