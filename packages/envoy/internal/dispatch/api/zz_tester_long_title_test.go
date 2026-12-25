package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// TestZZTesterATitleAtTheContractsLimitCreatesRenamesAndAnswersQ is the INFRA-7548 tester's
// throwaway probe, never merged: a title of 1,000 characters of 4 bytes each creates, renames to
// another such title, and q= of one of its characters answers that issue on both /api/v2 routes,
// with issue_folds holding the renamed title's fold.
func TestZZTesterATitleAtTheContractsLimitCreatesRenamesAndAnswersQ(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createTestProject(t, handler, "LONG")
	first := strings.Repeat("\U0001D11E", 1000)
	second := strings.Repeat("\U0001F384", 999) + "Z"
	key := createProjectIssue(t, handler, "LONG", first, "")
	renamed := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"title": second}, "alice")
	if renamed.Code != http.StatusOK {
		t.Fatalf("PATCH title of %d bytes: status=%d body=%.300s", len(second), renamed.Code, renamed.Body.String())
	}
	var title, folded string
	if err := database.Pool.QueryRow(t.Context(), `select i.title, f.title_folded from issues i join issue_folds f on f.key = i.key where i.key = $1`, key).Scan(&title, &folded); err != nil {
		t.Fatal(err)
	}
	if title != second || folded != strings.ToLower(second) {
		t.Fatalf("stored title %d bytes, fold %d bytes: want the renamed title and its fold", len(title), len(folded))
	}
	send := func(target string) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	}
	for _, route := range []string{"/api/v2/issues?project=LONG&", "/api/v2/projects/LONG/issues?"} {
		for _, q := range []string{"\U0001F384", "z"} {
			items, total := fetchAllV2IssuePages(t, send, route+"q="+url.QueryEscape(q), 2)
			if total != 1 || len(items) != 1 || items[0].Key != key {
				t.Errorf("%sq=%q: %d items, total %d, want %s alone", route, q, len(items), total, key)
			}
		}
		items, total := fetchAllV2IssuePages(t, send, route+"q="+url.QueryEscape("\U0001D11E"), 2)
		if total != 0 || len(items) != 0 {
			t.Errorf("%sq=the old title's character: %d items, total %d, want none after the rename", route, len(items), total)
		}
	}
}
