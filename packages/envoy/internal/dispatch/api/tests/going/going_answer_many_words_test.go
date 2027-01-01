//go:build testhooks

package going_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/going/goingtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestAQuestionOfManyWordsIsAnswered asks questions of 190, 250 and 400 different words of one
// comment. The run sends its whole question as one search, and the route takes 2,000 characters. The
// comment stands in one written piece of each index, with its blocks not compressed; one round of the
// four has a piece that the library reads in place, with one lock for each word.
//
// Control: the question of 190 words is answered in every round.
func TestAQuestionOfManyWordsIsAnswered(t *testing.T) {
	t.Parallel()
	replies := slices.Repeat([]goingtest.Reply{{
		Final: &goingtest.Final{Answer: "The pelicans arrive in spring: [ARZ-1](/issues/ARZ-1)."},
		Usage: json.RawMessage(`{"prompt_tokens":1200,"completion_tokens":40,"total_tokens":1240}`),
	}}, 24)
	answerer, _ := newGoingModelAnswerer(t, replies...)
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Answerer: answerer, Clock: clocktest.Held()})
	rig := testserver.GoingRoutesRig{Handler: handler, Server: testserver.DirectServer(deps), Database: database}
	issue, _ := testserver.SeedGoingProject(t, handler, "ARZ")
	var words []string
	for n := range 200 {
		words = append(words, fmt.Sprintf("%c%d", 'f'+n/10, n%10), fmt.Sprintf("%d%c", n%10, 'f'+n/10))
	}
	apitest.SearchComment(t, handler, issue, "alice", strings.Join(words, " "))
	for round := range 4 {
		apitest.SearchComment(t, handler, issue, "alice", fmt.Sprintf("zqx%02d", round))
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
			for _, count := range []int{190, 250, 400} {
				question := strings.Join(words[:count], " ")
				response := rig.Ask(t, "alice", map[string]any{"words": question, "project": "ARZ"})
				if response.Code != http.StatusCreated {
					t.Fatalf("ask %d words: status=%d body=%s", count, response.Code, response.Body.String())
				}
				frames := rig.AwaitTerminal(t, apitest.DecodeBody[apitest.AskedRun](t, response).ID)
				last := frames[len(frames)-1]
				if !strings.Contains(last, " "+contracts.GoingEventEnd+" ") {
					t.Errorf("round %d, one list %t: a question of %d words (%d characters) ends with %q, want an answer", round, one, count, len(question), last)
				}
			}
		}
	}
}
