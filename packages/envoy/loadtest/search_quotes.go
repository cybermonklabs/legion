package main

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	searchQuotesOrOR       = "quotes or OR"
	searchPhraseItems      = 200_000
	searchPhraseTexts      = 4_000
	searchPhraseCandidates = 1_200
	searchPhraseChunk      = 40
	searchPhrasesPerCell   = 40
	searchRepeatsHeld      = 100_000
)

type searchQuoteRow struct {
	Scope        string `json:"scope"`
	Kinds        string `json:"kinds"`
	Parts        int    `json:"parts"`
	OR           bool   `json:"or"`
	WordsOutside int    `json:"words_outside"`
	Class        int    `json:"heaviest_word_class"`
	Searches     int    `json:"searches"`
}

type searchQuotePart struct {
	Words         int `json:"words"`
	AllWordsClass int `json:"all_words_class"`
	PhraseClass   int `json:"phrase_class"`
	Parts         int `json:"parts"`
}

type searchQuotes struct {
	Searches []searchQuoteRow  `json:"searches"`
	Limits   []float64         `json:"class_limits_as_share_of_all_items"`
	Parts    []searchQuotePart `json:"parts"`
}

type searchRepeats struct {
	WithinMinutes float64 `json:"within_minutes"`
	Share         float64 `json:"share"`
}

type searchPhrase struct {
	Words         []string
	AllWordsClass int
	PhraseClass   int
}

func (p searchPhrase) text() string { return `"` + strings.Join(p.Words, " ") + `"` }

func (q *searchQuotes) searches() (sum int) {
	if q == nil {
		return 0
	}
	for _, row := range q.Searches {
		sum += row.Searches
	}
	return sum
}

func (q *searchQuotes) check() error {
	if len(q.Searches) == 0 || len(q.Parts) == 0 {
		return fmt.Errorf("quotes needs searches and parts")
	}
	if err := checkClassLimits(q.Limits); err != nil {
		return fmt.Errorf("quotes: %w", err)
	}
	for _, row := range q.Searches {
		if row.Scope != "every" && row.Scope != "one" || row.Kinds != "all" && row.Kinds != "some" {
			return fmt.Errorf("unknown scope %q or kinds %q of a search with quotes or an OR", row.Scope, row.Kinds)
		}
		if row.Searches <= 0 || row.Parts < 0 || row.WordsOutside < 0 || row.Parts+row.WordsOutside > 64 {
			return fmt.Errorf("invalid searches, parts or words outside of a search with quotes or an OR")
		}
		if row.Class < 0 || row.Class > searchWordClasses || (row.Class == 0) != (row.WordsOutside == 0) {
			return fmt.Errorf("heaviest word class %d with %d words outside the quotes", row.Class, row.WordsOutside)
		}
		if row.Parts == 0 && !row.OR {
			return fmt.Errorf("a search with no quoted part needs an OR")
		}
		if row.OR && row.pieces() < 2 {
			return fmt.Errorf("an OR needs two pieces to join, and %d parts with %d words outside give %d", row.Parts, row.WordsOutside, row.pieces())
		}
	}
	for _, part := range q.Parts {
		if part.Parts <= 0 || part.Words < 1 || part.Words > 16 || part.AllWordsClass < 1 || part.AllWordsClass > searchWordClasses ||
			part.PhraseClass < 1 || part.PhraseClass > part.AllWordsClass {
			return fmt.Errorf("invalid quoted part of %d words, class %d of all words, class %d of the phrase", part.Words, part.AllWordsClass, part.PhraseClass)
		}
	}
	return nil
}

func (r searchQuoteRow) pieces() int {
	switch {
	case r.Parts == 0:
		return r.WordsOutside
	case r.WordsOutside > 0:
		return r.Parts + 1
	}
	return r.Parts
}

func (r *searchRepeats) check() error {
	if r.Share <= 0 || r.Share >= 1 || r.WithinMinutes <= 0 || r.WithinMinutes > 60 {
		return fmt.Errorf("repeats needs a share between 0 and 1 and between 0 and 60 minutes")
	}
	return nil
}

func (s *searchSampler) drawQuotes(r *rand.Rand, scope string) searchDraw {
	rows := s.input.Profile.Quotes.Searches
	weights := make([]float64, len(rows))
	for i, row := range rows {
		if row.Scope == scope {
			weights[i] = float64(row.Searches)
		}
	}
	return s.fillQuotes(r, rows[pickSearchWeight(r, weights)])
}

func (s *searchSampler) fillQuotes(r *rand.Rand, row searchQuoteRow) searchDraw {
	out := searchDraw{searchCell: searchCell{Scope: row.Scope, Form: searchQuotesOrOR, Class: row.Class}, Kinds: row.Kinds, Quotes: &row, ActualClass: row.Class}
	if s.pools == nil {
		return out
	}
	if !s.drawProject(r, &out) {
		return out
	}
	var used []string
	var pieces []string
	for range row.Parts {
		phrase, replaced := s.phrase(r, used)
		if phrase == nil {
			out.Missing = "the copy holds no phrase of a quoted part's number of words and classes"
			return out
		}
		if replaced {
			out.Replaced = joinSearchReplacement(out.Replaced, "the copy holds no phrase of a quoted part's number of words and classes")
		}
		out.Phrases = append(out.Phrases, *phrase)
		used = append(used, phrase.Words...)
		pieces = append(pieces, phrase.text())
	}
	words, missing := s.wordsOutside(r, row, used)
	if missing != "" {
		out.Missing = missing
		return out
	}
	join := " "
	if row.OR {
		join = " OR "
	}
	if row.Parts == 0 {
		pieces = words
	} else if len(words) > 0 {
		pieces = append(pieces, strings.Join(words, " "))
	}
	out.Text = strings.Join(pieces, join)
	out.boundText()
	return out
}

func (s *searchSampler) wordsOutside(r *rand.Rand, row searchQuoteRow, used []string) (words []string, missing string) {
	if row.WordsOutside == 0 {
		return nil, ""
	}
	heaviest := s.pools.word(r, row.Class, used)
	if heaviest == "" {
		return nil, "the copy holds no word of the heaviest-word class"
	}
	words, used = append(words, heaviest), append(used, heaviest)
	weights := s.input.Profile.otherWeights(searchCell{Scope: row.Scope, Form: "words", Words: row.WordsOutside, Class: row.Class})
	if weights == [searchWordClasses]float64{} {
		for i := range row.Class {
			weights[i] = float64(len(s.pools.Terms[i]))
		}
	}
	for range row.WordsOutside - 1 {
		word, _ := s.otherWord(r, pickSearchWeight(r, weights[:])+1, row.Class, used)
		if word == "" {
			return nil, "the copy holds no unused word of an other word's class"
		}
		words, used = append(words, word), append(used, word)
	}
	return words, ""
}

func (s *searchSampler) phrase(r *rand.Rand, used []string) (phrase *searchPhrase, replaced bool) {
	parts := s.input.Profile.Quotes.Parts
	weights := make([]float64, len(parts))
	for i, part := range parts {
		weights[i] = float64(part.Parts)
	}
	wanted := parts[pickSearchWeight(r, weights)]
	if phrase = s.pools.phraseOf(r, wanted, used); phrase != nil || !s.replaceMissing {
		return phrase, false
	}
	distance := func(p searchPhrase) int {
		return 100*max(len(p.Words)-wanted.Words, wanted.Words-len(p.Words)) +
			max(p.AllWordsClass-wanted.AllWordsClass, wanted.AllWordsClass-p.AllWordsClass) +
			max(p.PhraseClass-wanted.PhraseClass, wanted.PhraseClass-p.PhraseClass)
	}
	nearest := math.MaxInt
	for i := range s.pools.Phrases {
		if at := distance(s.pools.Phrases[i]); at < nearest {
			phrase, nearest = &s.pools.Phrases[i], at
		}
	}
	return phrase, phrase != nil
}

func (p *searchPools) phraseOf(r *rand.Rand, part searchQuotePart, used []string) *searchPhrase {
	if part.Words == 1 {
		word := unusedWord(r, p.QuotedTerms[part.AllWordsClass-1], used)
		if word == "" {
			return nil
		}
		return &searchPhrase{Words: []string{word}, AllWordsClass: part.AllWordsClass, PhraseClass: part.PhraseClass}
	}
	var held []int
	for i, phrase := range p.Phrases {
		if len(phrase.Words) == part.Words && phrase.AllWordsClass == part.AllWordsClass && phrase.PhraseClass == part.PhraseClass {
			held = append(held, i)
		}
	}
	if len(held) == 0 {
		return nil
	}
	return &p.Phrases[held[r.IntN(len(held))]]
}

var (
	searchPhraseWord = regexp.MustCompile(`^[a-z]+$`)
	searchQuotedText = regexp.MustCompile(`"[^"]*"`)
)

func (p *searchPools) pickPhrases(ctx context.Context, tx pgx.Tx, profile searchProfile, began func(step string)) error {
	wanted := map[int]map[[2]int]int{}
	for _, part := range profile.Quotes.Parts {
		if part.Words < 2 {
			continue
		}
		if wanted[part.Words] == nil {
			wanted[part.Words] = map[[2]int]int{}
		}
		wanted[part.Words][[2]int{part.AllWordsClass, part.PhraseClass}] = searchPhrasesPerCell
	}
	began("take a sample of the items for the quoted phrases")
	share := min(100, 100*float64(searchPhraseItems)/float64(p.Items))
	for _, statement := range []string{
		fmt.Sprintf(`create temporary table loadtest_phrase_items on commit drop as
			select row_number() over () as at, s.search from public.search_items s tablesample system (%g) repeatable (7159)
			where s.project_key is not null and length(s.search) > 0`, share),
		`create index on loadtest_phrase_items using gin (search)`,
		`analyze loadtest_phrase_items`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return err
		}
	}
	var items int64
	if err := tx.QueryRow(ctx, `select count(*) from loadtest_phrase_items`).Scan(&items); err != nil {
		return err
	}
	texts, err := phraseTexts(ctx, tx)
	if err != nil {
		return err
	}
	p.PhraseItems = items
	r := rand.New(rand.NewPCG(7159, 7173))
	for _, words := range sortedKeys(wanted) {
		began(fmt.Sprintf("count the items of phrases of %d words", words))
		candidates := phraseCandidates(r, texts, words)
		for len(candidates) > 0 && len(wanted[words]) > 0 {
			chunk := candidates[:min(searchPhraseChunk, len(candidates))]
			candidates = candidates[len(chunk):]
			counted, err := countPhrases(ctx, tx, chunk, items, profile.Quotes.Limits)
			if err != nil {
				return err
			}
			for _, phrase := range counted {
				cell := [2]int{phrase.AllWordsClass, phrase.PhraseClass}
				left, asked := wanted[words][cell]
				if !asked {
					continue
				}
				if left == 1 {
					delete(wanted[words], cell)
				} else {
					wanted[words][cell] = left - 1
				}
				p.Phrases = append(p.Phrases, phrase)
				p.Bytes += int64(24 + len(phrase.text()))
			}
		}
	}
	return nil
}

func phraseTexts(ctx context.Context, tx pgx.Tx) (texts [][]string, err error) {
	rows, err := tx.Query(ctx, `with texts as (
		select at, search from loadtest_phrase_items order by md5(at::text) limit $1
	), words as (
		select t.at, u.lexeme, p.pos from texts t cross join lateral unnest(t.search) u(lexeme, positions, weights) cross join lateral unnest(u.positions) p(pos)
	), stable as (
		select distinct lexeme from words where lexeme ~ '^[a-z]+$' and tsvector_to_array(to_tsvector('pg_catalog.english', lexeme)) = array[lexeme]
	)
	select w.at, w.pos::int, case when count(*) = 1 then coalesce(max(s.lexeme), '') else '' end
	from words w left join stable s using (lexeme) group by w.at, w.pos order by w.at, w.pos`, searchPhraseTexts)
	if err != nil {
		return nil, err
	}
	var at, pos, lastAt, lastPos int
	var word string
	_, err = pgx.ForEachRow(rows, []any{&at, &pos, &word}, func() error {
		if len(texts) == 0 || at != lastAt || pos != lastPos+1 || word == "" || texts[len(texts)-1] == nil {
			texts = append(texts, nil)
		}
		if word != "" {
			texts[len(texts)-1] = append(texts[len(texts)-1], word)
		}
		lastAt, lastPos = at, pos
		return nil
	})
	return texts, err
}

func phraseCandidates(r *rand.Rand, texts [][]string, words int) (out [][]string) {
	seen := map[string]bool{}
	var starts [][2]int
	for i, text := range texts {
		for from := 0; from+words <= len(text); from++ {
			starts = append(starts, [2]int{i, from})
		}
	}
	r.Shuffle(len(starts), func(i, j int) { starts[i], starts[j] = starts[j], starts[i] })
	for _, at := range starts {
		phrase := texts[at[0]][at[1] : at[1]+words]
		key := strings.Join(phrase, " ")
		if seen[key] || !searchPhraseWord.MatchString(strings.ReplaceAll(key, " ", "")) {
			continue
		}
		seen[key] = true
		if out = append(out, phrase); len(out) == searchPhraseCandidates {
			break
		}
	}
	return out
}

func countPhrases(ctx context.Context, tx pgx.Tx, phrases [][]string, items int64, limits []float64) (out []searchPhrase, err error) {
	all, adjacent := make([]string, len(phrases)), make([]string, len(phrases))
	for i, phrase := range phrases {
		all[i], adjacent[i] = strings.Join(phrase, " & "), strings.Join(phrase, " <-> ")
	}
	rows, err := tx.Query(ctx, `select q.at::int, c.every_word, c.phrase
		from unnest($1::text[], $2::text[]) with ordinality q(every_word, phrase, at)
		cross join lateral (
			select count(*) as every_word, count(*) filter (where i.search @@ q.phrase::tsquery) as phrase
			from loadtest_phrase_items i where i.search @@ q.every_word::tsquery
		) c order by q.at`, all, adjacent)
	if err != nil {
		return nil, err
	}
	class := func(n int64) int {
		class := 1
		for _, limit := range limits {
			if float64(n)/float64(items) >= limit {
				class++
			}
		}
		return class
	}
	var at int
	var everyWord, phrase int64
	_, err = pgx.ForEachRow(rows, []any{&at, &everyWord, &phrase}, func() error {
		out = append(out, searchPhrase{Words: phrases[at-1], AllWordsClass: class(everyWord), PhraseClass: class(phrase)})
		return nil
	})
	return out, err
}

type sentSearch struct {
	at   time.Time
	draw searchDraw
}

type searchMemory struct {
	mu   sync.Mutex
	now  func() time.Time
	sent map[[2]string][]sentSearch
}

func (m *searchMemory) repeat(r *rand.Rand, repeats *searchRepeats, scope, arm string) *searchDraw {
	if m == nil || repeats == nil || r.Float64() >= repeats.Share {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	key := [2]string{scope, arm}
	oldest := m.now().Add(-time.Duration(repeats.WithinMinutes * float64(time.Minute)))
	sent := m.sent[key]
	from, _ := slices.BinarySearchFunc(sent, oldest, func(s sentSearch, at time.Time) int { return s.at.Compare(at) })
	if len(sent) == from {
		delete(m.sent, key)
		return nil
	}
	m.sent[key] = sent[from:]
	draw := sent[from+r.IntN(len(sent)-from)].draw
	draw.Repeat = true
	return &draw
}

func (m *searchMemory) keep(repeats *searchRepeats, draw searchDraw, arm string) {
	if m == nil || repeats == nil || draw.Missing != "" || draw.Repeat {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sent == nil {
		m.sent = map[[2]string][]sentSearch{}
	}
	key := [2]string{draw.Scope, arm}
	m.sent[key] = append(m.sent[key], sentSearch{at: m.now(), draw: draw})
	if len(m.sent[key]) > searchRepeatsHeld {
		m.sent[key] = slices.Clone(m.sent[key][len(m.sent[key])/2:])
	}
}
