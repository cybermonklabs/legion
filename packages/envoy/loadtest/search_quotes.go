package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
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
		`analyze loadtest_phrase_items`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return err
		}
	}
	texts, err := phraseTexts(ctx, tx)
	if err != nil {
		return err
	}
	r := rand.New(rand.NewPCG(7159, 7173))
	candidates, places := map[int][][]string{}, map[string]*wordPlaces{}
	for _, words := range sortedKeys(wanted) {
		candidates[words] = phraseCandidates(r, texts, words)
		for _, phrase := range candidates[words] {
			for _, word := range phrase {
				places[word] = &wordPlaces{}
			}
		}
	}
	began(fmt.Sprintf("read where the %d words of the quoted phrases stand in the sampled items", len(places)))
	items, err := readWordPlaces(ctx, tx, places)
	if err != nil {
		return err
	}
	p.PhraseItems = items
	for _, words := range sortedKeys(wanted) {
		began(fmt.Sprintf("count the items of phrases of %d words", words))
		for _, candidate := range candidates[words] {
			if len(wanted[words]) == 0 {
				break
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			everyWord, held := countPhrase(places, candidate)
			phrase := searchPhrase{Words: candidate, AllWordsClass: itemClass(everyWord, items, profile.Quotes.Limits), PhraseClass: itemClass(held, items, profile.Quotes.Limits)}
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
	return nil
}

type wordPlaces struct {
	items []int32
	ends  []int32
	at    []uint16
}

func (w *wordPlaces) positions(i int) []uint16 {
	if i == 0 {
		return w.at[:w.ends[0]]
	}
	return w.at[w.ends[i-1]:w.ends[i]]
}

func readWordPlaces(ctx context.Context, tx pgx.Tx, places map[string]*wordPlaces) (int64, error) {
	rows, err := tx.Query(ctx, `select tsvectorsend(search) from loadtest_phrase_items`)
	if err != nil {
		return 0, err
	}
	var sent []byte
	var item int32
	_, err = pgx.ForEachRow(rows, []any{&sent}, func() error {
		err := addWordPlaces(places, item, sent)
		item++
		return err
	})
	return int64(item), err
}

var errWordVector = errors.New("an item's word vector ends before its last word")

func addWordPlaces(places map[string]*wordPlaces, item int32, sent []byte) error {
	if len(sent) < 4 {
		return errWordVector
	}
	words, rest := binary.BigEndian.Uint32(sent), sent[4:]
	for range words {
		end := bytes.IndexByte(rest, 0)
		if end < 0 || len(rest) < end+3 {
			return errWordVector
		}
		held, positions := places[string(rest[:end])], int(binary.BigEndian.Uint16(rest[end+1:]))
		if rest = rest[end+3:]; len(rest) < 2*positions {
			return errWordVector
		}
		if held != nil {
			for i := range positions {
				held.at = append(held.at, binary.BigEndian.Uint16(rest[2*i:])&0x3fff)
			}
			held.items, held.ends = append(held.items, item), append(held.ends, int32(len(held.at)))
		}
		rest = rest[2*positions:]
	}
	return nil
}

func countPhrase(places map[string]*wordPlaces, words []string) (everyWord, phrase int64) {
	held, at := make([]*wordPlaces, len(words)), make([]int, len(words))
	for i, word := range words {
		held[i] = places[word]
	}
	for first, item := range held[0].items {
		at[0] = first
		if !everyWordStands(held, at, item) {
			continue
		}
		everyWord++
		if wordsStandInOrder(held, at) {
			phrase++
		}
	}
	return everyWord, phrase
}

func everyWordStands(held []*wordPlaces, at []int, item int32) bool {
	for i := 1; i < len(held); i++ {
		items := held[i].items
		for at[i] < len(items) && items[at[i]] < item {
			at[i]++
		}
		if at[i] == len(items) || items[at[i]] != item {
			return false
		}
	}
	return true
}

func wordsStandInOrder(held []*wordPlaces, at []int) bool {
	for _, start := range held[0].positions(at[0]) {
		next := 1
		for next < len(held) && slices.Contains(held[next].positions(at[next]), start+uint16(next)) {
			next++
		}
		if next == len(held) {
			return true
		}
	}
	return false
}

func itemClass(n, items int64, limits []float64) int {
	class := 1
	for _, limit := range limits {
		if float64(n)/float64(items) >= limit {
			class++
		}
	}
	return class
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
