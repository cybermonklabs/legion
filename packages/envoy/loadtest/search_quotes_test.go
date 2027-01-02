package main

import (
	"context"
	"math"
	"math/rand/v2"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func quotedProfile(t *testing.T) *searchProfileInput {
	t.Helper()
	input, err := readSearchProfile("testdata/mix/search-profile.json")
	if err != nil {
		t.Fatal(err)
	}
	p := input.Profile
	p.Version, p.Repeats = 4, &searchRepeats{WithinMinutes: 10, Share: .2}
	p.Quotes = &searchQuotes{Limits: []float64{.02, .05, .1, .4}, Searches: []searchQuoteRow{
		{Scope: "every", Kinds: "all", Parts: 1, Searches: 1000},
		{Scope: "every", Kinds: "some", Parts: 2, OR: true, Searches: 500},
		{Scope: "one", Kinds: "all", Parts: 1, WordsOutside: 2, Class: 3, Searches: 400},
		{Scope: "one", Kinds: "all", OR: true, WordsOutside: 2, Class: 4, Searches: 100},
	}, Parts: []searchQuotePart{
		{Words: 1, AllWordsClass: 2, PhraseClass: 2, Parts: 5},
		{Words: 2, AllWordsClass: 3, PhraseClass: 3, Parts: 3},
		{Words: 3, AllWordsClass: 4, PhraseClass: 4, Parts: 2},
	}}
	p.Sample += p.Quotes.searches()
	input.Profile = p
	if err := p.check(); err != nil {
		t.Fatal(err)
	}
	return input
}

func madeQuotedPools() *searchPools {
	p := &searchPools{Items: 1000, Projects: []searchProjectPool{{Key: "ONLY", Items: 990}, {Key: "SMALL", Items: 10}, {Key: "EMPTY"}}, Phrases: []searchPhrase{
		{Words: []string{"alpha", "beta"}, AllWordsClass: 3, PhraseClass: 3},
		{Words: []string{"gamma", "delta", "epsilon"}, AllWordsClass: 4, PhraseClass: 4},
	}}
	for class := range p.Terms {
		for i := range 30 {
			p.Terms[class] = append(p.Terms[class], "term"+string(rune('a'+class))+string(rune('a'+i%26))+string(rune('a'+i/26)))
		}
		for i := range 3 {
			p.QuotedTerms[class] = append(p.QuotedTerms[class], "quoted"+string(rune('a'+class))+string(rune('a'+i)))
		}
		p.Projects[0].Keys[class] = []searchKey{{Text: "ONLY-1", Class: class + 1, Lexemes: []string{"only-1"}}}
		p.Projects[0].KeyCounts[class] = 1
	}
	return p
}

func TestSearchQuotesKeepTheProfilesSharesAndForm(t *testing.T) {
	t.Parallel()
	input := quotedProfile(t)
	sampler := &searchSampler{input: input, pools: madeQuotedPools()}
	ledger := newSearchLedger(input)
	r := rand.New(rand.NewPCG(7159, 7173))
	const draws = 20_000
	for _, scope := range []string{"every", "one"} {
		quoted, plain := input.Profile.scopeSearches(scope)
		got := 0
		for range draws {
			d := sampler.draw(r, scope)
			ledger.observe(&d, false)
			if d.Form != searchQuotesOrOR {
				continue
			}
			if got++; d.Missing != "" {
				t.Fatalf("a search with quotes stays unsent: %+v", d)
			}
			if n := strings.Count(d.Text, `"`); n != 2*d.Quotes.Parts || len(d.Phrases) != d.Quotes.Parts {
				t.Fatalf("%q has %d quotation marks and %d phrases for %d parts", d.Text, n, len(d.Phrases), d.Quotes.Parts)
			}
			if joined := strings.Count(d.Text, " OR "); d.Quotes.OR && joined != d.Quotes.pieces()-1 || !d.Quotes.OR && joined != 0 {
				t.Fatalf("%q joins %d times with OR, for the row %+v", d.Text, joined, *d.Quotes)
			}
			outside := strings.Fields(strings.ReplaceAll(searchQuotedText.ReplaceAllString(d.Text, " "), " OR ", " "))
			if outside = slices.DeleteFunc(outside, func(word string) bool { return word == "OR" }); len(outside) != d.Quotes.WordsOutside {
				t.Fatalf("%q has the words %q outside its quotes, want %d", d.Text, outside, d.Quotes.WordsOutside)
			}
			q, err := url.ParseQuery(d.query(true))
			if err != nil || q.Get("q") != d.Text || q.Get("project") != d.Project || (q.Get("kind") == "issue") != (d.Kinds == "some") {
				t.Fatalf("the query %v of %+v: %v", q, d, err)
			}
		}
		if want := quoted / (quoted + plain); math.Abs(float64(got)/draws-want) > .01 {
			t.Errorf("scope %s: %.4f of the searches have quotes or an OR, want %.4f", scope, float64(got)/draws, want)
		}
	}
	record := ledger.record(sampler.pools)
	shares := map[string]float64{}
	for _, row := range record.Counts {
		if row.Dimension == "form" {
			shares[row.Value] = row.ProductionShare
		}
	}
	if want := float64(input.Profile.Quotes.searches()) / float64(input.Profile.Sample); math.Abs(shares[searchQuotesOrOR]-want) > 1e-9 {
		t.Errorf("the record gives the searches with quotes the production share %f, want %f", shares[searchQuotesOrOR], want)
	}
}

func TestSearchQuotesRefuseAProfileThatContradictsItself(t *testing.T) {
	t.Parallel()
	for name, spoil := range map[string]func(p *searchProfile){
		"version 3 with quotes":           func(p *searchProfile) { p.Version = 3 },
		"version 4 without quotes":        func(p *searchProfile) { p.Sample -= p.Quotes.searches(); p.Quotes = nil },
		"another sum":                     func(p *searchProfile) { p.Sample++ },
		"an OR of one piece":              func(p *searchProfile) { p.Quotes.Searches[1].Parts = 1 },
		"no part and no OR":               func(p *searchProfile) { p.Quotes.Searches[3].OR = false },
		"words outside without a class":   func(p *searchProfile) { p.Quotes.Searches[2].Class = 0 },
		"a phrase in more items than all": func(p *searchProfile) { p.Quotes.Parts[1].PhraseClass = 4 },
		"class limits that fall":          func(p *searchProfile) { p.Quotes.Limits = []float64{.1, .3, .2, .4} },
		"every search repeated":           func(p *searchProfile) { p.Repeats = &searchRepeats{WithinMinutes: 10, Share: 1} },
	} {
		p := quotedProfile(t).Profile
		spoil(&p)
		if err := p.check(); err == nil {
			t.Errorf("%s: the profile is taken", name)
		}
	}
}

func TestSearchPhrasesOfTheCopyHoldTheirClassesAndAreFound(t *testing.T) {
	c, _, _ := searchSeed(t)
	input := quotedProfile(t)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, c.url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	input.Profile.Quotes.Parts = nil
	for words := 2; words <= 3; words++ {
		for all := 1; all <= searchWordClasses; all++ {
			for phrase := 1; phrase <= all; phrase++ {
				input.Profile.Quotes.Parts = append(input.Profile.Quotes.Parts, searchQuotePart{Words: words, AllWordsClass: all, PhraseClass: phrase, Parts: 1})
			}
		}
	}
	pools, err := loadSearchPools(ctx, conn, input.Profile, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if len(pools.Phrases) == 0 {
		t.Fatal("the copy gave no phrase")
	}
	cells := map[[3]int]int{}
	for _, phrase := range pools.Phrases {
		var items, all, held int64
		if err := conn.QueryRow(ctx, `select count(*), count(*) filter (where search @@ $1::tsquery), count(*) filter (where search @@ phraseto_tsquery('english', $2))
			from search_items where project_key is not null and length(search) > 0`, strings.Join(phrase.Words, " & "), strings.Join(phrase.Words, " ")).Scan(&items, &all, &held); err != nil {
			t.Fatal(err)
		}
		class := func(n int64) int {
			at := 1
			for _, limit := range input.Profile.Quotes.Limits {
				if float64(n)/float64(items) >= limit {
					at++
				}
			}
			return at
		}
		if held == 0 || class(all) != phrase.AllWordsClass || class(held) != phrase.PhraseClass {
			t.Fatalf("the phrase %q stands in %d items and its words in %d of %d, classes %d and %d, recorded %d and %d", phrase.Words, held, all, items, class(held), class(all), phrase.PhraseClass, phrase.AllWordsClass)
		}
		cells[[3]int{len(phrase.Words), phrase.AllWordsClass, phrase.PhraseClass}]++
	}
	t.Logf("%d phrases in the cells %v from %d items", len(pools.Phrases), cells, pools.PhraseItems)
	one := searchDraw{Text: pools.Phrases[0].text()}
	code, answer := editTestCall(t, c.handler, "GET", "/api/v1/search?"+one.query(true), "alice", nil)
	if code != 200 || !strings.Contains(string(answer), `"id"`) && !strings.Contains(string(answer), `"key"`) {
		t.Fatalf("the phrase %s answers %d: %.300s", one.Text, code, answer)
	}
}

func TestSearchRepeatsComeFromTheMinutesBefore(t *testing.T) {
	t.Parallel()
	at := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	memory := &searchMemory{now: func() time.Time { return at }}
	repeats := &searchRepeats{WithinMinutes: 10, Share: .2}
	r := rand.New(rand.NewPCG(3, 5))
	sent := map[string]time.Time{}
	again := 0
	const draws = 20_000
	for i := range draws {
		at = at.Add(500 * time.Millisecond)
		if d := memory.repeat(r, repeats, "every", "keyword"); d != nil {
			again++
			if first, held := sent[d.Text]; !held || at.Sub(first) > 10*time.Minute || !d.Repeat {
				t.Fatalf("the repeat %q of %s was sent first at %s (%t)", d.Text, at, first, held)
			}
			continue
		}
		d := searchDraw{searchCell: searchCell{Scope: "every"}, Text: "search " + time.Duration(i).String()}
		sent[d.Text] = at
		memory.keep(repeats, d, "keyword")
	}
	if share := float64(again) / draws; math.Abs(share-.2) > .01 {
		t.Errorf("%.4f of the searches repeat one, want 0.2", share)
	}
	at = at.Add(time.Hour)
	for range 100 {
		if d := memory.repeat(r, repeats, "every", "keyword"); d != nil {
			t.Fatalf("a search of an hour before is repeated: %+v", d)
		}
		if d := memory.repeat(r, repeats, "one", "keyword"); d != nil {
			t.Fatalf("a search of another scope is repeated: %+v", d)
		}
	}
}

func TestSearchTimesStandForEachKindOfSearch(t *testing.T) {
	t.Parallel()
	ledger := newSearchLedger(quotedProfile(t))
	for i := 1; i <= 100; i++ {
		took := time.Duration(i) * time.Millisecond
		ledger.answered(&searchDraw{searchCell: searchCell{Form: searchQuotesOrOR}, KeywordsOnly: true}, took)
		ledger.answered(&searchDraw{searchCell: searchCell{Form: searchKeyAlone}}, 10*took)
	}
	got := ledger.record(nil).Times
	want := []searchKindTimes{
		{searchKeyAlone, searchArmMeaning, 100, 500, 950, 990},
		{searchKeyAlone, searchArmBoth, 100, 500, 950, 990},
		{searchQuotesOrOR, searchArmKeywords, 100, 50, 95, 99},
		{searchQuotesOrOR, searchArmBoth, 100, 50, 95, 99},
		{"all", searchArmKeywords, 100, 50, 95, 99},
		{"all", searchArmMeaning, 100, 500, 950, 990},
		{"all", searchArmBoth, 200, 91, 900, 980},
	}
	if !slices.Equal(got, want) {
		t.Errorf("the times by kind are\n%+v, want\n%+v", got, want)
	}
}
