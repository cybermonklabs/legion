//go:build testhooks

package going_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/going/goingtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

// TestAQuestionOfManyWordsIsAnswered asks questions of 190, 250 and 400 different words of one
// comment. The run sends its whole question as one search, and the route takes 2,000 characters.
//
// Control: in one of at most four rounds, which each add one word of five characters, the index of the
// comments refuses a read of 250 of the words (apitest.SearchIndexesThatRefuse).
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
	words := apitest.ManyWords(400)
	apitest.SearchComment(t, handler, issue, "alice", strings.Join(words, " "))
	refused := false
	for round := 0; round < 4 && !refused; round++ {
		apitest.SearchComment(t, handler, issue, "alice", fmt.Sprintf("zqx%02d", round))
		apitest.DrainSearchItems(t, t.Context(), database)
		refused = apitest.SearchIndexesThatRefuse(t, database, words[:250])["search_items_bm25_comment"]
		for _, one := range []bool{false, true} {
			served.Deps.SearchOneKeywordList = one
			for _, count := range []int{190, 250, 400} {
				response := rig.Ask(t, "alice", map[string]any{"words": strings.Join(words[:count], " "), "project": "ARZ"})
				if response.Code != http.StatusCreated {
					t.Fatalf("ask %d words: status=%d body=%s", count, response.Code, response.Body.String())
				}
				frames := rig.AwaitTerminal(t, apitest.DecodeBody[apitest.AskedRun](t, response).ID)
				if last := frames[len(frames)-1]; !strings.Contains(last, " "+contracts.GoingEventEnd+" ") {
					t.Errorf("round %d, one list %t: a question of %d words ends with %q, want an answer", round, one, count, last)
				}
			}
		}
	}
	if !refused {
		t.Error("the index of the comments refused 250 words in none of the rounds")
	}
}
