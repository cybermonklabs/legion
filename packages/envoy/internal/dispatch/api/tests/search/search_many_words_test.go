//go:build testhooks

package search_test

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// writeWordsAsOnePiece writes the words of the wide index and of the comments' index out as one piece
// each, with their blocks not compressed.
func writeWordsAsOnePiece(t *testing.T, database *store.Store) {
	t.Helper()
	for _, index := range []string{"search_items_bm25", "search_items_bm25_comment"} {
		for _, statement := range []string{`select bm25_spill_index($1::text)`, `select bm25_force_merge($1::text)`} {
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(t.Context(), `set local pg_textsearch.compress_segments = off`); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(t.Context(), statement, index); err != nil {
				t.Fatalf("%s of %s: %v", statement, index, err)
			}
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// TestASearchOfManyWordsOfOneItemIsAnswered sends the 200 different words of one comment as a search
// of 599 characters, where the API accepts 1,000. The comment stands in one written piece of each
// index, with its blocks not compressed, as every server of pg_textsearch below 1.6.0 must write them.
//
// The library reads a block in place, and holds one lock for each word of the search that the piece
// holds, only where the lengths of the piece's words add up to a multiple of four. So each of four
// rounds adds one comment with one new word of five characters, and one round of the four has such a
// piece.
//
// Control: the first 190 of the words are answered in every round.
func TestASearchOfManyWordsOfOneItemIsAnswered(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "HOME", "Host thread", "")
	var words []string
	for n := range 200 {
		words = append(words, fmt.Sprintf("%c%d", 'f'+n/10, n%10))
	}
	apitest.SearchComment(t, handler, issue.Key, "alice", strings.Join(words, " "))
	for round := range 4 {
		apitest.SearchComment(t, handler, issue.Key, "alice", fmt.Sprintf("zqx%02d", round))
		apitest.DrainSearchItems(t, t.Context(), database)
		writeWordsAsOnePiece(t, database)
		for _, one := range []bool{false, true} {
			served.Deps.SearchOneKeywordList = one
			for _, count := range []int{190, 200} {
				response := apitest.ServeSearch(handler, apitest.SearchAs("/api/v2/search-results?q="+url.QueryEscape(strings.Join(words[:count], " ")), "alice", ""))
				if response.Code != http.StatusOK {
					t.Errorf("round %d, one list %t: a search of %d words answers %d %s, want 200", round, one, count, response.Code, response.Body)
					continue
				}
				if found := len(apitest.DecodeBody[struct {
					Items []any `json:"items"`
				}](t, response).Items); found != 1 {
					t.Errorf("round %d, one list %t: a search of %d words finds %d items, want the one comment", round, one, count, found)
				}
			}
		}
	}
}

// TestACreateOfManyWordsHasBothOfItsChecks creates an issue whose spec holds 300 of the words that one
// comment holds, where the indexes stand as in TestASearchOfManyWordsOfOneItemIsAnswered. The check
// for a near copy and the search for related items take their words from that spec.
//
// Control: on one of the four servers, a search of 250 of the words fails right before the create and
// right after it, so the create met the same indexes.
func TestACreateOfManyWordsHasBothOfItsChecks(t *testing.T) {
	t.Parallel()
	var words []string
	for n := range 200 {
		words = append(words, fmt.Sprintf("%c%d", 'f'+n/10, n%10), fmt.Sprintf("%d%c", n%10, 'f'+n/10))
	}
	met := make([]bool, 4)
	t.Run("servers", func(t *testing.T) {
		for more := range met {
			t.Run(fmt.Sprint(more), func(t *testing.T) {
				t.Parallel()
				handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
				issue := apitest.CreateInteractionIssue(t, handler, "HOME", "Host thread", "")
				apitest.SearchComment(t, handler, issue.Key, "alice", strings.Join(words, " "))
				for n := range more {
					apitest.SearchComment(t, handler, issue.Key, "alice", fmt.Sprintf("zqx%02d", n))
				}
				apitest.DrainSearchItems(t, t.Context(), database)
				writeWordsAsOnePiece(t, database)
				fails := func(project string) bool {
					response := apitest.ServeSearch(handler, apitest.SearchAs("/api/v2/search-results?q="+url.QueryEscape(strings.Join(words[:250], " "))+project, "alice", ""))
					return response.Code == http.StatusInternalServerError
				}
				before := []bool{fails(""), fails("&project=HOME")}
				response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues", map[string]any{
					"project": "HOME", "title": "Lighthouse keeper roster", "spec": strings.Join(words[:300], " "),
				}, "alice")
				after := []bool{fails(""), fails("&project=HOME")}
				testserver.RequireAnsweredCreate(t, response)
				suggestions := testserver.CreatedSuggestions(t, response)
				if suggestions.Missing != "" {
					t.Errorf("the create's related items are missing: %q", suggestions.Missing)
				}
				t.Logf("server %d: a search fails before the create %v, after it %v; the create answers %d, outcome %q, near copy check %q, missing %q, %d related",
					more, before, after, response.Code, suggestions.Outcome, suggestions.NearCopyCheck, suggestions.Missing, len(suggestions.Related))
				met[more] = (before[0] && after[0]) || (before[1] && after[1])
			})
		}
	})
	if !met[0] && !met[1] && !met[2] && !met[3] {
		t.Errorf("no search of 250 words failed on any of the four servers, so the creates met no index that refuses one")
	}
}
