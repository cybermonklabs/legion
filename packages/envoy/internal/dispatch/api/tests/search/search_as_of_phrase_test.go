//go:build testhooks

package search_test

import (
	"cmp"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"text/tabwriter"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

type phraseCase struct {
	name, id   string
	atCut, now bool
}

func requirePhraseHits(t *testing.T, w *searchAtCutWorld, q string, cut *asof.Cut, cases []phraseCase) {
	t.Helper()
	whole := apitest.Keywords(q)
	whole.Set("author", "alice")
	for _, form := range []struct {
		name  string
		query url.Values
	}{{"ranking first", apitest.Keywords(q)}, {"reading whole", whole}} {
		var answer searchAnswer
		when := "the present"
		if cut != nil {
			answer, when = w.searchAt(t, form.query, *cut), "the cut"
		} else {
			answer = searchAnswer{SearchResponse: w.searchNow(t, form.query)}
		}
		for _, item := range cases {
			want := item.now
			if cut != nil {
				want = item.atCut
			}
			if found := answer.hit("comment", item.id) != nil; found != want {
				t.Errorf("the search %s for %s at %s finds %s (comment %s): %t, want %t", form.name, q, when, item.name, item.id, found, want)
			}
		}
	}
}

func TestAPhraseSearchAtACutFindsOnlyTheVersionsThenThatHoldThePhrase(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "PHRASEF", "Mend the harbour nets", "The net mender's list.")
	held := w.Comment(t, "The copper lantern whistle hangs by the door.")
	apart := w.Comment(t, "The whistle by the copper door and the lantern.")
	replaced := w.Comment(t, "A copper lantern whistle in the shed.")
	w.Edit(t, "/api/v1/comments/"+replaced, "A lantern in the shed, and a copper whistle by it.")
	later := w.Comment(t, "The lantern and the copper whistle are in the loft.")
	cut := w.Cut(t)
	apitest.AwaitDatabasePast(t, w.database, cut.Time())
	w.Edit(t, "/api/v1/comments/"+later, "The copper lantern whistle is in the loft.")
	added := w.Comment(t, "Another copper lantern whistle arrives.")
	w.Settle(t)

	const phrase = `"copper lantern whistle"`
	cases := []phraseCase{
		{"the comment that holds the phrase at the cut", held, true, true},
		{"the comment that holds the phrase's words apart at the cut", apart, false, false},
		{"the comment whose version holding the phrase was replaced before the cut", replaced, false, false},
		{"the comment that took the phrase after the cut", later, false, true},
		{"the comment written with the phrase after the cut", added, false, true},
	}
	requirePhraseHits(t, w, phrase, nil, cases)
	w.Fill(t, cut)
	requirePhraseHits(t, w, phrase, &cut, cases)
}

func TestANegatedWordAtACutLeavesOutTheVersionsThenThatHoldIt(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "PHRASEN", "Mend the quay steps", "The mason's list.")
	both := w.Comment(t, "The lantern by the harbor wall.")
	alone := w.Comment(t, "The lantern on the hill.")
	gained := w.Comment(t, "The lantern in the barn.")
	dropped := w.Comment(t, "The lantern near the harbor.")
	cut := w.Cut(t)
	apitest.AwaitDatabasePast(t, w.database, cut.Time())
	w.Edit(t, "/api/v1/comments/"+gained, "The lantern in the barn by the harbor.")
	w.Edit(t, "/api/v1/comments/"+dropped, "The lantern near the barn.")
	w.Settle(t)

	const query = "lantern -harbor"
	cases := []phraseCase{
		{"the comment that holds both words at the cut", both, false, false},
		{"the comment that holds the word alone at the cut", alone, true, true},
		{"the comment that took the negated word after the cut", gained, true, false},
		{"the comment that dropped the negated word after the cut", dropped, false, true},
	}
	requirePhraseHits(t, w, query, nil, cases)
	w.Fill(t, cut)
	requirePhraseHits(t, w, query, &cut, cases)
}

func TestAQueryWithNoIndexablePartAtACutFindsTheVersionsThenWithoutTheWord(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "PHRASET", "Mend the slipway", "The shipwright's list.")
	without := w.Comment(t, "The quay at dawn.")
	with := w.Comment(t, "The harbor at dusk.")
	lost := w.Comment(t, "The harbor at noon.")
	gained := w.Comment(t, "The dunes at noon.")
	cut := w.Cut(t)
	apitest.AwaitDatabasePast(t, w.database, cut.Time())
	w.Edit(t, "/api/v1/comments/"+lost, "The quay at noon.")
	w.Edit(t, "/api/v1/comments/"+gained, "The harbor dunes at noon.")
	w.Settle(t)

	const query = "-harbor"
	cases := []phraseCase{
		{"the comment that lacks the word at the cut", without, true, true},
		{"the comment that holds the word at the cut", with, false, false},
		{"the comment that dropped the word after the cut", lost, false, true},
		{"the comment that took the word after the cut", gained, true, false},
	}
	requirePhraseHits(t, w, query, nil, cases)
	w.Fill(t, cut)
	requirePhraseHits(t, w, query, &cut, cases)
}

type wordPairsCase struct {
	name, q string
	paired  bool
}

var wordPairsCases = []wordPairsCase{
	{"a phrase", `"copper lantern whistle"`, true},
	{"two phrases", `"copper lantern" "quay steps"`, true},
	{"a phrase and a word", `"copper lantern" harbor`, true},
	{"phrases with OR", `"lantern whistle" OR "quay steps"`, true},
	{"a phrase OR a word", `"copper lantern" OR harbor`, true},
	{"a phrase without another", `"copper lantern" -"quay steps"`, true},
	{"only an excluded phrase", `-"copper lantern"`, false},
	{"a phrase OR an excluded one", `"quay steps" OR -"copper lantern"`, false},
	{"a small word left out", `"lantern of whistle"`, false},
	{"a word with a hyphen", `north-west`, true},
	{"one word twice in a row", `"knock knock"`, true},
	{"a word at more than 255 places", `"landing ferry"`, true},
	{"a place above 16,383", `"anchor buoy"`, true},
	{"from an issue's title into its spec", `"rusty hinge squeaks"`, true},
	{"in a replaced version of an issue", `"gilded compass"`, true},
}

type wordPairsSearch struct {
	target string
	cut    asof.Cut
}

func (w *searchAtCutWorld) answersOf(t *testing.T, searches map[string]wordPairsSearch) map[string]map[string]any {
	t.Helper()
	const atOnce = 2
	names := slices.Sorted(maps.Keys(searches))
	responses := make([]*httptest.ResponseRecorder, len(names))
	var searching sync.WaitGroup
	for first := range atOnce {
		searching.Go(func() {
			for index := first; index < len(names); index += atOnce {
				responses[index] = apitest.DispatchRequest(t, w.handler, http.MethodGet, searches[names[index]].target, nil, "alice")
			}
		})
	}
	searching.Wait()
	answers := map[string]map[string]any{}
	for index, name := range names {
		answer := answerAtCut(t, searches[name].target, searches[name].cut, responses[index]).raw
		delete(answer, "took_ms")
		delete(answer, "search_id")
		answers[name] = answer
	}
	return answers
}

func answersThatDiffer(answers, want map[string]map[string]any) []string {
	var differ []string
	for _, name := range slices.Sorted(maps.Keys(answers)) {
		if !reflect.DeepEqual(answers[name], want[name]) {
			differ = append(differ, name)
		}
	}
	return differ
}

// TestASearchAtACutAnswersTheSameByTheWordPairs: an answer that the word pairs lose shows no error.
//
// The index of the word pairs brings only texts that can hold the phrase. So each search is compared with the same one
// after the index is dropped. Three changed functions show that the comparison finds a lost answer, and which searches
// ask the pairs at all.
func TestASearchAtACutAnswersTheSameByTheWordPairs(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "PAIRS", "Mend the rusty hinge", "Squeaks by night.\n\nThe gilded compass turns north.\n")
	elsewhere := apitest.CreateInteractionIssue(t, w.handler, "PAIRSB", "Polish the copper lantern", "Whistle on the quay steps.\n").Key
	apitest.AsOfWrite(t, w.handler, http.MethodPost, "/api/v1/issues/"+elsewhere+"/comments",
		map[string]any{"body": "The copper lantern whistle of the other harbor."}, "alice")
	const shifts = 10
	var shifted []string
	for before := range shifts {
		shifted = append(shifted, w.Comment(t, strings.Repeat("drift ", before)+"copper lantern whistle"))
	}
	for _, body := range []string{
		"The whistle, the lantern and then copper.",
		"Quay steps hold a copper lantern.",
		"A copper lantern by the harbor.",
		"The harbor has quay steps.",
		"A lantern of whistle wood, and no lantern whistle.",
		"The north-west gate.",
		"The west gate, north of here.",
		"Knock knock at the door.",
		"Knock at the door, then knock.",
		"Listen, the rusty hinge squeaks.",
		"Bring a gilded compass.",
		"landing " + strings.Repeat("ferry ", 300) + "landing",
	} {
		w.Comment(t, body)
	}
	const lastPlace = 16383
	half := strings.Repeat("zz ", lastPlace/2-1)
	long := w.Comment(t, half+"\n\n"+half+"zz anchor beacon buoy")
	moved := w.MovedPost(t, "A copper lantern whistle on the quay steps.")
	apitest.CreateSearchAsk(t, w.handler, w.issue, "Should the copper lantern whistle go?", "Yes", "No")

	var cuts []asof.Cut
	cut := func() {
		t.Helper()
		cuts = append(cuts, w.Cut(t))
		apitest.AwaitDatabasePast(t, w.database, cuts[len(cuts)-1].Time())
	}
	cut()
	w.Edit(t, "/api/v1/comments/"+shifted[0], "The lantern, the whistle and the copper.")
	w.Edit(t, "/api/v1/messages/"+moved, "The quay steps and a copper whistle.")
	testserver.EditSpec(t, w.handler, w.issue, []map[string]any{{"op": "replace", "find": "gilded compass", "with": "wooden sextant"}})
	cut()
	w.Edit(t, "/api/v1/comments/"+shifted[0], "Quay steps, and a copper lantern whistle.")
	apitest.AsOfWrite(t, w.handler, http.MethodPatch, "/api/v1/issues/"+w.issue, map[string]any{"title": "Mend the hinge"}, "alice")
	cut()
	w.Comment(t, "Another copper lantern whistle.")
	testserver.EditSpec(t, w.handler, w.issue, []map[string]any{{"op": "replace", "find": "wooden sextant", "with": "gilded compass"}})
	cut()
	w.Fill(t, cuts[len(cuts)-1])
	for {
		if made, err := w.database.FillVersionWords(t.Context()); err != nil {
			t.Fatalf("make the words of a spec's version, without which no replaced version loses the places: %v", err)
		} else if made.ID == "" {
			break
		}
	}
	if _, err := textversions.SweepToEnd(t.Context(), w.database); err != nil {
		t.Fatalf("take the places of the specs' words out of the replaced versions: %v", err)
	}
	var narrowed, pastLast bool
	if err := w.database.Pool.QueryRow(t.Context(), `select
		exists (select from public.search_text_versions v where v.kind = 'issue' and v.id = $1
		          and v.search @@ 'gild & compass' and not v.search @@ 'gild <-> compass'),
		(select string_agg(word.positions::text, ' ' order by word.lexeme) = '{16382} {16383} {16383}'
		   from public.search_text_versions v cross join unnest(v.search) word
		  where v.kind = 'comment' and v.id = $2 and word.lexeme in ('anchor', 'beacon', 'buoy'))`, w.issue, long).Scan(&narrowed, &pastLast); err != nil {
		t.Fatal(err)
	}
	if !narrowed || !pastLast {
		t.Fatalf("a replaced version of %s lost the places of its spec's words: %t; the last words of %s stand from place 16,382 on: %t; want both",
			w.issue, narrowed, long, pastLast)
	}

	search := func(query url.Values, at int) wordPairsSearch {
		return wordPairsSearch{testserver.WithAsOf(t, "/api/v1/search/results?"+query.Encode(), cuts[at]), cuts[at]}
	}
	searches, first := map[string]wordPairsSearch{}, map[string]wordPairsSearch{}
	var paired []string
	for _, item := range wordPairsCases {
		first[item.name] = search(apitest.Keywords(item.q), 0)
		if item.paired {
			paired = append(paired, item.name)
		}
		for at := range cuts {
			for _, project := range []string{"", "PAIRS"} {
				query := apitest.Keywords(item.q)
				query.Set("project", project)
				searches[fmt.Sprintf("%s, at cut %d, in project %q", item.name, at+1, project)] = search(query, at)
			}
		}
	}
	ofAlice := func(query url.Values) url.Values {
		query.Set("author", "alice")
		return query
	}
	for _, item := range wordPairsCases[:5] {
		searches[item.name+", of an author"] = search(ofAlice(apitest.Keywords(item.q)), 0)
		searches[item.name+", by meaning"] = search(meaning(item.q), 0)
		searches[item.name+", by meaning, of an author"] = search(ofAlice(meaning(item.q)), 0)
	}

	var function, index string
	if err := w.database.Pool.QueryRow(t.Context(), `select pg_get_functiondef('public.word_pairs(tsvector, text)'::regprocedure),
		pg_get_indexdef('public.search_text_versions_word_pairs'::regclass)`).Scan(&function, &index); err != nil {
		t.Fatal(err)
	}
	byPairs := w.answersOf(t, searches)
	apitest.SeedExec(t, w.database, "no index of the word pairs", `drop index public.search_text_versions_word_pairs`)
	byWords := w.answersOf(t, searches)
	for _, name := range answersThatDiffer(byPairs, byWords) {
		t.Errorf("%s: by the word pairs the answer is\n%v\nwant, as without them,\n%v", name, byPairs[name], byWords[name])
	}
	want := w.answersOf(t, first)
	for name, answer := range want {
		if found, _ := answer["results"].([]any); len(found) == 0 {
			t.Errorf("%s: the search at the first cut finds nothing, so it compares nothing", name)
		}
	}

	apitest.SeedExec(t, w.database, "the index of the word pairs again", index)
	for _, control := range []struct {
		name, old, new string
		loses          []string
		only           bool
	}{
		{"an issue has its pairs in place of -1", "kind = 'issue'", "false", []string{"in a replaced version of an issue"}, false},
		{"every tenth pair is left out", "first.place + 1", "first.place + 1 and first.place % 10 <> 0", []string{"a phrase"}, false},
		{"each text has a number that no other text has", "else array(", "else hashtext(search::text) || array(", paired, true},
	} {
		changed := strings.Replace(function, control.old, control.new, 1)
		if changed == function {
			t.Fatalf("word_pairs does not hold %q, so the control %q changes nothing:\n%s", control.old, control.name, function)
		}
		apitest.SeedExec(t, w.database, control.name, changed)
		apitest.SeedExec(t, w.database, "its index", `reindex index public.search_text_versions_word_pairs`)
		lost := answersThatDiffer(w.answersOf(t, first), want)
		for _, name := range control.loses {
			if !slices.Contains(lost, name) {
				t.Errorf("where %s, the search for %s answers the same, so a lost pair does not show", control.name, name)
			}
		}
		if slices.Sort(control.loses); control.only && !slices.Equal(lost, control.loses) {
			t.Errorf("where %s, the searches %q answer otherwise, want %q: the searches that ask the word pairs", control.name, lost, control.loses)
		}
	}
}

// TestTheWordPairsBringEachTextThatASearchMatches: no list of cases holds each way in which words can stand together.
//
// So it asks random questions of random texts of a few words. Each text that matches must be among those that the
// condition of the word pairs takes, and the condition must leave out texts that hold the words apart.
func TestTheWordPairsBringEachTextThatASearchMatches(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const texts, questions, seed = 300, 200, 20
	random := rand.New(rand.NewPCG(seed, 1))
	vocabulary := []string{"anchor", "beacon", "quay", "steps", "of", "the", "north-west", "ferry-landing", "o'neil"}
	some := func(most int) string {
		words := make([]string, 1+random.IntN(most))
		for index := range words {
			words[index] = vocabulary[random.IntN(len(vocabulary))]
		}
		return strings.Join(words, " ")
	}
	kinds, bodies := make([]string, texts), make([]string, texts)
	for index := range texts {
		kinds[index], bodies[index] = []string{"comment", "ask", "message", "issue"}[index%4], some(14)
	}
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if _, err := tx.Exec(t.Context(), `create temporary table texts (kind text, search tsvector, match_search tsvector) on commit drop`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `insert into texts
		select kind, made, case when kind = 'issue' and n % 8 = 0 then strip(made) else made end
		  from unnest($1::text[], $2::text[]) with ordinality as t (kind, body, n) cross join lateral to_tsvector('english', body) made`, kinds, bodies); err != nil {
		t.Fatal(err)
	}
	var asked, matched, leftOut int
	for range questions {
		var q strings.Builder
		for part := range 1 + random.IntN(3) {
			if part > 0 {
				q.WriteString([]string{" ", " OR "}[random.IntN(2)])
			}
			if random.IntN(4) == 0 {
				q.WriteByte('-')
			}
			if random.IntN(4) == 0 {
				q.WriteString(vocabulary[random.IntN(len(vocabulary))])
			} else {
				q.WriteString(`"` + some(4) + `"`)
			}
		}
		var query string
		if err := tx.QueryRow(t.Context(), `select websearch_to_tsquery('english', $1)::text`, q.String()).Scan(&query); err != nil {
			t.Fatal(err)
		}
		condition, arguments, paired := searchkit.SearchWordPairsForTest(query, 2)
		if !paired {
			continue
		}
		asked++
		var matches, lost, spared int
		if err := tx.QueryRow(t.Context(), `select count(*) filter (where matches), count(*) filter (where matches and not brought), count(*) filter (where holds and not brought)
			from (select v.search @@ q.tsq as matches, `+condition+` as brought,
			             v.match_search @@ regexp_replace(querytree(q.tsq), '<[0-9]*-?>', '&', 'g')::tsquery as holds
			        from texts v, (select $1::text::tsquery as tsq) q) v`, slices.Concat([]any{query}, arguments)...).Scan(&matches, &lost, &spared); err != nil {
			t.Fatalf("%s, which PostgreSQL reads as %s: %v", q.String(), query, err)
		}
		if lost != 0 {
			t.Errorf("%s, which PostgreSQL reads as %s, matches %d texts, and the word pairs leave out %d of them", q.String(), query, matches, lost)
		}
		matched, leftOut = matched+matches, leftOut+spared
	}
	t.Logf("%d of %d questions ask the word pairs; %d texts match them, and the pairs leave out %d that hold the words", asked, questions, matched, leftOut)
	if asked < questions/4 || matched == 0 || leftOut == 0 {
		t.Error("the questions decide nothing: want many that ask the pairs, texts that match, and texts that the pairs leave out")
	}
}

// TestAPhraseSearchAtACutAsksNoIndexForItsKindsOrItsTime: the kinds of a search and its time let most of the texts
// through. In a large table PostgreSQL still asks an index for them, to open fewer of the rows that the word pairs found,
// and then reads that index from end to end.
//
// A small table does not bring that plan. So each search is planned here without the indexes of the words and with a scan
// of the table as the last resort: PostgreSQL then takes any index that can serve the kinds or the time. In each control
// one of the two stands as a plain comparison, and an index serves it.
func TestAPhraseSearchAtACutAsksNoIndexForItsKindsOrItsTime(t *testing.T) {
	t.Parallel()
	statements := &apitest.StatementCounter{}
	w := newSearchAtCutWorldWith(t, testserver.TestServerOptions{Tracer: statements}, "PLAN", "Mend the copper lantern whistle", "The lock keeper's log.")
	w.Comment(t, "The copper lantern whistle.")
	cut := w.Cut(t)
	w.Fill(t, cut)

	const noScan = "set local enable_seqscan = off"
	readsTexts := func(sent explaintest.Statement, settings ...string) string {
		t.Helper()
		plan := searchPlanAtTheCut(t, w.database, sent, append([]string{searchkit.SearchWordsMemory, noScan}, settings...), "analyze, timing off")
		nodes := explaintest.Nodes(t, plan)
		var reads []string
		for at, node := range nodes {
			if node.Relation != "search_text_versions" || !strings.Contains(node.Filter+node.RecheckCond, "word_pairs(") {
				continue
			}
			var indexes []string
			for _, below := range explaintest.Subtree(nodes, at) {
				if nodes[below].Type == "Bitmap Index Scan" {
					indexes = append(indexes, nodes[below].Index)
				}
			}
			reads = append(reads, cmp.Or(node.Index, strings.Join(slices.Compact(slices.Sorted(slices.Values(indexes))), " "), node.Type))
		}
		if len(reads) != 1 {
			t.Fatalf("%d steps of the plan ask the word pairs of a text, want 1: %v", len(reads), nodes)
		}
		return reads[0]
	}
	const withoutWords = "drop index public.search_text_versions_search"
	const withoutPairs = "drop index public.search_text_versions_word_pairs"
	onTheRow := map[string]*regexp.Regexp{
		"time":  regexp.MustCompile(`\((v\.started_at <= '[^']+'::timestamptz)\) is true`),
		"kinds": regexp.MustCompile(`\((v\.kind in \([^)]*\))\) is true`),
	}

	const phrase = `"copper lantern whistle"`
	for how, query := range map[string]url.Values{"by keywords alone": apitest.Keywords(phrase), "by meaning": meaning(phrase)} {
		for _, search := range []struct {
			kind, found string
			controls    []string
		}{{"", "comment", []string{"time"}}, {"comment", "comment", []string{"time"}}, {"issue", "issue", []string{"time", "kinds"}}} {
			query := maps.Clone(query)
			if search.kind != "" {
				query.Set("kind", search.kind)
			}
			name := fmt.Sprintf("the search %s for the kind %q", how, search.kind)
			sent := searchStatementSent(t, statements, w.handler, testserver.WithAsOf(t, "/api/v1/search/results?"+query.Encode(), cut), cut.String(),
				"statements that ask the word pairs",
				func(sql string) bool { return strings.Contains(sql, "word_pairs(v.match_search") },
				func(response displaymodel.SearchResponse) string {
					if !slices.ContainsFunc(response.Results, func(hit displaymodel.SearchResult) bool { return hit.Kind == search.found }) {
						return "finds no " + search.found
					}
					return ""
				})
			if read := readsTexts(sent, withoutWords); read != "search_text_versions_word_pairs" {
				t.Errorf("%s finds its texts by %s where the index of the words is gone, want the index of the word pairs", name, read)
			}
			if read := readsTexts(sent, withoutWords, withoutPairs); read != "Seq Scan" {
				t.Errorf("%s: %s serves its kinds or its time", name, read)
			}
			for _, control := range search.controls {
				plain := explaintest.Statement{SQL: onTheRow[control].ReplaceAllString(sent.SQL, "$1"), Args: sent.Args}
				if plain.SQL == sent.SQL {
					t.Errorf("%s does not test its %s on the row:\n%s", name, control, sent.SQL)
				} else if read := readsTexts(plain, withoutWords, withoutPairs); read == "Seq Scan" {
					t.Errorf("the control: %s, with its %s as a plain comparison, asks no index either, so these plans do not show one", name, control)
				}
			}
		}
	}
}

const (
	phraseBoundChaff         = 20
	phraseBoundNeedles       = 2
	phraseBoundChars         = 30000
	phraseBoundReplacedEvery = 4
	phraseBoundEditsAfter    = 2
	phraseBoundFiller        = 100
	phraseBoundFillerChars   = 1500
	phraseBoundSeed          = 3786
)

var phraseBoundWords = [3]string{"copper", "lantern", "whistle"}

type phraseBoundHolds int

const (
	phraseBoundNone phraseBoundHolds = iota
	phraseBoundApart
	phraseBoundTogether
)

func phraseBoundText(random *rand.Rand, chars int, holds phraseBoundHolds) string {
	words := make([]string, 0, chars/5+len(phraseBoundWords))
	for range chars / 5 {
		word := make([]byte, 4)
		for index := range word {
			word[index] = byte('a' + random.IntN(26))
		}
		words = append(words, string(word))
	}
	switch holds {
	case phraseBoundApart:
		words[1], words[len(words)/2], words[len(words)-2] = phraseBoundWords[0], phraseBoundWords[1], phraseBoundWords[2]
	case phraseBoundTogether:
		words = slices.Insert(words, 1, phraseBoundWords[:]...)
	}
	var text strings.Builder
	for index, word := range words {
		switch {
		case index == 0:
		case index%400 == 0:
			text.WriteString("\n\n")
		default:
			text.WriteByte(' ')
		}
		text.WriteString(word)
	}
	return text.String()
}

const cutReadsBound = 1.5

// If this test fails because it is brittle, delete it.
func TestAPhraseSearchAtACutReadsItsKeywordLegsWithinTheBoundOfThePresent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	statements := &apitest.StatementCounter{}
	w := newSearchAtCutWorldWith(t, testserver.TestServerOptions{Tracer: statements}, "PHRASEB", "Survey the canal locks", "The lock keeper's log.")
	random := rand.New(rand.NewPCG(phraseBoundSeed, 1))
	for range phraseBoundFiller {
		w.Comment(t, phraseBoundText(random, phraseBoundFillerChars, phraseBoundNone))
	}
	posts := make([]string, 0, phraseBoundChaff+phraseBoundNeedles)
	holds := map[string]phraseBoundHolds{}
	needles := map[string]bool{}
	edits := map[string]string{}
	for index := range phraseBoundChaff + phraseBoundNeedles {
		holding := phraseBoundApart
		if index >= phraseBoundChaff {
			holding = phraseBoundTogether
		}
		var id string
		if index%2 == 1 {
			id = w.MovedPost(t, phraseBoundText(random, phraseBoundChars, holding))
			edits[id] = "/api/v1/messages/" + id
		} else {
			id = w.Comment(t, phraseBoundText(random, phraseBoundChars, holding))
			edits[id] = "/api/v1/comments/" + id
		}
		if (index/2)%phraseBoundReplacedEvery == 0 {
			w.Edit(t, edits[id], phraseBoundText(random, phraseBoundChars, holding))
		}
		posts, holds[id], needles[id] = append(posts, id), holding, holding == phraseBoundTogether
	}
	cut := w.Cut(t)
	apitest.AwaitDatabasePast(t, w.database, cut.Time())
	for range phraseBoundEditsAfter {
		for _, id := range posts {
			w.Edit(t, edits[id], phraseBoundText(random, phraseBoundChars, holds[id]))
		}
	}
	w.Fill(t, cut)
	if err := testdb.ExecSetupMaintenance(ctx, w.database.Pool, "vacuum analyze"); err != nil {
		t.Fatalf("vacuum the database: %v", err)
	}
	settleKeywordTable(t, w.database)
	phraseBoundCorpus(t, w.database, cut)

	phrase := `"` + strings.Join(phraseBoundWords[:], " ") + `"`
	target := "/api/v1/search/results?" + apitest.Keywords(phrase).Encode()
	atTheCut, err := asof.Bind(searchkit.SearchAsOfQueryByPairsForTest(store.TextVersions{Cut: cut.Time()}, true, searchkit.SearchKinds(0),
		`'copper' <-> 'lantern' <-> 'whistl'`), cut)
	if err != nil {
		t.Fatalf("bind searchAsOfQuery to the cut: %v", err)
	}
	sent := phraseKeywordStatement(t, statements, w.handler, target, "", searchkit.SearchStatementsKeywordForTest(searchkit.SearchKindsStatementsForTest(searchkit.SearchKinds(0))), needles)
	then := phraseKeywordStatement(t, statements, w.handler, testserver.WithAsOf(t, target, cut), cut.String(), atTheCut, needles)
	present := explaintest.Statement{
		SQL:  searchkit.SearchQOpenerForTest(9, false) + searchkit.SearchQueryBodyForTest(testserver.SearchKeywordLegsSQL, searchkit.SearchFusedSQLForTest, "", searchkit.SearchSeenParamForTest),
		Args: sent.Args[:searchkit.SearchSeenParamForTest+3],
	}

	presentLegs, _ := phraseLegBlocks(t, w.database, present)
	cutLegs, cutPlan := phraseLegBlocks(t, w.database, then)
	var presentSum, cutSum float64
	var table strings.Builder
	writer := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	fmt.Fprintln(writer, "leg\tpresent blocks\tcut blocks")
	for _, leg := range phraseLegNames {
		now, nowFound := presentLegs[leg]
		cutBlocks, cutFound := cutLegs[leg]
		if leg != phraseLegDocumentAfter && leg != phraseLegStatusComment && leg != phraseLegBelow && (!nowFound || !cutFound) {
			t.Fatalf("the %s leg is in the present's plan: %t, and in the cut's: %t; want it in both", leg, nowFound, cutFound)
		}
		presentSum += now
		if leg == phraseLegDocumentAfter {
			cutSum -= cutBlocks
		} else {
			cutSum += cutBlocks
		}
		fmt.Fprintf(writer, "%s\t%.0f\t%.0f\n", leg, now, cutBlocks)
	}
	ratio := cutSum / presentSum
	fmt.Fprintf(writer, "the legs, less the %s\t%.0f\t%.0f (%.2f times)\n", phraseLegDocumentAfter, presentSum, cutSum, ratio)
	_ = writer.Flush()
	t.Logf("shared buffers hit and read by each keyword leg of the search for %s, at the present and at the cut %s:\n%s", phrase, cut, table.String())
	t.Logf("text_matched at the cut:\n%s", phrasePlanSubtree(cutPlan, slices.IndexFunc(cutPlan.Nodes, func(node explaintest.Node) bool {
		return node.SubplanName == "CTE text_matched"
	})))
	if presentSum == 0 {
		t.Fatalf("the keyword legs at the present read no block: the plan says nothing of their reads")
	}
	if ratio > cutReadsBound {
		t.Errorf("at the cut the keyword legs, less the %s, read %.2f times the legs at the present, over %v", phraseLegDocumentAfter, ratio, cutReadsBound)
	}
}

func phraseBoundCorpus(t *testing.T, database *store.Store, cut asof.Cut) {
	t.Helper()
	var all, after, replaced, outOfLine, moved, versions, pages int
	var size float64
	if err := database.Pool.QueryRow(t.Context(), `
		select count(*),
		       count(*) filter (where v.started_at > $1),
		       count(*) filter (where v.started_at <= $1 and exists (
		         select from public.search_text_versions l
		          where l.kind = v.kind and l.id = v.id and l.event_seq > v.event_seq and l.started_at <= $1)),
		       count(*) filter (where pg_column_toast_chunk_id(v.search) is not null),
		       count(*) filter (where v.kind = 'comment' and exists (
		         select from public.comments c where c.moved and c.id = `+store.CanonicalUUID("v.id")+`)),
		       coalesce(avg(pg_column_size(v.search)), 0),
		       (select count(*) from public.search_text_versions),
		       (select relpages from pg_class where oid = 'public.search_text_versions'::regclass)
		  from public.search_text_versions v
		 where v.search @@ to_tsquery('english', $2)`,
		cut.Time(), strings.Join(phraseBoundWords[:], " & ")).Scan(&all, &after, &replaced, &outOfLine, &moved, &size, &versions, &pages); err != nil {
		t.Fatalf("read the keyword table's versions of the phrase's words: %v", err)
	}
	t.Logf("the keyword table holds %d versions in %d pages; %d of them hold the phrase's words: %d started after the cut, %d were replaced before it, %d are versions at the cut, %d are moved posts'; %d have their vector stored out of line, of %.0f bytes on average",
		versions, pages, all, after, replaced, all-after-replaced, moved, outOfLine, size)
	if all == 0 || 2*(after+replaced) <= all || outOfLine != all {
		t.Fatalf("the corpus is not the one the bound is about: want most of the versions that hold the words to be no version at the cut, and every one of them stored out of line")
	}
	if 4*moved < all {
		t.Fatalf("%d of the %d versions that hold the words are moved posts', want about half: the comment leg's bound is about moved posts too", moved, all)
	}
}

func phraseKeywordStatement(t *testing.T, statements *apitest.StatementCounter, handler http.Handler, target, cut, want string, needles map[string]bool) explaintest.Statement {
	t.Helper()
	return searchStatementSent(t, statements, handler, target, cut, "statements of the text the read path picks",
		func(sql string) bool { return sql == want },
		func(response displaymodel.SearchResponse) string {
			answer := searchAnswer{SearchResponse: response}
			for id, needle := range needles {
				if found := answer.hit("comment", id) != nil; found != needle {
					return fmt.Sprintf("finds the comment %s: %t, want %t", id, found, needle)
				}
			}
			return ""
		})
}

const (
	phraseLegIssueNamed    = "issue named by key"
	phraseLegDocumentAfter = "document after the cut"
	phraseLegStatusComment = "status comment"
	phraseLegBelow         = "posts below their kind's boundary"
)

var phraseLegNames = []string{"issue", phraseLegIssueNamed, "document", phraseLegDocumentAfter, "comment", phraseLegStatusComment, "ask", phraseLegBelow}

func phraseLegBlocks(t *testing.T, database *store.Store, statement explaintest.Statement) (map[string]float64, apitest.SearchPlanTree) {
	t.Helper()
	const warmups, countedRuns = 1, 2
	plan, _ := explainSearchSamples(t, database, statement, (*searchkit.SearchKeywordScanForTest), "analyze, buffers", "keyword statement", warmups, countedRuns)
	tree := apitest.NewSearchPlanTree(t, plan)
	union := -1
	if cte := slices.IndexFunc(tree.Nodes, func(node explaintest.Node) bool { return node.SubplanName == "CTE legs" }); cte >= 0 {
		for queue := []int{cte}; len(queue) > 0; queue = queue[1:] {
			if tree.Nodes[queue[0]].Type == "Append" {
				union = queue[0]
				break
			}
			queue = append(queue, tree.Children[queue[0]]...)
		}
	}
	if union < 0 {
		t.Fatalf("the keyword statement's plan holds no Append under CTE legs:\n%s", explaintest.Outline(t, plan))
	}
	legs := map[string]float64{}
	for _, leg := range tree.Children[union] {
		if tree.Nodes[leg].SubplanName != "" {
			continue
		}
		name := phraseLegName(tree.Nodes, leg)
		if name == "" {
			t.Fatalf("the keyword statement's plan has an unrecognized leg:\n%s", phrasePlanSubtree(tree, leg))
		}
		if _, twice := legs[name]; twice && name != "comment" {
			t.Fatalf("the keyword statement's plan holds the %s leg twice:\n%s", name, explaintest.Outline(t, plan))
		}
		legs[name] += tree.Nodes[leg].SharedHitBlocks + tree.Nodes[leg].SharedReadBlocks
	}
	matched := slices.IndexFunc(tree.Nodes, func(node explaintest.Node) bool { return node.SubplanName == "CTE document_matched" })
	if matched < 0 {
		return legs, tree
	}
	for _, arm := range tree.Children[matched] {
		if phraseLegName(tree.Nodes, arm) == phraseLegDocumentAfter {
			legs[phraseLegDocumentAfter] += tree.Nodes[arm].SharedHitBlocks + tree.Nodes[arm].SharedReadBlocks
		}
	}
	return legs, tree
}

func phraseLegName(nodes []explaintest.Node, leg int) string {
	var name string
	var afterCut, statusComment, standing, issues bool
	for _, at := range explaintest.Subtree(nodes, leg) {
		node := nodes[at]
		if node.FunctionName == "string_to_table" {
			statusComment = true
		}
		if node.Subplan != nodes[leg].Subplan {
			continue
		}
		alias, _, _ := strings.Cut(node.Alias, "_")
		switch {
		case node.FunctionName == "unnest" && alias == "named":
			return phraseLegIssueNamed
		case node.CTE == "document_matched":
			return "document"
		case node.CTE == "text_standing":
			standing = true
		case node.CTE == "text_issues":
			issues = true
		case node.CTE == "text_posts":
			switch alias {
			case "c":
				return "comment"
			case "k":
				return "ask"
			}
		case node.Relation == "document_search":
			name = "document"
		case node.Relation == "artifact_versions" || node.CTE == "artifact_versions":
			afterCut = true
		case node.Relation == "comments":
			name = "comment"
		case node.Relation == "asks":
			name = "ask"
		case name == "" && (node.Relation == "issues" || node.CTE == "issues"):
			name = "issue"
		}
	}
	if standing && issues {
		return "issue"
	}
	if standing {
		return phraseLegBelow
	}
	if name == "document" && afterCut {
		return phraseLegDocumentAfter
	}
	if name == "comment" && statusComment {
		return phraseLegStatusComment
	}
	return name
}

func phrasePlanSubtree(tree apitest.SearchPlanTree, root int) string {
	if root < 0 {
		return "(no such node)"
	}
	depths := map[int]int{root: 0}
	var lines strings.Builder
	for _, at := range explaintest.Subtree(tree.Nodes, root) {
		node := tree.Nodes[at]
		if at != root {
			depths[at] = depths[node.Parent] + 1
		}
		fmt.Fprintf(&lines, "%s%s", strings.Repeat("  ", depths[at]), node)
		if node.Alias != "" {
			fmt.Fprintf(&lines, " %s", node.Alias)
		}
		for _, condition := range [][2]string{{"Index Cond", node.IndexCond}, {"Recheck Cond", node.RecheckCond}, {"Filter", node.Filter}, {"Join Filter", node.JoinFilter}} {
			if condition[1] != "" {
				fmt.Fprintf(&lines, " [%s: %s]", condition[0], condition[1])
			}
		}
		fmt.Fprintf(&lines, " rows %.0f, loops %.0f, removed by index recheck %.0f, blocks %.0f\n",
			node.Rows, node.Loops, node.RowsRemovedByIndexRecheck, node.SharedHitBlocks+node.SharedReadBlocks)
	}
	return lines.String()
}
