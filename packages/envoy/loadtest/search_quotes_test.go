package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

const quotesOfATest = `{
 "searches": [
  {"scope": "every", "kinds": "all", "parts": 1, "or": false, "words_outside": 0, "searches": 650},
  {"scope": "every", "kinds": "all", "parts": 1, "or": false, "words_outside": 2, "heaviest_word_class": 4, "searches": 200},
  {"scope": "every", "kinds": "all", "parts": 2, "or": false, "words_outside": 0, "searches": 300},
  {"scope": "every", "kinds": "all", "parts": 2, "or": true, "words_outside": 0, "searches": 150},
  {"scope": "every", "kinds": "all", "parts": 3, "or": false, "words_outside": 0, "searches": 80},
  {"scope": "every", "kinds": "all", "parts": 0, "or": true, "words_outside": 3, "heaviest_word_class": 5, "searches": 20},
  {"scope": "one", "kinds": "some", "parts": 1, "or": false, "words_outside": 0, "searches": 600}],
 "class_limits_as_share_of_all_items": [0.001, 0.01, 0.05, 0.2],
 "parts": [
  {"words": 1, "all_words_class": 4, "phrase_class": 4, "parts": 40},
  {"words": 2, "all_words_class": 5, "phrase_class": 2, "parts": 30},
  {"words": 2, "all_words_class": 1, "phrase_class": 1, "parts": 10},
  {"words": 4, "all_words_class": 4, "phrase_class": 4, "parts": 20}],
 "phrase_hits": {"searches": 41844, "hits_at": [1, 4, 25, 679, 1021], "without_hit": 0.01, "widened": 0.207}
}`

func quotedSearchProfile(t *testing.T, edit func(profile, quotes map[string]any)) (*searchProfileInput, error) {
	t.Helper()
	raw, err := os.ReadFile("testdata/mix/search-profile.json")
	if err != nil {
		t.Fatal(err)
	}
	var profile, quotes map[string]any
	if err := json.Unmarshal(raw, &profile); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(quotesOfATest), &quotes); err != nil {
		t.Fatal(err)
	}
	profile["version"], profile["sample"], profile["quotes"] = 4, 11165+2000, quotes
	if edit != nil {
		edit(profile, quotes)
	}
	if raw, err = json.Marshal(profile); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "profile.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return readSearchProfile(path)
}

func quotedSearchInput(t *testing.T) *searchProfileInput {
	t.Helper()
	input, err := quotedSearchProfile(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	return input
}

// quotedSearchPools holds n phrases for each row of the test's parts but the last.
func quotedSearchPools(n int) *searchPools {
	pools := &searchPools{Items: 10000, Source: "a test", Projects: []searchProjectPool{{Key: "ONLY", Items: 10000}}}
	for class := range searchWordClasses {
		pools.Projects[0].Keys[class] = []searchKey{{Text: fmt.Sprintf("ONLY-%d", class+1), Class: class + 1}}
		pools.Projects[0].KeyCounts[class] = 1
		for i := range 40 {
			pools.Terms[class] = append(pools.Terms[class], fmt.Sprintf("lex%c%c%c", 'a'+class, 'a'+i/20, 'a'+i%20))
		}
	}
	for c, cell := range []searchPhraseCell{{Words: 1, All: 4, Phrase: 4}, {Words: 2, All: 5, Phrase: 2}, {Words: 2, All: 1, Phrase: 1}} {
		shelf := searchPhrasePool{searchPhraseCell: cell}
		for i := range n {
			words := make([]string, cell.Words)
			for w := range words {
				words[w] = fmt.Sprintf("part%d%d%d", c, i, w)
			}
			shelf.Phrases = append(shelf.Phrases, searchPhrase{Text: strings.Join(words, " "), Rows: int64(i)})
		}
		pools.Phrases = append(pools.Phrases, shelf)
	}
	return pools
}

var quotedPart = regexp.MustCompile(`"([^"]*)"`)

func TestQuotedSearchesTakeTheirShareOfEachScope(t *testing.T) {
	s := &searchSampler{input: quotedSearchInput(t), pools: quotedSearchPools(50), replaceMissing: true}
	r := rand.New(rand.NewPCG(3, 5))
	const draws = 40000
	for scope, want := range map[string]map[string]float64{
		"every": {"quotes": 1380. / (7942 + 1400), "or": 170. / (7942 + 1400), "parts 2": 450. / (7942 + 1400), "only quotes": 1180. / (7942 + 1400)},
		"one":   {"quotes": 600. / (3223 + 600), "or": 0, "parts 2": 0, "only quotes": 600. / (3223 + 600)},
	} {
		got := map[string]float64{}
		words := map[int]float64{}
		for range draws {
			d := s.draw(r, scope)
			q, err := url.ParseQuery(d.query(true))
			if err != nil || d.Missing != "" || (scope == "one") != (q.Get("project") == "ONLY") {
				t.Fatalf("a search of the scope %s names the project %q: %q (%v)", scope, q.Get("project"), d.Missing, err)
			}
			text := q.Get("q")
			parts := quotedPart.FindAllStringSubmatch(text, -1)
			if len(parts) > 0 {
				got["quotes"] += 1. / draws
				if strings.Trim(quotedPart.ReplaceAllString(text, ""), " OR") == "" {
					got["only quotes"] += 1. / draws
				}
				if scope == "one" && q.Get("kind") == "" {
					t.Fatal("a quoted search lost its filter of kinds")
				}
			}
			got[fmt.Sprintf("parts %d", len(parts))] += 1. / draws
			if strings.Contains(text, " OR ") {
				got["or"] += 1. / draws
			}
			for _, part := range parts {
				words[len(strings.Fields(part[1]))]++
			}
		}
		for name, share := range want {
			if math.Abs(got[name]-share) > .01 {
				t.Errorf("%s: %.4f of the searches are %q, want %.4f", scope, got[name], name, share)
			}
		}
		if one := words[1] / (words[1] + words[2]); math.Abs(one-.4) > .03 {
			t.Errorf("%s: %.3f of the parts are one word, want the profile's 0.4", scope, one)
		}
	}
}

func TestAProfileWhoseQuotesDoNotAddUpIsRefused(t *testing.T) {
	row := func(quotes map[string]any, list string) map[string]any {
		return quotes[list].([]any)[0].(map[string]any)
	}
	for want, edit := range map[string]func(profile, quotes map[string]any){
		"sample is":       func(profile, _ map[string]any) { profile["sample"] = 11165 },
		"quotes":          func(profile, _ map[string]any) { delete(profile, "quotes") },
		"phrase_class":    func(_, quotes map[string]any) { row(quotes, "parts")["phrase_class"] = 5 },
		"missing in some": func(_, quotes map[string]any) { delete(row(quotes, "parts"), "phrase_class") },
		"between two":     func(_, quotes map[string]any) { row(quotes, "searches")["or"] = true },
		"class limit": func(_, quotes map[string]any) {
			quotes["class_limits_as_share_of_all_items"] = []float64{.1, .01, .2, .3}
		},
		"version 3 gives": func(profile, _ map[string]any) { profile["version"] = 3 },
	} {
		if _, err := quotedSearchProfile(t, edit); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("a profile that breaks the rule %q was read with %v", want, err)
		}
	}
}

func TestAPhraseIsSentAgainOnlyOnceItsPoolIsSpent(t *testing.T) {
	input := quotedSearchInput(t)
	pools := quotedSearchPools(20)
	s := &searchSampler{input: input, pools: pools, phrases: newSearchPhraseUse(pools)}
	ledger := newSearchLedger(input)
	r := rand.New(rand.NewPCG(7, 11))
	sent := map[string]int{}
	for range 4000 {
		d := s.draw(r, "every")
		if d.Missing != "" || d.Parts == 0 {
			continue
		}
		ledger.observe(&d, true)
		for _, part := range quotedPart.FindAllStringSubmatch(d.Text, -1) {
			sent[part[1]]++
		}
	}
	least, most, all := math.MaxInt, 0, 0
	for _, n := range sent {
		least, most, all = min(least, n), max(most, n), all+n
	}
	var again, nearest int64
	record := ledger.record(pools)
	for _, row := range record.Quotes.Phrases {
		again += row.Again
		if row.Words == 4 {
			nearest = row.Nearest
			if row.Held != 0 || row.Sent != row.Nearest || row.Sent == 0 {
				t.Errorf("the class that the copy lacks is %+v, want each of its phrases from the nearest class", row)
			}
		} else if row.Nearest != 0 || row.Held != 20 {
			t.Errorf("a class that the copy holds is %+v, want its own 20 phrases", row)
		}
	}
	if len(sent) != 60 || again != int64(all-60) || nearest == 0 {
		t.Errorf("%d phrases were sent %d times (each %d to %d times), %d of them again, want each of 60 before one is sent again", len(sent), all, least, most, again)
	}
	largest, smaller := record.Quotes.Sizes[4], record.Quotes.Sizes[3]
	if largest.From != 2000 || largest.ProductionShare != .5 || largest.Held != 20 || largest.Sent <= 20 || largest.Again != largest.Sent-20 || largest.SentShare <= .5 {
		t.Errorf("the largest size is %+v, want its 20 phrases, in 2,000 of the 10,000 rows or more, over half of those sent", largest)
	}
	if smaller.Held != 0 || smaller.Sent != 0 || smaller.OtherSize != nearest || smaller.OtherLength != nearest {
		t.Errorf("the size that the copy lacks is %+v, want each of its %d phrases from another size and length", smaller, nearest)
	}
	var page strings.Builder
	renderSearchMarkdown(&page, record)
	if want := "**Largest size: TOO FEW COSTLY PHRASES"; !strings.Contains(page.String(), want) {
		t.Errorf("the report of a run that sent the costliest phrases again lacks %q", want)
	}
}

func TestAnEmptyClassTakesPhrasesOfAsManyRowsBeforeThoseOfItsLength(t *testing.T) {
	word, smaller, longer := searchPhraseCell{Words: 1, All: 5, Phrase: 5}, searchPhraseCell{Words: 2, All: 4, Phrase: 2}, searchPhraseCell{Words: 6, All: 5, Phrase: 1}
	var pools searchPools
	for _, cell := range []searchPhraseCell{word, smaller, longer} {
		pools.Phrases = append(pools.Phrases, searchPhrasePool{searchPhraseCell: cell, Phrases: []searchPhrase{{Text: "a phrase"}}})
	}
	wanted := searchPhraseCell{Words: 2, All: 5, Phrase: 2}
	if got, _ := newSearchPhraseUse(&pools).take(wanted); got.held != longer {
		t.Errorf("a phrase of %+v comes from %+v, want %+v, which costs as much", wanted, got.held, longer)
	}
	pools.Phrases = pools.Phrases[:2]
	if got, _ := newSearchPhraseUse(&pools).take(wanted); got.held != smaller {
		t.Errorf("a phrase of %+v comes from %+v, want %+v, since a single word is no phrase", wanted, got.held, smaller)
	}
}

// quotedSearchCopy holds 4,000 texts. In one of ten, people write "deploy of the gate" and "merge queue";
// one of four has both words of "gate deploy" apart, and 20 of them together.
func quotedSearchCopy(t *testing.T) *pgx.Conn {
	t.Helper()
	conn := searchTestTables(t, 4000, 4000)
	if _, err := conn.Exec(t.Context(), `alter table search_items add column text text not null default '';
		update search_items s set text = i.key || ' lex' || translate(i.number::text, '0123456789', 'bcdfghjklm') || ' stands here' || case
			when i.number % 10 = 1 then ' and the deploy of the gate waits for a merge queue'
			when i.number % 200 = 2 then ', a gate deploy, held'
			when i.number % 4 = 2 then ': the gate, and then a deploy'
			when i.number % 10 = 3 then '. cedar flint river olive cedar'
			else '' end from issues i where i.key = s.id;
		update search_items set search = to_tsvector('pg_catalog.english', text);
		truncate search_word_counts;
		insert into search_word_counts select project_key, word, count(*) from search_items cross join lateral unnest(tsvector_to_array(search)) w(word) group by 1, 2;
		analyze`); err != nil {
		t.Fatal(err)
	}
	return conn
}

func TestThePhrasesOfACopy(t *testing.T) {
	conn := quotedSearchCopy(t)
	pools, err := loadSearchPools(t.Context(), conn, quotedSearchInput(t).Profile, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Run("are neighbours in its texts in the class of their rows", func(t *testing.T) { checkPhrasesOfACopy(t, conn, pools) })
	t.Run("hold no stand-in word of the scrub, nor do its single words", func(t *testing.T) { checkNoStandInWord(t, pools) })
	t.Run("are weighed on fewer samples past the limit, and the report says so", func(t *testing.T) { checkTheEarlyStopIsSaid(t, conn) })
	t.Run("are counted exactly for a limited time, and the report says so", func(t *testing.T) { checkTheControlsStopIsSaid(t, conn, *pools) })
	t.Run("are chosen by their words alone where the profile gives no class of the phrase", func(t *testing.T) { checkPhrasesWithoutPhraseClass(t, conn) })
	t.Run("are classed by the sample as an exact count does", func(t *testing.T) {
		if read := pools.Reading; read.Control == 0 || read.ControlSame != read.Control {
			t.Errorf("%d of %d control phrases have the sample's class, want each, since the sample is the whole copy", read.ControlSame, read.Control)
		}
	})
}

func checkPhrasesWithoutPhraseClass(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	input, err := quotedSearchProfile(t, func(_, quotes map[string]any) {
		for _, part := range quotes["parts"].([]any) {
			delete(part.(map[string]any), "phrase_class")
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	pools, err := loadSearchPools(t.Context(), conn, input.Profile, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	s, r := &searchSampler{input: input, pools: pools, replaceMissing: true}, rand.New(rand.NewPCG(5, 7))
	own := 0
	for range 2000 {
		for _, phrase := range s.draw(r, "every").phrases {
			if phrase.held == phrase.wanted {
				own++
			}
		}
	}
	if own == 0 || pools.Reading.Control == 0 || pools.Reading.ControlSame != pools.Reading.Control {
		t.Errorf("%d phrases came from the class of their words, and %d of %d control phrases have their class", own, pools.Reading.ControlSame, pools.Reading.Control)
	}
	var page strings.Builder
	renderSearchMarkdown(&page, newSearchLedger(input).record(pools))
	if want := "how rare they are as phrases is the copy's, not production's"; !strings.Contains(page.String(), want) {
		t.Errorf("the report lacks %q", want)
	}
}

func checkTheEarlyStopIsSaid(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	pools := &searchPools{Items: 210000, Reading: &searchPhraseReading{}}
	if err := pools.weighPhrases(t.Context(), tx, &searchPhraseScale{}, time.Now().Add(-searchPhraseBound), func(string) {}); err != nil {
		t.Fatal(err)
	}
	var page strings.Builder
	renderSearchMarkdown(&page, newSearchLedger(quotedSearchInput(t)).record(pools))
	for _, want := range []string{"after 1 of 10 samples", "**Largest size: ONLY 1 OF 10 SAMPLES"} {
		if !strings.Contains(page.String(), want) {
			t.Errorf("the report of a weighing past its limit lacks %q", want)
		}
	}
}

func checkTheControlsStopIsSaid(t *testing.T, conn *pgx.Conn, pools searchPools) {
	t.Helper()
	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	input := quotedSearchInput(t)
	pools.Phrases, pools.Reading = slices.Clone(pools.Phrases), &searchPhraseReading{}
	if err := pools.countControl(t.Context(), tx, *input.Profile.Quotes, time.Now().Add(-searchPhraseControlBound)); err != nil {
		t.Fatal(err)
	}
	if read := pools.Reading; read.Control != 1 || read.ControlTaken < 2 {
		t.Fatalf("%d of %d control phrases were counted past the limit, want one of several", read.Control, read.ControlTaken)
	}
	var page strings.Builder
	renderSearchMarkdown(&page, newSearchLedger(input).record(&pools))
	if want := fmt.Sprintf("at its limit of 5m0s, after 1 of %d control phrases", pools.Reading.ControlTaken); !strings.Contains(page.String(), want) {
		t.Errorf("the report of a count past its limit lacks %q", want)
	}
}

func checkPhrasesOfACopy(t *testing.T, conn *pgx.Conn, pools *searchPools) {
	t.Helper()
	var texts []string
	var cells []searchPhraseCell
	for _, pool := range pools.Phrases {
		for _, phrase := range pool.Phrases {
			texts, cells = append(texts, phrase.Text), append(cells, pool.searchPhraseCell)
		}
	}
	for _, want := range []string{"the deploy", "deploy of the gate", "gate deploy"} {
		if !slices.Contains(texts, want) && !slices.Contains(texts, strings.TrimPrefix(want, "the ")) {
			t.Errorf("no search can hold the phrase %q, which people write in this copy", want)
		}
	}
	limits := quotedSearchInput(t).Profile.Quotes.Limits
	rows, err := conn.Query(t.Context(), `with q as materialized (
			select at, text, plainto_tsquery('pg_catalog.english', text) every_word, phraseto_tsquery('pg_catalog.english', text) phrase
			from unnest($1::text[]) with ordinality u(text, at) order by md5(text) limit 300)
		select q.at, count(*) filter (where position(q.text in s.text) > 0),
			1 + width_bucket(count(*) filter (where s.search @@ q.every_word) / 4000.0::float8, $2::float8[]),
			1 + width_bucket(count(*) filter (where s.search @@ q.phrase) / 4000.0::float8, $2::float8[])
		from q cross join search_items s group by q.at`, texts, limits)
	if err != nil {
		t.Fatal(err)
	}
	var at, written, all, phrase int
	if _, err := pgx.ForEachRow(rows, []any{&at, &written, &all, &phrase}, func() error {
		cell := cells[at-1]
		if written == 0 || len(copyWords(texts[at-1])) != cell.Words || all != cell.All || phrase != cell.Phrase {
			t.Errorf("the phrase %q is written in %d texts, in the classes %d and %d, and its pool is %+v", texts[at-1], written, all, phrase, cell)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if pools.Reading == nil || pools.Reading.Rows != 4000 || pools.Reading.RowBytes == 0 || pools.Reading.TextBytes == 0 {
		t.Errorf("the reading of the texts is %+v, want each of the 4000 rows weighed, with its bytes", pools.Reading)
	}
}

func checkNoStandInWord(t *testing.T, pools *searchPools) {
	t.Helper()
	for _, words := range pools.Terms {
		if slices.ContainsFunc(words, func(word string) bool { return slices.Contains([]string{"cedar", "flint", "river", "oliv"}, word) }) {
			t.Error("a search of single words can hold a stand-in word of the scrub")
		}
	}
	for _, pool := range pools.Phrases {
		for _, phrase := range pool.Phrases {
			if slices.ContainsFunc(copyWords(phrase.Text), func(word string) bool { return slices.Contains(scrubWords, word) }) {
				t.Errorf("the phrase %q is made of stand-in words", phrase.Text)
			}
		}
	}
}

func TestTheControlPhrasesAreCountedAndNotSent(t *testing.T) {
	var pools []searchPhrasePool
	for all := 1; all <= searchWordClasses; all++ {
		pool := searchPhrasePool{searchPhraseCell: searchPhraseCell{Words: 2, All: all, Phrase: 1}}
		for i := range 30 {
			pool.Phrases = append(pool.Phrases, searchPhrase{Text: fmt.Sprintf("part%d word%d", all, i)})
		}
		pools = append(pools, pool)
	}
	control := takePhraseControl(pools)
	if len(control) != searchPhraseControl {
		t.Errorf("%d phrases are counted exactly, want %d", len(control), searchPhraseControl)
	}
	for _, taken := range control {
		if taken.All > searchPhraseControlClass {
			t.Errorf("a phrase of the class %d is counted exactly, which reads each of its texts", taken.All)
		}
		for _, pool := range pools {
			if slices.ContainsFunc(pool.Phrases, func(p searchPhrase) bool { return p.Text == taken.Text }) {
				t.Errorf("the phrase %q was counted exactly and can still be sent", taken.Text)
			}
		}
	}
}

func TestTheReceiptSetsSearchesWithQuotesApart(t *testing.T) {
	input := quotedSearchInput(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch q := r.URL.Query().Get("q"); {
		case strings.Contains(q, " OR "):
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"code":"SEARCH_TIMEOUT","error":"the search did not finish"}`)
		case strings.Contains(q, `"`):
			_, _ = io.WriteString(w, `{"results":[{}],"total":30,"query":{"operators":["phrase"],"broadened":true}}`)
		default:
			_, _ = io.WriteString(w, `{"results":[],"total":0,"query":{"operators":[],"broadened":false}}`)
		}
	}))
	defer server.Close()
	route := readRoute("GET", "/api/v1/search", 8640000)
	route.SearchShapes = map[string]float64{"keyword": 1}
	record := copyRecord{Schema: copySchema, Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ONLY", Issues: 1}}}
	setup, err := planMixSetup(mixReplayOptions{rate: 1, sessions: 1, hour: mixHourDay, rngSeed: 17, searchProfile: input}, mixDocument{Routes: []mixRoute{route}}, "mix", record, "copy", mixPools{search: quotedSearchPools(500)})
	if err != nil {
		t.Fatal(err)
	}
	run := newMixRun(setup, log.New(io.Discard, "", 0))
	drawer, a, recs := newMixDrawer(setup, setup.sessionIDs(), 0, nil), newAPI(server.URL, "", 1), newCollector[reqRec](256)
	r := rand.New(rand.NewPCG(13, 17))
	want := map[string]int{}
	for range 600 {
		req, held := drawer.draw(r)
		if !held {
			continue
		}
		run.send(context.Background(), a, req, true, recs)
		d := req.search
		want["all"]++
		if d.Parts == 0 {
			want["without quotes"]++
		} else {
			want["with quotes"]++
		}
		if d.Or {
			want["with OR"]++
		}
	}
	search := run.record(recs.snapshot(), nil, nil, mixSocketCounts{}).Search
	got := map[string]searchTimes{}
	for _, row := range search.Times {
		got[row.Searches] = row
	}
	for name, n := range want {
		if row := got[name]; n == 0 || row.LatencyMs.N != n || row.LatencyMs.P95 <= 0 {
			t.Errorf("the times of the searches %q are %+v, want those of %d", name, row, n)
		}
	}
	if got["all"].TimedOut != want["with OR"] || got["with OR"].TimedOut != want["with OR"] || got["all"].Failed != want["with OR"] {
		t.Errorf("%d searches ended with an error at 15 s, %d with OR, want %d", got["all"].TimedOut, got["with OR"].TimedOut, want["with OR"])
	}
	hits := search.Quotes.Hits
	if hits == nil || hits.Searches == 0 || !slices.Equal(hits.At, []float64{30, 30, 30, 30, 30}) || hits.WithoutHit != 0 || hits.Widened != 1 {
		t.Errorf("the hits of the phrases are %+v, want 30 for each, all widened", hits)
	}
	var page strings.Builder
	renderSearchMarkdown(&page, search)
	for _, line := range []string{"| with quotes |", "| without quotes |", "| production | 41844 | 1 | 4 | 25 | 679 | 1021 | 0.010 | 0.207 |", "| this run |"} {
		if !strings.Contains(page.String(), line) {
			t.Errorf("the report lacks %q", line)
		}
	}
	if strings.Contains(page.String(), "part1") {
		t.Error("the report holds a searched word")
	}
}

func TestAProfileWithoutQuotesSendsNoneAndTheRecordSaysSo(t *testing.T) {
	input, err := readSearchProfile("testdata/mix/search-profile.json")
	if err != nil {
		t.Fatal(err)
	}
	pools := quotedSearchPools(5)
	s, r := &searchSampler{input: input, pools: pools, replaceMissing: true}, rand.New(rand.NewPCG(1, 2))
	for range 5000 {
		if d := s.draw(r, "every"); strings.Contains(d.Text, `"`) || strings.Contains(d.Text, " OR ") {
			t.Fatal("a profile of version 3 sent a search with quotes or OR")
		}
	}
	record := newSearchLedger(input).record(pools)
	if !strings.Contains(record.Qualification, "sends no search with quotes and none with OR") || record.Quotes != nil {
		t.Errorf("the record does not say that the load sends no quotes: %s", record.Qualification)
	}
}

func TestTheServerReadsAQuotedSearchAsAPhrase(t *testing.T) {
	c, _, pools := searchSeed(t)
	pools.Phrases = []searchPhrasePool{{searchPhraseCell: searchPhraseCell{Words: 2, All: 5, Phrase: 2}, Phrases: []searchPhrase{{Text: "queue pool"}}}}
	s := &searchSampler{input: quotedSearchInput(t), pools: pools, replaceMissing: true}
	d := s.drawQuoted(rand.New(rand.NewPCG(1, 1)), searchQuotedRow{Scope: "every", Kinds: "all", Parts: 1, Searches: 1})
	code, raw := editTestCall(t, c.handler, "GET", "/api/v1/search?"+d.query(true), "alice", nil)
	if code != http.StatusOK || !strings.Contains(string(raw), `"operators":["phrase"]`) {
		t.Fatalf("the server answered %d and read no phrase: %.300s", code, raw)
	}
	if hits, widened, ok := searchHitsOf(raw); !ok || hits == 0 || widened {
		t.Errorf("the answer gives %d hits, widened %t, read %t, want the titles that hold the phrase", hits, widened, ok)
	}
}
