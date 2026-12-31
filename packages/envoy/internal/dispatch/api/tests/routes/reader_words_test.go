//go:build testhooks

package routes_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func recordWords(t *testing.T, database *store.Store, person string, asked time.Time, words ...string) {
	t.Helper()
	for i, word := range words {
		if err := database.RecordDefineUse(context.Background(), database.Pool, store.DefineUse{
			DefinitionID: fmt.Sprintf("%s-%d", person, i), Person: person, Words: []string{word}, At: asked.Add(time.Duration(i) * time.Hour),
		}); err != nil {
			t.Fatalf("record %s's Define of %s: %v", person, word, err)
		}
	}
}

func wordsOf(answer core.PageForTest[store.ReaderWord]) []string {
	var listed []string
	for _, word := range answer.Items {
		listed = append(listed, word.Word)
	}
	return listed
}

func TestTheReaderWordsArePaged(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	recordWords(t, database, "alice", time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC), "store", "node", "lane")
	list := func(query string) core.PageForTest[store.ReaderWord] {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/words?reader=alice&"+query, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("alice's words ?%s: %d %s", query, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[core.PageForTest[store.ReaderWord]](t, response)
	}
	if first := list("limit=2"); !slices.Equal(wordsOf(first), []string{"lane", "node"}) || first.Total != 3 || first.Limit != 2 || first.Offset != 0 {
		t.Errorf("the first page = %v total %d limit %d offset %d, want lane and node of 3 at limit 2 offset 0", wordsOf(first), first.Total, first.Limit, first.Offset)
	}
	if second := list("limit=2&offset=2"); !slices.Equal(wordsOf(second), []string{"store"}) || second.Total != 3 || second.Offset != 2 {
		t.Errorf("the second page = %v total %d offset %d, want store of 3 at offset 2", wordsOf(second), second.Total, second.Offset)
	}
	if past := list("offset=3"); len(past.Items) != 0 || past.Total != 3 || past.Limit != core.DefaultListLimitForTest || past.Offset != 3 {
		t.Errorf("a page past the last = %+v, want no word, total 3, limit %d and offset 3", past, core.DefaultListLimitForTest)
	}
	for query, code := range map[string]string{"limit=0": "INVALID_LIMIT", "limit=201": "INVALID_LIMIT", "offset=-1": "INVALID_OFFSET"} {
		if response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/words?reader=alice&"+query, nil, "alice"); response.Code != http.StatusBadRequest ||
			!strings.Contains(response.Body.String(), code) {
			t.Errorf("?%s: %d %s, want 400 %s", query, response.Code, response.Body.String(), code)
		}
	}
}

func TestAPersonReadsTheirOwnWordsAloneAndAnAgentReadsAnyones(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	recordWords(t, database, "alice", time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC), "store")
	for _, version := range []string{"/api/v1", "/api/v2"} {
		target := version + "/words?reader=alice"
		if response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"); response.Code != http.StatusOK ||
			!slices.Equal(wordsOf(apitest.DecodeBody[core.PageForTest[store.ReaderWord]](t, response)), []string{"store"}) {
			t.Errorf("alice's read of her words at %s: %d %s, want store", version, response.Code, response.Body.String())
		}
		if response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "bob"); response.Code != http.StatusForbidden ||
			!strings.Contains(response.Body.String(), "READER_WORDS_FORBIDDEN") {
			t.Errorf("bob's read of alice's words at %s: %d %s, want 403 READER_WORDS_FORBIDDEN", version, response.Code, response.Body.String())
		}
		if response := apitest.AgentRequest(t, handler, http.MethodGet, target, nil, "agent-token"); response.Code != http.StatusOK ||
			!slices.Equal(wordsOf(apitest.DecodeBody[core.PageForTest[store.ReaderWord]](t, response)), []string{"store"}) {
			t.Errorf("an agent's read of alice's words at %s: %d %s, want store", version, response.Code, response.Body.String())
		}
		if response := apitest.DispatchRequest(t, handler, http.MethodGet, version+"/words", nil, "alice"); response.Code != http.StatusBadRequest ||
			!strings.Contains(response.Body.String(), "INVALID_QUERY") {
			t.Errorf("a read of no reader's words at %s: %d %s, want 400 INVALID_QUERY", version, response.Code, response.Body.String())
		}
	}
}
