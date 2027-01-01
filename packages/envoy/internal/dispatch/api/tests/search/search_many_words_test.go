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
)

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
