package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// TestZZTesterATitleAtTheContractsLimitCreatesRenamesAndAnswersQ is the INFRA-7548 tester's
// throwaway probe, never merged: a title of 1,000 distinct ideographs of 3 bytes each (the cap,
// 3,000 bytes) creates, renames to another such title, issue_folds holds the renamed title's fold,
// and q= of three characters of the new title answers that issue on both /api/v2 routes while q=
// of three characters only the old title held answers none.
func TestZZTesterATitleAtTheContractsLimitCreatesRenamesAndAnswersQ(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createTestProject(t, handler, "LONG")
	first := distinctIdeographs(1)
	second := distinctIdeographs(2)
	key := createProjectIssue(t, handler, "LONG", first, "")
	renamed := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"title": second}, "alice")
	if renamed.Code != http.StatusOK {
		t.Fatalf("PATCH title of %d bytes: status=%d body=%.300s", len(second), renamed.Code, renamed.Body.String())
	}
	var title, folded string
	if err := database.Pool.QueryRow(t.Context(), `select i.title, f.title_folded from issues i join issue_folds f on f.key = i.key where i.key = $1`, key).Scan(&title, &folded); err != nil {
		t.Fatal(err)
	}
	if title != second || folded != second {
		t.Fatalf("stored title %d bytes, fold %d bytes: want the renamed title of %d bytes and the same fold", len(title), len(folded), len(second))
	}
	t.Logf("title %d bytes, %d runes; issue_folds holds a fold of %d bytes", len(title), len([]rune(title)), len(folded))
	pick := func(from, absent string) string {
		runes := []rune(from)
		for i := 0; i+3 <= len(runes); i++ {
			if s := string(runes[i : i+3]); !strings.Contains(absent, s) {
				return s
			}
		}
		t.Fatal("no three characters of one title are absent from the other")
		return ""
	}
	fresh, stale := pick(second, first), pick(first, second)
	send := func(target string) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	}
	for _, route := range []string{"/api/v2/issues?project=LONG&", "/api/v2/projects/LONG/issues?"} {
		items, total := fetchAllV2IssuePages(t, send, route+"q="+url.QueryEscape(fresh), 2)
		if total != 1 || len(items) != 1 || items[0].Key != key {
			t.Errorf("%sq=%q (the new title's): %d items, total %d, want %s alone", route, fresh, len(items), total, key)
		}
		items, total = fetchAllV2IssuePages(t, send, route+"q="+url.QueryEscape(stale), 2)
		if total != 0 || len(items) != 0 {
			t.Errorf("%sq=%q (the old title's alone): %d items, total %d, want none after the rename", route, stale, len(items), total)
		}
	}
}
