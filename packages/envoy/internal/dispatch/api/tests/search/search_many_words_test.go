//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/rerank"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type manyWordsAnswer struct {
	Items []struct {
		ID string `json:"id"`
	} `json:"items"`
	Total    int            `json:"total"`
	Degraded string         `json:"degraded"`
	Query    map[string]any `json:"query"`
}

func (a manyWordsAnswer) ids() (ids []string) {
	for _, item := range a.Items {
		ids = append(ids, item.ID)
	}
	return ids
}

func askManyWords(t *testing.T, handler http.Handler, what, q, rest, login string) manyWordsAnswer {
	t.Helper()
	response := apitest.ServeSearch(handler, apitest.SearchAs("/api/v2/search-results?q="+url.QueryEscape(q)+rest, login, ""))
	if response.Code != http.StatusOK {
		t.Errorf("%s answers %d %s, want 200", what, response.Code, response.Body)
		return manyWordsAnswer{}
	}
	return apitest.DecodeBody[manyWordsAnswer](t, response)
}

// TestNoSearchFailsForTheNumberOfItsWords sends searches of 250 and more words, as plain words, by one
// author, with a phrase, with an excluded word, as excluded words and inside paths, with each of the
// two keyword lists. The server counts an author's matches before it reads them by their author. More
// items meet each other condition but one than searchBM25ConditionCutoff, so the read walks the index
// in its order and tests the condition on each row.
//
// Control: each of the indexes that these searches read refuses a read of 250 of the words in one of
// the four rounds. Each round makes the words of each index longer by an odd number of characters, of
// its two new words and of the number in the new issue's key (apitest.SearchIndexesThatRefuse).
func TestNoSearchFailsForTheNumberOfItsWords(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	host := apitest.CreateInteractionIssue(t, handler, "HOME", "Host thread", "").Key
	words := apitest.ManyWords(320)
	apitest.SeedExec(t, database, "comments of every word, and of none", `insert into comments (issue_key, author, body)
		select $1, '{"kind":"user","id":"alice"}', body from unnest($2::text[]) body, generate_series(1, 110)`, host, []string{strings.Join(words, " "), "harbour"})
	apitest.SearchComment(t, handler, host, "alice", "lone lantern "+strings.Join(words[2:], " "))
	named := func(names []string) {
		apitest.SeedExec(t, database, "issues of these titles", `insert into issues (key, project_key, number, title, created_by, rank)
			select 'HOME-' || n, 'HOME', n, name, '{"kind":"user","id":"alice"}', 'L' || n
			  from (select name, 1000 + (select count(*) from issues) + at as n from unnest($1::text[]) with ordinality named(name, at)) numbered`, names)
		apitest.SeedExec(t, database, "documents of these names", `with made as (
			insert into artifacts (project_key, slug, name, kind, created_by)
			select 'HOME', replace(name, ' ', '-'), name, 'doc', '{"kind":"user","id":"alice"}' from unnest($1::text[]) name returning id)
			insert into artifact_versions (artifact_id, number, markdown, authors) select id, 1, 'x', '[]' from made`, names)
	}
	var names, paths []string
	for group := range slices.Chunk(words, 40) {
		names = append(names, strings.Join(group, " "))
	}
	named(names)
	for path := range slices.Chunk(words[:250], 5) {
		paths = append(paths, strings.Join(path, "/"))
	}
	refused := map[string]bool{}
	for round := range 4 {
		apitest.SearchComment(t, handler, host, "alice", fmt.Sprintf("zqx%02d", round))
		named([]string{fmt.Sprintf("zqy%02d", round)})
		apitest.DrainSearchItems(t, t.Context(), database)
		refuse := apitest.SearchIndexesThatRefuse(t, database, words[:250])
		maps.Copy(refused, refuse)
		if len(refuse) == 0 {
			continue
		}
		for _, one := range []bool{false, true} {
			served.Deps.SearchOneKeywordList = one
			for _, search := range []struct {
				name, q, rest  string
				total, leftOut int
			}{
				{"320 words", strings.Join(words, " "), "", 110, 170},
				{"320 words of one project", strings.Join(words, " "), "&project=HOME", 110, 170},
				{"320 words by one author", strings.Join(words, " "), "&author=alice", 110, 170},
				{"320 words with a phrase", `"` + words[0] + " " + words[1] + `" ` + strings.Join(words[2:], " "), "", 110, 170},
				{"320 words with a phrase of one item", `"lone lantern" ` + strings.Join(words[2:], " "), "", 1, 170},
				{"250 words without another", strings.Join(words[:250], " ") + " -harbour", "", 110, 100},
				{"one word without 240 others", "harbour -" + strings.Join(words[:240], " -"), "", 110, 0},
				{"250 words in 50 paths", strings.Join(paths, " "), "", 0, 0},
			} {
				what := fmt.Sprintf("round %d, one list %t, %s", round, one, search.name)
				answer := askManyWords(t, handler, what, search.q, search.rest, "alice")
				leftOut, _ := answer.Query["words_left_out"].(float64)
				if answer.Total < search.total || int(leftOut) != search.leftOut || (len(answer.Items) == 0) != (search.total == 0) || answer.Query["broadened"] != false {
					t.Errorf("%s: %d items of %d, %v words left out, broadened %v, want at least %d and %d, and its conditions kept", what, len(answer.Items), answer.Total, leftOut, answer.Query["broadened"], search.total, search.leftOut)
				}
			}
		}
	}
	for _, index := range []string{"search_items_bm25", "search_items_bm25_comment", "search_items_name_bm25", "search_items_name_bm25_issue", "search_items_name_bm25_document"} {
		if !refused[index] {
			t.Errorf("%s refused 250 words in none of the rounds, so no search above met it in the state that refuses them", index)
		}
	}
}

type recordedQuerier struct {
	*store.Pool
	sent []string
}

func (r *recordedQuerier) QueryRow(ctx context.Context, sql string, arguments ...any) pgx.Row {
	r.sent = append(r.sent, sql)
	return r.Pool.QueryRow(ctx, sql, arguments...)
}

// TestASearchIsRankedByAtMost150OfItsWords reads the words that the keyword half ranks by out of
// searches of 150 different words and more, and counts them as an index does. A search of no more
// than 150 bytes, which cannot hold more words, is read by the one statement of before.
func TestASearchIsRankedByAtMost150OfItsWords(t *testing.T) {
	t.Parallel()
	_, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	var letters []string
	for _, a := range "bcdfghjk" {
		for _, b := range "mnpqrtvwxz" {
			for _, c := range "bcd" {
				letters = append(letters, string([]rune{a, b, c}))
			}
		}
	}
	joined := func(parts ...[]string) string { return strings.Join(slices.Concat(parts...), " ") }
	each := func(words []string, form string) (changed []string) {
		for _, word := range words {
			changed = append(changed, fmt.Sprintf(form, word))
		}
		return changed
	}
	digits := apitest.ManyWords(200)
	var compounds []string
	for pair := range slices.Chunk(digits[:120], 2) {
		compounds = append(compounds, strings.Join(pair, "-"))
	}
	for _, c := range []struct {
		name, q, ranked string
		leftOut         int
	}{
		{"150 words", joined(digits[:150]), joined(digits[:150]), 0},
		{"150 words, each of them twice", joined(digits[:150], digits[:150]), joined(digits[:150], digits[:150]), 0},
		{"150 words, and words that no index holds", joined(digits[:150], []string{"the", "of", "and"}), joined(digits[:150], []string{"the", "of", "and"}), 0},
		{"151 words of one length", joined(digits[:151]), joined(digits[:150]), 1},
		{"a word that is written again", joined(digits[:151], digits[:1]), joined(digits[:150], digits[:1]), 1},
		{"20 words with a digit behind 140 longer ones", joined(each(letters[:140], "%sq"), digits[:20]), joined(each(letters[:130], "%sq"), digits[:20]), 10},
		{"100 longer words behind 100 words", joined(letters[:100], each(letters[100:200], "%sqz")), joined(letters[:50], each(letters[100:200], "%sqz")), 50},
		{"60 words with a hyphen", joined(compounds), joined(compounds[:50]), 30},
		{"149 words, and a word with a hyphen", joined(each(digits[:149], "%sq7q"), []string{"y8-y9"}), joined(each(digits[:149], "%sq7q"), []string{"y8"}), 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			engine, err := searchkit.ReadSearchEngineForTest(t.Context(), database.Pool, c.q)
			if err != nil {
				t.Fatal(err)
			}
			ranked, leftOut := searchkit.SearchEngineRankedForTest(&engine), searchkit.SearchEngineLeftOutForTest(&engine)
			if ranked != c.ranked || leftOut != c.leftOut {
				t.Errorf("the search is ranked by %q and leaves out %d, want %q and %d", ranked, leftOut, c.ranked, c.leftOut)
			}
			var used, strange, all int
			if err := database.Pool.QueryRow(t.Context(), `select cardinality(used), cardinality(array(select unnest(used) except select unnest(every_word))), cardinality(every_word)
				from (select tsvector_to_array(to_tsvector('english', $1)) as used, tsvector_to_array(to_tsvector('english', $2)) as every_word) counted`, ranked, c.q).Scan(&used, &strange, &all); err != nil {
				t.Fatal(err)
			}
			if used != min(all, searchkit.SearchRankedWordsMax) || used+leftOut != all || strange != 0 {
				t.Errorf("an index reads %d words in it, %d of them not in the search, which holds %d; the search says it left out %d", used, strange, all, leftOut)
			}
		})
	}
	t.Run("statements", func(t *testing.T) {
		for _, c := range []struct{ words, statements int }{{50, 1}, {51, 2}} {
			querier := &recordedQuerier{Pool: database.Pool}
			if _, err := searchkit.ReadSearchEngineForTest(t.Context(), querier, joined(digits[:c.words])); err != nil {
				t.Fatal(err)
			}
			if len(querier.sent) != c.statements || querier.sent[0] != searchkit.SearchEngineReadingForTest {
				t.Errorf("a search of %d bytes sends %q, want %d statements, the first of them the one of before", len(joined(digits[:c.words])), querier.sent, c.statements)
			}
		}
	})
	t.Run("conditions", func(t *testing.T) {
		engine, err := searchkit.ReadSearchEngineForTest(t.Context(), database.Pool, joined(digits[2:])+` "`+joined(digits[:2])+`" -harbour`)
		if err != nil {
			t.Fatal(err)
		}
		ranked, conditions := strings.Fields(searchkit.SearchEngineRankedForTest(&engine)), searchkit.SearchEngineConditionsForTest(&engine)
		if len(ranked) != searchkit.SearchRankedWordsMax || slices.Contains(ranked, digits[0]) || slices.Contains(ranked, "harbour") {
			t.Errorf("the search is ranked by the %d words %q, want 150, none of them the last ones or the excluded one", len(ranked), ranked)
		}
		for _, word := range digits[2:] {
			if !strings.Contains(conditions, "'"+word+"'") {
				t.Errorf("the conditions hold no %q", word)
			}
		}
		if phrase := fmt.Sprintf("'%s' <-> '%s'", digits[0], digits[1]); !strings.Contains(conditions, phrase) || !strings.Contains(conditions, "!'harbour'") {
			t.Errorf("the conditions %s hold not both %s and the excluded word", conditions, phrase)
		}
	})
}

// TestAnAnswerSaysHowManyWordsItsKeywordHalfLeftOut searches for 151 words, the last of which a
// second comment alone holds. The answer does not find that comment by its words, counts it on no
// page and names the one word, and it is not degraded. Rows that the reader may not read change none of
// that. The embedder refuses the whole text of the search alone, so an answer marked for it shows that
// the meaning half asked with every word.
//
// Control: a search of the first 150 words names none.
func TestAnAnswerSaysHowManyWordsItsKeywordHalfLeftOut(t *testing.T) {
	t.Parallel()
	words := apitest.ManyWords(151)
	all := strings.Join(words, " ")
	embedder := apitest.RefusingQueryEmbedder{FakeEmbedder: &apitest.FakeEmbedder{}, Refused: all}
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Embedder: embedder})
	home := apitest.CreateInteractionIssue(t, handler, "HOME", "Host thread", "").Key
	found := []string{apitest.SearchComment(t, handler, home, "alice", words[0]), apitest.SearchComment(t, handler, home, "alice", words[149])}
	last := apitest.SearchComment(t, handler, home, "alice", words[150])
	testserver.SeedMember(t, database, deps, settingRestrictedReader, "restricted", "HOME")
	apitest.DrainSearchItems(t, t.Context(), database)
	check := func(stage string) {
		for _, one := range []bool{false, true} {
			served.Deps.SearchOneKeywordList, served.Deps.SearchOneListRestricted = one, one
			what := fmt.Sprintf("%s, one list %t: ", stage, one)
			whole := askManyWords(t, handler, what+"151 words", all, "&keywords_only=true", settingRestrictedReader)
			if ids := whole.ids(); whole.Total != 2 || whole.Query["words_left_out"] != 1.0 || whole.Degraded != "" || slices.Contains(ids, last) || !slices.Equal(slices.Sorted(slices.Values(ids)), slices.Sorted(slices.Values(found))) {
				t.Errorf("%s151 words answer %+v, want the comments %v, a total of 2 and one word left out", what, whole, found)
			}
			var paged []string
			for offset := range 2 {
				page := askManyWords(t, handler, what+"a page", all, fmt.Sprintf("&keywords_only=true&limit=1&offset=%d", offset), settingRestrictedReader)
				if page.Total != 2 || page.Query["words_left_out"] != 1.0 {
					t.Errorf("%sthe page at %d answers %+v, want a total of 2 and one word left out", what, offset, page)
				}
				paged = append(paged, page.ids()...)
			}
			if !slices.Equal(paged, whole.ids()) {
				t.Errorf("%sthe pages list %v, the whole answer %v", what, paged, whole.ids())
			}
			if control := askManyWords(t, handler, what+"150 words", strings.Join(words[:150], " "), "&keywords_only=true", settingRestrictedReader); control.Total != 2 || control.Query["words_left_out"] != nil {
				t.Errorf("%s150 words answer %+v, want a total of 2 and no word left out", what, control)
			}
			if meaning := askManyWords(t, handler, what+"151 words by meaning too", all, "", settingRestrictedReader); meaning.Degraded != "embedder_unavailable" || meaning.Query["words_left_out"] != 1.0 {
				t.Errorf("%s151 words by meaning too answer %+v, want the embedder to refuse the whole text", what, meaning)
			}
		}
	}
	check("before the hidden rows")
	vault := apitest.CreateInteractionIssue(t, handler, "VAULT", "Hidden thread", "").Key
	for range 3 {
		apitest.SearchComment(t, handler, vault, "alice", strings.Join(words[:150], " "))
	}
	testserver.MakeProjectPrivate(t, database, deps, "VAULT")
	apitest.DrainSearchItems(t, t.Context(), database)
	check("beside the hidden rows")
}

// TestASearchOfManyIssueKeysLeavesWordsOut searches for 158 issue keys and nothing else on a server
// with a reranker, which reads the words of such a search by a statement of its own and then asks no
// reranker.
func TestASearchOfManyIssueKeysLeavesWordsOut(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Embedder: &apitest.FakeEmbedder{}})
	apitest.CreateInteractionIssue(t, handler, "HM", "Host thread", "")
	apitest.DrainSearchItems(t, t.Context(), database)
	calls := 0
	served.Deps.SearchReranking = core.SearchReranking{EverySearch: true, Timeout: time.Minute, Client: rerankForTest(func(ctx context.Context, q string, inputs []rerank.Input) ([]int, error) {
		calls++
		return reverseRerank(ctx, q, inputs)
	})}
	var keys []string
	for n := range 158 {
		keys = append(keys, fmt.Sprintf("HM-%d", n+1))
	}
	answer := askManyWords(t, handler, "158 issue keys", strings.Join(keys, " "), "", "alice")
	if len(answer.Items) != 1 || answer.Query["words_left_out"] != 9.0 || calls != 0 {
		t.Errorf("158 issue keys answer %+v after %d calls of the reranker, want the one issue, 9 words left out and no call", answer, calls)
	}
}

// TestACreateOfManyWordsHasBothOfItsChecks creates an issue whose spec holds 300 of the words that one
// comment holds. The check for a near copy and the search for related items take their words from it.
//
// Control: on each server an index that the words stand in refuses a read of 250 of them right before
// the create, or the next server holds one more word.
func TestACreateOfManyWordsHasBothOfItsChecks(t *testing.T) {
	t.Parallel()
	words := apitest.ManyWords(400)
	met := make([]map[string]bool, 4)
	for more := range met {
		handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
		issue := apitest.CreateInteractionIssue(t, handler, "HOME", "Host thread", "")
		apitest.SearchComment(t, handler, issue.Key, "alice", strings.Join(words, " "))
		for n := range more {
			apitest.SearchComment(t, handler, issue.Key, "alice", fmt.Sprintf("zqx%02d", n))
		}
		apitest.DrainSearchItems(t, t.Context(), database)
		met[more] = apitest.SearchIndexesThatRefuse(t, database, words[:250])
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues", map[string]any{
			"project": "HOME", "title": "Lighthouse keeper roster", "spec": strings.Join(words[:300], " "),
		}, "alice")
		testserver.RequireAnsweredCreate(t, response)
		if suggestions := testserver.CreatedSuggestions(t, response); suggestions.Missing != "" || len(suggestions.Related) == 0 {
			t.Errorf("server %d: the create names the related items %v, missing %q, want the comment's issue", more, suggestions.Related, suggestions.Missing)
		}
	}
	for _, index := range []string{"search_items_bm25", "search_items_bm25_comment"} {
		if !slices.ContainsFunc(met, func(refuse map[string]bool) bool { return refuse[index] }) {
			t.Errorf("%s refused 250 words on none of the servers, so no create met it in that state", index)
		}
	}
}
