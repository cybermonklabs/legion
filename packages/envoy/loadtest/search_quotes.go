package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	searchFormQuotes = "with quotes or OR"

	searchQuotePartsMost  = 5
	searchPhraseWordsMost = 8

	searchPhraseTexts  = 20000
	searchPhraseSlice  = 20000
	searchPhraseSlices = 10
	// With fewer samples, phrases of the two smallest sizes are often taken for one another. The larger
	// sizes, which cost the most, come out right from one sample.
	searchPhraseSlicesFew = 3
	searchPhraseBound     = 20 * time.Minute
	searchPhraseLetters   = 120

	searchPhraseControl = 50
	// The rows that an exact count reads grow with the copy, and their vectors can lie on disk.
	searchPhraseControlBound = 5 * time.Minute
	// An exact count reads the search vector of each row that holds all the words. Above this class
	// those are a large part of the texts that the load is to find on disk.
	searchPhraseControlClass = 3

	// searchTimeoutCode is the server's answer to a search that ran past its 15 s.
	searchTimeoutCode = "SEARCH_TIMEOUT"
)

// searchQuotes are the searches of a profile that have a part in quotes or an OR. The profile's other
// tables leave them out. A search with five parts stands for one with five or more, and a part of eight
// words for one of eight or more.
type searchQuotes struct {
	Searches []searchQuotedRow `json:"searches"`
	Limits   []float64         `json:"class_limits_as_share_of_all_items"`
	Parts    []searchPhraseRow `json:"parts"`
	Hits     *searchHits       `json:"phrase_hits,omitempty"`
}

type searchQuotedRow struct {
	Scope    string `json:"scope"`
	Kinds    string `json:"kinds"`
	Parts    int    `json:"parts"`
	Or       bool   `json:"or"`
	Outside  int    `json:"words_outside"`
	Class    int    `json:"heaviest_word_class,omitempty"`
	Searches int    `json:"searches"`
}

func (row searchQuotedRow) pieces() int {
	if row.Parts == 0 {
		return row.Outside
	}
	return row.Parts + min(row.Outside, 1)
}

// searchPhraseCell is a kind of quoted part: its runs of letters and digits, and the classes of the rows
// that hold all its words and of the rows that hold them as the phrase. The second class is 0 where the
// profile does not give it.
type searchPhraseCell struct {
	Words  int `json:"words"`
	All    int `json:"all_words_class"`
	Phrase int `json:"phrase_class,omitempty"`
}

// distance puts the rows that hold all the words first, since the server reads them to find the phrase. A
// single word never stands for a phrase while there is one: no order of words is tested for it.
func (c searchPhraseCell) distance(other searchPhraseCell) int {
	apart := func(a, b int) int { return max(a-b, b-a) }
	far := 100*apart(c.All, other.All) + 10*apart(c.Words, other.Words) + apart(c.Phrase, other.Phrase)
	if (c.Words == 1) != (other.Words == 1) {
		far += 1000
	}
	return far
}

type searchPhraseRow struct {
	searchPhraseCell
	Parts int `json:"parts"`
}

// searchHits are the hits of the searches with a phrase of two or more words, at 10, 25, 50, 75 and 90%
// of them.
type searchHits struct {
	Searches   int64     `json:"searches"`
	At         []float64 `json:"hits_at"`
	WithoutHit float64   `json:"without_hit"`
	Widened    float64   `json:"widened"`
}

func searchQuantiles(counts []float64) []float64 {
	slices.Sort(counts)
	return []float64{pct(counts, 10), pct(counts, 25), pct(counts, 50), pct(counts, 75), pct(counts, 90)}
}

func checkSearchClassLimits(limits []float64) error {
	if len(limits) != searchWordClasses-1 {
		return errors.New("four class limits are required")
	}
	for i, v := range limits {
		if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 || v >= 1 || (i > 0 && v <= limits[i-1]) {
			return fmt.Errorf("invalid class limit %g", v)
		}
	}
	return nil
}

func searchClassOf(share float64, limits []float64) int {
	class := 1
	for _, limit := range limits {
		if share >= limit {
			class++
		}
	}
	return class
}

func (q searchQuotes) check() error {
	if err := checkSearchClassLimits(q.Limits); err != nil {
		return err
	}
	if len(q.Searches) == 0 || len(q.Parts) == 0 {
		return errors.New("searches and parts are required")
	}
	for _, row := range q.Searches {
		switch {
		case row.Scope != "every" && row.Scope != "one" || row.Kinds != "all" && row.Kinds != "some":
			return fmt.Errorf("unknown scope %q or kinds %q", row.Scope, row.Kinds)
		case row.Parts < 0 || row.Parts > searchQuotePartsMost || row.Outside < 0 || row.Outside > 16 || row.Searches <= 0:
			return fmt.Errorf("invalid number in a row of %d parts, %d words outside and %d searches", row.Parts, row.Outside, row.Searches)
		case row.Class < 0 || row.Class > searchWordClasses || (row.Outside == 0) != (row.Class == 0):
			return fmt.Errorf("heaviest_word_class %d with %d words outside the quotes", row.Class, row.Outside)
		case row.Parts == 0 && !row.Or:
			return errors.New("a search with neither quotes nor OR belongs in mix")
		case row.Or && row.pieces() < 2:
			return fmt.Errorf("an OR stands between two pieces, and a row of %d parts and %d words outside has fewer", row.Parts, row.Outside)
		}
	}
	for _, row := range q.Parts {
		switch {
		case row.Words < 1 || row.Words > searchPhraseWordsMost || row.Parts <= 0 || row.All < 1 || row.All > searchWordClasses || row.Phrase < 0:
			return fmt.Errorf("invalid part of %d words in the classes %d and %d, with %d parts", row.Words, row.All, row.Phrase, row.Parts)
		case (row.Phrase > 0) != q.givesPhraseClass():
			return errors.New("phrase_class is missing in some parts and not in all")
		case row.Phrase > row.All || q.givesPhraseClass() && row.Words == 1 && row.Phrase != row.All:
			return fmt.Errorf("phrase_class %d of %d words with all_words_class %d", row.Phrase, row.Words, row.All)
		}
	}
	if q.Hits != nil && (len(q.Hits.At) != len(searchQuantiles(nil)) || !slices.IsSorted(q.Hits.At)) {
		return errors.New("phrase_hits.hits_at is not five rising counts")
	}
	return nil
}

func (q searchQuotes) givesPhraseClass() bool { return q.Parts[0].Phrase > 0 }

// cellOf classes a phrase by the shares of the rows that hold all its words and that hold the phrase.
func (q searchQuotes) cellOf(words int, all, phrase float64) searchPhraseCell {
	cell := searchPhraseCell{Words: words, All: searchClassOf(all, q.Limits)}
	if q.givesPhraseClass() {
		cell.Phrase = searchClassOf(phrase, q.Limits)
	}
	return cell
}

func (q searchQuotes) searches(scope string) (n int) {
	for _, row := range q.Searches {
		if row.Scope == scope {
			n += row.Searches
		}
	}
	return n
}

func (q searchQuotes) pickPart(r *rand.Rand) searchPhraseCell {
	weights := make([]float64, len(q.Parts))
	for i, row := range q.Parts {
		weights[i] = float64(row.Parts)
	}
	return q.Parts[pickSearchWeight(r, weights)].searchPhraseCell
}

type searchPhrase struct {
	Text string
	Rows int64
}

type searchPhrasePool struct {
	searchPhraseCell
	Phrases []searchPhrase
}

// searchPhraseReading is what the preparation read of search_items for the phrases. Its bytes are those
// of the columns as they are stored. ListSHA256 covers the texts and classes of the phrases that can be
// sent, in their order: two runs with the same one send the same phrases.
type searchPhraseReading struct {
	Texts        int64   `json:"rows_cut"`
	TextBytes    int64   `json:"rows_cut_bytes"`
	Samples      int     `json:"samples_weighed"`
	Planned      int     `json:"samples_planned"`
	Rows         int64   `json:"rows_weighed"`
	RowBytes     int64   `json:"rows_weighed_bytes"`
	RowStandsFor float64 `json:"rows_of_the_copy_to_a_weighed_row"`
	Phrases      int     `json:"phrases"`
	ControlTaken int     `json:"control_phrases_planned"`
	Control      int     `json:"control_phrases"`
	ControlSame  int     `json:"control_phrases_in_the_sample_class"`
	ListSHA256   string  `json:"phrases_sha256"`
	Seconds      float64 `json:"seconds"`
}

var searchPhraseStretch = regexp.MustCompile(`[\pL\pN]+(?:[-._'/][\pL\pN]+)*(?: [\pL\pN]+(?:[-._'/][\pL\pN]+)*)*`)

type searchTextWord struct {
	text          string
	runs, stretch int
}

func searchTextWords(text string) (words []searchTextWord) {
	for i, stretch := range searchPhraseStretch.FindAllString(text, -1) {
		for word := range strings.SplitSeq(stretch, " ") {
			words = append(words, searchTextWord{text: word, runs: len(copyWords(word)), stretch: i})
		}
	}
	return words
}

// cutSearchPhrase gives neighbours of a text that hold length runs of letters and digits together, or "".
func cutSearchPhrase(r *rand.Rand, words []searchTextWord, length int) string {
	for range min(len(words), 8) {
		from := r.IntN(len(words))
		var phrase []string
		for runs, at := 0, from; runs < length && at < len(words) && words[at].stretch == words[from].stretch; at++ {
			runs += words[at].runs
			phrase = append(phrase, words[at].text)
			if text := strings.Join(phrase, " "); runs == length && len(text) <= searchPhraseLetters {
				return text
			}
		}
	}
	return ""
}

func holdsScrubWord(text string) bool {
	return slices.ContainsFunc(copyWords(strings.ToLower(text)), func(word string) bool { return slices.Contains(scrubWords, word) })
}

// samplePercent is the share of the pages that hold about that many rows.
func (p *searchPools) samplePercent(rows int64) float64 {
	return min(100, 100*float64(rows)/float64(p.Items))
}

// searchPhraseWord is a lexeme of a phrase and its place among the phrase's words, stop words counted.
type searchPhraseWord struct{ lexeme, place int }

// searchCutPhrase is a phrase cut out of a text, its lexemes with the rarest first, the place of its first
// one, and how many of the rows weighed hold them all and hold them as the phrase.
type searchCutPhrase struct {
	text, row   string
	words       []searchPhraseWord
	first       int
	inItsRow    bool
	found       bool
	all, phrase int64
}

// searchPhraseScale finds the phrases that a row holds, as the server's tsvector @@ tsquery does. In SQL
// each of the thousands of phrases that share a word with a row would be a tsquery of its own.
type searchPhraseScale struct {
	lexemes  map[string]int
	phrases  []searchCutPhrase
	byRarest [][]int
	byPair   map[uint64][]int
	widest   int
	here     []bool
	at       [][]int
	end      int
}

// searchPhrasePlaces is one more than the last place that a tsvector holds.
const searchPhrasePlaces = 1 << 14

func searchPhrasePair(first, second, apart int) uint64 {
	return uint64(first)<<32 | uint64(second)<<8 | uint64(apart)
}

func (s *searchPhraseScale) lay(vector pgtype.TSVector) (laid []int) {
	for _, l := range vector.Lexemes {
		if lexeme, ok := s.lexemes[l.Word]; ok {
			s.here[lexeme] = true
			laid = append(laid, lexeme)
			for _, place := range l.Positions {
				s.at[place.Position] = append(s.at[place.Position], lexeme)
				s.end = max(s.end, int(place.Position)+1)
			}
		}
	}
	return laid
}

func (s *searchPhraseScale) clear(laid []int) {
	for _, lexeme := range laid {
		s.here[lexeme] = false
	}
	for place := range s.at[:s.end] {
		s.at[place] = s.at[place][:0]
	}
	s.end = 0
}

// held gives the phrases in the row on the scale. It looks up the pairs of words along the row: a long
// text holds all the words of tens of thousands of phrases, and testing the order of each would take most
// of the preparation's time.
func (s *searchPhraseScale) held() (held []int) {
	for place, firsts := range s.at[:s.end] {
		for apart := 1; apart <= s.widest && place+apart < s.end; apart++ {
			for _, second := range s.at[place+apart] {
				for _, first := range firsts {
					for _, at := range s.byPair[searchPhrasePair(first, second, apart)] {
						phrase := &s.phrases[at]
						if !phrase.found && !slices.ContainsFunc(phrase.words, func(word searchPhraseWord) bool {
							there := place + word.place - phrase.first
							return there >= s.end || !slices.Contains(s.at[there], word.lexeme)
						}) {
							phrase.found = true
							held = append(held, at)
						}
					}
				}
			}
		}
	}
	for _, at := range held {
		s.phrases[at].found = false
	}
	return held
}

func (s *searchPhraseScale) weigh(vector pgtype.TSVector) {
	laid := s.lay(vector)
	for _, lexeme := range laid {
		for _, at := range s.byRarest[lexeme] {
			phrase := &s.phrases[at]
			if !slices.ContainsFunc(phrase.words[1:], func(word searchPhraseWord) bool { return !s.here[word.lexeme] }) {
				phrase.all++
			}
		}
	}
	for _, at := range s.held() {
		s.phrases[at].phrase++
	}
	s.clear(laid)
}

// readVectors reads the search vectors of a sample of the pages. The same percent and seed give the same
// rows.
func readVectors(ctx context.Context, tx pgx.Tx, percent float64, seed int, row func(key string, vector pgtype.TSVector, stored int64)) error {
	rows, err := tx.Query(ctx, `select s.kind || ' ' || s.id, s.search, pg_column_size(s.search)::bigint
		from public.search_items s tablesample system ($1) repeatable ($2) where s.project_key is not null`, percent, seed)
	if err != nil {
		return err
	}
	var key string
	var vector pgtype.TSVector
	var stored int64
	_, err = pgx.ForEachRow(rows, []any{&key, &vector, &stored}, func() error {
		row(key, vector, stored)
		return nil
	})
	return err
}

// pickPhrases cuts neighbours out of a sample of the texts, where a frequent phrase comes as often as
// people write it, and weighs them on further samples. No phrase that a search can send is counted
// through the index: that would read from disk the very texts that its search is to read there.
func (p *searchPools) pickPhrases(ctx context.Context, tx pgx.Tx, quotes searchQuotes, begin func(step string)) error {
	started := time.Now()
	r := rand.New(rand.NewPCG(7302, uint64(p.Items)))
	p.Reading = &searchPhraseReading{}
	begin("cut phrases out of the texts")
	cuts, err := p.cutPhrases(ctx, tx, quotes, r)
	if err != nil {
		return err
	}
	scale, items, err := scalePhrases(ctx, tx, cuts)
	if err != nil {
		return err
	}
	if err := p.weighPhrases(ctx, tx, scale, started, begin); err != nil {
		return err
	}
	pools := map[searchPhraseCell]*searchPhrasePool{}
	for _, at := range r.Perm(len(scale.phrases)) {
		cut := scale.phrases[at]
		if !cut.inItsRow {
			continue
		}
		all, phrase := float64(cut.all)/float64(p.Reading.Rows), float64(cut.phrase)/float64(p.Reading.Rows)
		if len(cut.words) == 1 {
			all = float64(items[cut.words[0].lexeme]) / float64(p.Items)
			phrase = all
		}
		cell := quotes.cellOf(len(copyWords(cut.text)), all, phrase)
		if pools[cell] == nil {
			pools[cell] = &searchPhrasePool{searchPhraseCell: cell}
		}
		pools[cell].Phrases = append(pools[cell].Phrases, searchPhrase{Text: cut.text, Rows: int64(math.Round(phrase * float64(p.Items)))})
	}
	for _, pool := range pools {
		p.Phrases = append(p.Phrases, *pool)
	}
	slices.SortFunc(p.Phrases, func(a, b searchPhrasePool) int {
		return (a.Words-b.Words)*100 + (a.All-b.All)*10 + a.Phrase - b.Phrase
	})
	begin("count the control phrases")
	if err := p.countControl(ctx, tx, quotes, time.Now()); err != nil {
		return err
	}
	list := sha256.New()
	for i := range p.Phrases {
		pool := &p.Phrases[i]
		pool.Phrases = pool.Phrases[:min(len(pool.Phrases), searchPoolLimit)]
		p.Reading.Phrases += len(pool.Phrases)
		for _, phrase := range pool.Phrases {
			p.Bytes += int64(24 + len(phrase.Text))
			fmt.Fprintln(list, pool.searchPhraseCell, phrase.Text)
		}
	}
	p.Reading.ListSHA256 = hex.EncodeToString(list.Sum(nil))
	p.Reading.Seconds = time.Since(started).Seconds()
	return nil
}

func (p *searchPools) cutPhrases(ctx context.Context, tx pgx.Tx, quotes searchQuotes, r *rand.Rand) (cuts []searchCutPhrase, err error) {
	var lengths []int
	for _, row := range quotes.Parts {
		if !slices.Contains(lengths, row.Words) {
			lengths = append(lengths, row.Words)
		}
	}
	rows, err := tx.Query(ctx, `select s.kind || ' ' || s.id, left(s.text, 8000), pg_column_size(s.text)::bigint
		from public.search_items s tablesample system ($1) repeatable (0) where s.project_key is not null`, p.samplePercent(searchPhraseTexts))
	if err != nil {
		return nil, err
	}
	var row, text string
	var stored int64
	seen := map[string]bool{}
	_, err = pgx.ForEachRow(rows, []any{&row, &text, &stored}, func() error {
		p.Reading.Texts++
		p.Reading.TextBytes += stored
		words := searchTextWords(text)
		for _, length := range lengths {
			phrase := cutSearchPhrase(r, words, length)
			if lower := strings.ToLower(phrase); phrase != "" && !seen[lower] && !holdsScrubWord(phrase) {
				seen[lower] = true
				cuts = append(cuts, searchCutPhrase{text: phrase, row: row})
			}
		}
		return nil
	})
	return cuts, err
}

// scalePhrases gives the items that hold each lexeme beside the scale. A phrase of stop words alone is
// left out.
func scalePhrases(ctx context.Context, tx pgx.Tx, cuts []searchCutPhrase) (*searchPhraseScale, []int64, error) {
	texts := make([]string, len(cuts))
	for i, cut := range cuts {
		texts[i] = cut.text
	}
	rows, err := tx.Query(ctx, `select at - 1, to_tsvector('pg_catalog.english', text) from unnest($1::text[]) with ordinality q(text, at)`, texts)
	if err != nil {
		return nil, nil, err
	}
	s := &searchPhraseScale{lexemes: map[string]int{}}
	var lexemes []string
	var at int
	var vector pgtype.TSVector
	if _, err := pgx.ForEachRow(rows, []any{&at, &vector}, func() error {
		cut := cuts[at]
		for _, l := range vector.Lexemes {
			lexeme, known := s.lexemes[l.Word]
			if !known {
				lexeme, lexemes = len(lexemes), append(lexemes, l.Word)
				s.lexemes[l.Word] = lexeme
			}
			for _, place := range l.Positions {
				cut.words = append(cut.words, searchPhraseWord{lexeme, int(place.Position)})
			}
		}
		if len(cut.words) > 0 {
			s.phrases = append(s.phrases, cut)
		}
		return nil
	}); err != nil {
		return nil, nil, err
	}
	items := make([]int64, len(lexemes))
	if rows, err = tx.Query(ctx, `select word, items from loadtest_search_words where word = any($1)`, lexemes); err != nil {
		return nil, nil, err
	}
	var word string
	var held int64
	if _, err := pgx.ForEachRow(rows, []any{&word, &held}, func() error {
		items[s.lexemes[word]] = held
		return nil
	}); err != nil {
		return nil, nil, err
	}
	s.byRarest, s.here, s.at = make([][]int, len(lexemes)), make([]bool, len(lexemes)), make([][]int, searchPhrasePlaces)
	s.byPair = map[uint64][]int{}
	for i := range s.phrases {
		words := s.phrases[i].words
		slices.SortFunc(words, func(a, b searchPhraseWord) int { return cmp.Compare(a.place, b.place) })
		s.phrases[i].first = words[0].place
		if len(words) > 1 {
			apart := words[1].place - words[0].place
			pair := searchPhrasePair(words[0].lexeme, words[1].lexeme, apart)
			s.byPair[pair], s.widest = append(s.byPair[pair], i), max(s.widest, apart)
		}
		slices.SortStableFunc(words, func(a, b searchPhraseWord) int { return cmp.Compare(items[a.lexeme], items[b.lexeme]) })
		if len(words) > 1 {
			s.byRarest[words[0].lexeme] = append(s.byRarest[words[0].lexeme], i)
		}
	}
	return s, items, nil
}

// weighPhrases first finds each phrase in the row it comes from, since a text and its search vector can
// differ. The samples end early where the time is up, so a slow copy gets coarser classes and no late load.
func (p *searchPools) weighPhrases(ctx context.Context, tx pgx.Tx, scale *searchPhraseScale, started time.Time, begin func(step string)) error {
	byRow := map[string][]int{}
	for i, phrase := range scale.phrases {
		byRow[phrase.row] = append(byRow[phrase.row], i)
	}
	if err := readVectors(ctx, tx, p.samplePercent(searchPhraseTexts), 0, func(key string, vector pgtype.TSVector, stored int64) {
		p.Reading.TextBytes += stored
		laid := scale.lay(vector)
		for _, at := range byRow[key] {
			phrase := &scale.phrases[at]
			phrase.inItsRow = len(phrase.words) == 1 && scale.here[phrase.words[0].lexeme]
		}
		for _, at := range scale.held() {
			if phrase := &scale.phrases[at]; phrase.row == key {
				phrase.inItsRow = true
			}
		}
		scale.clear(laid)
	}); err != nil {
		return err
	}
	samples, percent := 1, float64(100)
	if p.Items > searchPhraseSlice*searchPhraseSlices {
		samples, percent = searchPhraseSlices, p.samplePercent(searchPhraseSlice)
	}
	p.Reading.Planned = samples
	for sample := 1; sample <= samples; sample++ {
		begin(fmt.Sprintf("weigh the phrases on sample %d of %d", sample, samples))
		began := time.Now()
		if err := readVectors(ctx, tx, percent, sample, func(_ string, vector pgtype.TSVector, stored int64) {
			p.Reading.Rows++
			p.Reading.RowBytes += stored
			scale.weigh(vector)
		}); err != nil {
			return err
		}
		p.Reading.Samples = sample
		if time.Since(started)+time.Since(began) > searchPhraseBound {
			break
		}
	}
	if p.Reading.Rows == 0 {
		return errors.New("the samples of search_items hold no row")
	}
	p.Reading.RowStandsFor = float64(p.Items) / float64(p.Reading.Rows)
	return nil
}

type searchControlPhrase struct {
	searchPhraseCell
	searchPhrase
}

// takePhraseControl takes phrases out of the pools, one of each class in turn.
func takePhraseControl(pools []searchPhrasePool) (taken []searchControlPhrase) {
	for before := -1; len(taken) > before; {
		before = len(taken)
		for i := range pools {
			pool := &pools[i]
			last := len(pool.Phrases) - 1
			if pool.Words == 1 || pool.All > searchPhraseControlClass || last < 1 || len(taken) == searchPhraseControl {
				continue
			}
			taken = append(taken, searchControlPhrase{pool.searchPhraseCell, pool.Phrases[last]})
			pool.Phrases = pool.Phrases[:last]
		}
	}
	return taken
}

func (p *searchPools) countControl(ctx context.Context, tx pgx.Tx, quotes searchQuotes, started time.Time) error {
	// Without the index, each count would read every text of the copy.
	if _, err := tx.Exec(ctx, `set local enable_seqscan = off`); err != nil {
		return err
	}
	taken := takePhraseControl(p.Phrases)
	p.Reading.ControlTaken = len(taken)
	for _, control := range taken {
		var all, phrase int64
		if err := tx.QueryRow(ctx, `select count(*), count(*) filter (where s.search @@ phraseto_tsquery('pg_catalog.english', $1)) from public.search_items s
			where s.project_key is not null and s.search @@ plainto_tsquery('pg_catalog.english', $1)`, control.Text).Scan(&all, &phrase); err != nil {
			return err
		}
		p.Reading.Control++
		if quotes.cellOf(control.Words, float64(all)/float64(p.Items), float64(phrase)/float64(p.Items)) == control.searchPhraseCell {
			p.Reading.ControlSame++
		}
		if time.Since(started) > searchPhraseControlBound {
			break
		}
	}
	return nil
}

// searchPhraseUse hands out the phrases of the pools over one run, each once before any comes again:
// the second search for a phrase finds in memory the texts that the first read from disk.
type searchPhraseUse struct {
	mu    sync.Mutex
	pools []searchPhrasePool
	taken []int
}

func newSearchPhraseUse(pools *searchPools) *searchPhraseUse {
	if pools == nil {
		return nil
	}
	return &searchPhraseUse{pools: pools.Phrases, taken: make([]int, len(pools.Phrases))}
}

type searchDrawnPhrase struct {
	searchPhrase
	wanted, held searchPhraseCell
	again        bool
}

func (u *searchPhraseUse) take(wanted searchPhraseCell) (searchDrawnPhrase, bool) {
	nearest := -1
	for i, pool := range u.pools {
		if len(pool.Phrases) > 0 && (nearest < 0 || wanted.distance(pool.searchPhraseCell) < wanted.distance(u.pools[nearest].searchPhraseCell)) {
			nearest = i
		}
	}
	if nearest < 0 {
		return searchDrawnPhrase{}, false
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	pool, at := u.pools[nearest], u.taken[nearest]
	u.taken[nearest]++
	return searchDrawnPhrase{searchPhrase: pool.Phrases[at%len(pool.Phrases)], wanted: wanted, held: pool.searchPhraseCell, again: at >= len(pool.Phrases)}, true
}

// pickQuoted gives the profile's row of a search with quotes or OR, or nil for a search of the mix.
func (p searchProfile) pickQuoted(r *rand.Rand, scope string) *searchQuotedRow {
	if p.Quotes == nil {
		return nil
	}
	weights := make([]float64, len(p.Quotes.Searches)+1)
	for _, row := range p.Mix {
		if row.Scope == scope {
			weights[0] += float64(row.Searches)
		}
	}
	for i, row := range p.Quotes.Searches {
		if row.Scope == scope {
			weights[i+1] = float64(row.Searches)
		}
	}
	at := pickSearchWeight(r, weights)
	if at < 1 {
		return nil
	}
	return &p.Quotes.Searches[at-1]
}

// drawQuoted puts OR between every two pieces of a search that has one. The words outside the quotes are
// one piece beside quoted parts, and a piece each without them.
func (s *searchSampler) drawQuoted(r *rand.Rand, row searchQuotedRow) searchDraw {
	out := searchDraw{searchCell: searchCell{Scope: row.Scope, Form: searchFormQuotes, Words: row.Outside, Class: row.Class}, Kinds: row.Kinds, Parts: row.Parts, Or: row.Or}
	if s.pools == nil {
		return out
	}
	if out = s.fill(r, out, 1); out.Missing != "" {
		return out
	}
	if s.phrases == nil {
		s.phrases = newSearchPhraseUse(s.pools)
	}
	var pieces []string
	for range row.Parts {
		phrase, ok := s.phrases.take(s.input.Profile.Quotes.pickPart(r))
		if !ok {
			out.Missing = "the copy holds no phrase"
			return out
		}
		out.phrases = append(out.phrases, phrase)
		pieces = append(pieces, `"`+phrase.Text+`"`)
	}
	switch {
	case row.Parts == 0:
		pieces = strings.Fields(out.Text)
	case out.Text != "":
		pieces = append(pieces, out.Text)
	}
	between := " "
	if row.Or {
		between = " OR "
	}
	if out.Text = strings.Join(pieces, between); len(out.Text) > contracts.SearchQueryMax {
		out.Missing = fmt.Sprintf("the drawn text is longer than the server's %d characters", contracts.SearchQueryMax)
	}
	return out
}

// phraseRows gives the rows of the copy that hold a drawn phrase of two or more words, at the shares of
// searchHits. It is what the database can tell of the hits before a server runs.
func (s *searchSampler) phraseRows() []float64 {
	use, r := newSearchPhraseUse(s.pools), rand.New(rand.NewPCG(1, 7302))
	var rows []float64
	for range 10000 {
		if wanted := s.input.Profile.Quotes.pickPart(r); wanted.Words > 1 {
			if phrase, ok := use.take(wanted); ok {
				rows = append(rows, float64(phrase.Rows))
			}
		}
	}
	return searchQuantiles(rows)
}

func (d *searchDraw) hasPhrase() bool {
	return slices.ContainsFunc(d.phrases, func(p searchDrawnPhrase) bool { return p.held.Words > 1 })
}

type searchPhraseCount struct {
	searchPhraseCell
	ProductionShare float64 `json:"production_share"`
	Held            int     `json:"held"`
	Offered         int64   `json:"offered"`
	Sent            int64   `json:"sent"`
	Again           int64   `json:"sent_again"`
	Nearest         int64   `json:"sent_from_the_nearest_class"`
}

// searchPhraseSize is a class of the phrases of two or more words by the rows that hold all their words.
// What was held, offered and sent counts by the phrase's own class, and what came from another size or
// length by the class that was asked for.
type searchPhraseSize struct {
	All             int     `json:"all_words_class"`
	From            int64   `json:"from_rows"`
	ProductionShare float64 `json:"production_share"`
	SentShare       float64 `json:"sent_share"`
	Held            int     `json:"held"`
	Offered         int64   `json:"offered"`
	Sent            int64   `json:"sent"`
	Again           int64   `json:"sent_again"`
	OtherSize       int64   `json:"sent_from_another_size"`
	OtherLength     int64   `json:"sent_from_another_length"`
}

// inWords says what a run has of the largest size, whose phrases cost the most.
func (size searchPhraseSize) inWords() string {
	text := fmt.Sprintf("phrases whose words are all in %d rows or more: %.1f%% of production's phrases; the copy holds %d; %d sent, %d of them again", size.From, 100*size.ProductionShare, size.Held, size.Sent, size.Again)
	if size.ProductionShare > 0 && (size.Held == 0 || max(size.Offered, size.Sent) > int64(size.Held)) {
		return "TOO FEW COSTLY PHRASES, SO THE SEARCHES ARE CHEAPER THAN PRODUCTION'S: " + text
	}
	return text
}

type searchQuotesRecord struct {
	Largest    string               `json:"largest_size,omitempty"`
	Sizes      []searchPhraseSize   `json:"sizes"`
	Phrases    []searchPhraseCount  `json:"phrases"`
	Production *searchHits          `json:"production_phrase_hits,omitempty"`
	Hits       *searchHits          `json:"phrase_hits,omitempty"`
	Rows       []float64            `json:"rows_that_hold_a_drawn_phrase_at,omitempty"`
	Reading    *searchPhraseReading `json:"reading,omitempty"`
}

type searchTimes struct {
	Searches  string `json:"searches"`
	Failed    int    `json:"failed"`
	TimedOut  int    `json:"errors_at_15_s"`
	LatencyMs stat   `json:"latency_ms"`
}

var searchTimeGroups = []struct {
	searches string
	holds    func(d *searchDraw) bool
}{
	{"all", func(*searchDraw) bool { return true }},
	{"without quotes", func(d *searchDraw) bool { return d.Parts == 0 }},
	{"with quotes", func(d *searchDraw) bool { return d.Parts > 0 }},
	{"with a phrase of two or more words", (*searchDraw).hasPhrase},
	{"with OR", func(d *searchDraw) bool { return d.Or }},
}

// searchQuotesLedger counts what the searches of a run asked for and were answered, by whether they had
// quotes. Its caller holds the lock of the searchLedger.
type searchQuotesLedger struct {
	phrases map[searchPhraseCell]*searchPhraseCount
	sizes   []searchPhraseSize
	times   []searchTimes
	ms      [][]float64
	hits    []float64
	widened int64
}

func newSearchQuotesLedger(quotes *searchQuotes) *searchQuotesLedger {
	l := &searchQuotesLedger{phrases: map[searchPhraseCell]*searchPhraseCount{}, times: make([]searchTimes, len(searchTimeGroups)), ms: make([][]float64, len(searchTimeGroups))}
	if quotes == nil {
		return l
	}
	all, phrases := 0, 0
	for _, row := range quotes.Parts {
		all += row.Parts
		if row.Words > 1 {
			phrases += row.Parts
		}
	}
	l.sizes = make([]searchPhraseSize, searchWordClasses)
	for _, row := range quotes.Parts {
		if row.Words > 1 {
			l.sizes[row.All-1].ProductionShare += float64(row.Parts) / float64(phrases)
		}
		if l.phrases[row.searchPhraseCell] == nil {
			l.phrases[row.searchPhraseCell] = &searchPhraseCount{searchPhraseCell: row.searchPhraseCell}
		}
		l.phrases[row.searchPhraseCell].ProductionShare += float64(row.Parts) / float64(all)
	}
	return l
}

func (l *searchQuotesLedger) observe(d *searchDraw, sent bool) {
	for _, phrase := range d.phrases {
		row := l.phrases[phrase.wanted]
		l.observeSize(phrase, sent)
		if !sent {
			row.Offered++
			continue
		}
		row.Sent++
		if phrase.again {
			row.Again++
		}
		if phrase.held != phrase.wanted {
			row.Nearest++
		}
	}
}

func (l *searchQuotesLedger) observeSize(phrase searchDrawnPhrase, sent bool) {
	if phrase.wanted.Words == 1 {
		return
	}
	asked, own := &l.sizes[phrase.wanted.All-1], &l.sizes[phrase.held.All-1]
	if !sent {
		own.Offered++
		return
	}
	own.Sent++
	if phrase.again {
		own.Again++
	}
	if phrase.held.All != phrase.wanted.All {
		asked.OtherSize++
	}
	if phrase.held.Words != phrase.wanted.Words {
		asked.OtherLength++
	}
}

func (l *searchLedger) answered(d *searchDraw, res callResult) {
	if l == nil || d == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	q := l.quotes
	ok := res.err == nil && res.status/100 == 2
	for i, group := range searchTimeGroups {
		if !group.holds(d) {
			continue
		}
		q.ms[i] = append(q.ms[i], float64(res.end-res.arrival())/1e6)
		if !ok {
			q.times[i].Failed++
		}
		if res.code == searchTimeoutCode {
			q.times[i].TimedOut++
		}
	}
	if !ok || !d.hasPhrase() {
		return
	}
	if hits, widened, listed := searchHitsOf(res.body); listed {
		q.hits = append(q.hits, float64(hits))
		if widened {
			q.widened++
		}
	}
}

func searchHitsOf(body []byte) (hits int64, widened, ok bool) {
	var answer struct {
		Total *int64 `json:"total"`
		Query struct {
			Broadened bool `json:"broadened"`
		} `json:"query"`
	}
	if json.Unmarshal(body, &answer) != nil || answer.Total == nil {
		return 0, false, false
	}
	return *answer.Total, answer.Query.Broadened, true
}

func (l *searchQuotesLedger) timesRecord() (out []searchTimes) {
	for i, times := range l.times {
		if len(l.ms[i]) > 0 {
			times.Searches, times.LatencyMs = searchTimeGroups[i].searches, mkStat(l.ms[i])
			out = append(out, times)
		}
	}
	return out
}

func (l *searchQuotesLedger) record(quotes searchQuotes, pools *searchPools) *searchQuotesRecord {
	out := &searchQuotesRecord{Production: quotes.Hits, Sizes: slices.Clone(l.sizes)}
	held := map[searchPhraseCell]int{}
	var sent int64
	for i := range out.Sizes {
		out.Sizes[i].All = i + 1
		sent += out.Sizes[i].Sent
	}
	for i := range out.Sizes {
		out.Sizes[i].SentShare = float64(out.Sizes[i].Sent) / float64(max(sent, 1))
	}
	if pools != nil {
		out.Reading, out.Rows = pools.Reading, pools.phraseRows
		for _, pool := range pools.Phrases {
			held[pool.searchPhraseCell] = len(pool.Phrases)
			if pool.Words > 1 {
				out.Sizes[pool.All-1].Held += len(pool.Phrases)
			}
		}
		for i, limit := range quotes.Limits {
			out.Sizes[i+1].From = int64(math.Round(limit * float64(pools.Items)))
		}
		out.Largest = out.Sizes[len(out.Sizes)-1].inWords()
		if r := pools.Reading; r != nil && r.Samples < min(r.Planned, searchPhraseSlicesFew) {
			out.Largest = fmt.Sprintf("ONLY %d OF %d SAMPLES WERE WEIGHED, SO THE SIZES ARE COARSE: %s", r.Samples, r.Planned, out.Largest)
		}
	}
	for _, row := range quotes.Parts {
		if count := *l.phrases[row.searchPhraseCell]; !slices.ContainsFunc(out.Phrases, func(c searchPhraseCount) bool { return c.searchPhraseCell == row.searchPhraseCell }) {
			count.Held = held[row.searchPhraseCell]
			out.Phrases = append(out.Phrases, count)
		}
	}
	if n := len(l.hits); n > 0 {
		at := searchQuantiles(l.hits)
		without := 0
		for _, hits := range l.hits {
			if hits == 0 {
				without++
			}
		}
		out.Hits = &searchHits{Searches: int64(n), At: at, WithoutHit: float64(without) / float64(n), Widened: float64(l.widened) / float64(n)}
	}
	return out
}

func renderSearchQuotesMarkdown(b *strings.Builder, q *searchQuotesRecord, times []searchTimes) {
	if len(times) > 0 {
		fmt.Fprintln(b, "\n| searches | answers and failures | p50 ms | p95 ms | p99 ms | failed | errors at 15 s |")
		fmt.Fprintln(b, "| --- | ---: | ---: | ---: | ---: | ---: | ---: |")
		for _, row := range times {
			fmt.Fprintf(b, "| %s | %d | %.0f | %.0f | %.0f | %d | %d |\n", row.Searches, row.LatencyMs.N, row.LatencyMs.P50, row.LatencyMs.P95, row.LatencyMs.P99, row.Failed, row.TimedOut)
		}
	}
	if q == nil {
		return
	}
	if q.Largest != "" {
		fmt.Fprintf(b, "\n**Largest size: %s.**\n", q.Largest)
	}
	fmt.Fprintln(b, "\nPhrases of two or more words by the rows that hold all their words, as the sample estimates them. The last two columns count the phrases asked for in the row's size:")
	fmt.Fprintln(b, "\n| class, all words | from rows | production share | share sent | held | offered | sent | sent again | sent from another size | sent from another length |")
	fmt.Fprintln(b, "| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |")
	for _, size := range q.Sizes {
		fmt.Fprintf(b, "| %d | %d | %.4f | %.4f | %d | %d | %d | %d | %d | %d |\n", size.All, size.From, size.ProductionShare, size.SentShare, size.Held, size.Offered, size.Sent, size.Again, size.OtherSize, size.OtherLength)
	}
	fmt.Fprintln(b, "\nHits of the searches with a phrase of two or more words, at 10, 25, 50, 75 and 90% of them:")
	fmt.Fprintln(b, "\n| searches of | number | 10% | 25% | 50% | 75% | 90% | share without a hit | share widened |")
	fmt.Fprintln(b, "| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |")
	for _, row := range []struct {
		of   string
		hits *searchHits
	}{{"production", q.Production}, {"this run", q.Hits}} {
		if h := row.hits; h != nil {
			fmt.Fprintf(b, "| %s | %d | %g | %g | %g | %g | %g | %.3f | %.3f |\n", row.of, h.Searches, h.At[0], h.At[1], h.At[2], h.At[3], h.At[4], h.WithoutHit, h.Widened)
		}
	}
	if q.Production != nil {
		fmt.Fprintln(b, "\nProduction's classes and hits are estimates from one search in 50: a part with over 3,000 rows that hold all its words is weighed on about 3,000 of them, so a rare phrase of very common words can stand in too low a class; keyword hits stop at 1,000; and the classes count today's rows without those of uploaded files, which a copy still holds.")
	}
	if len(q.Rows) > 0 {
		fmt.Fprintf(b, "\nRows of the copy that hold a drawn phrase, estimated from the sample at the same shares: %.0f.\n", q.Rows)
	}
	if r := q.Reading; r != nil {
		fmt.Fprintf(b, "\nPhrases: cut out of %d rows (%.2f GiB stored) and weighed on %d rows (%.2f GiB of search vectors) in %.0f s; %d can be sent. Of %d control phrases, never sent, %d have the sample's class by an exact count.\n",
			r.Texts, gibOf(float64(r.TextBytes)), r.Rows, gibOf(float64(r.RowBytes)), r.Seconds, r.Phrases, r.Control, r.ControlSame)
		fmt.Fprintf(b, "\nThe list of phrases has the SHA-256 `%s`: a run with another one sends other phrases.\n", r.ListSHA256)
		if r.Samples < r.Planned {
			fmt.Fprintf(b, "\nThe weighing stopped early, at its limit of %s, after %d of %d samples. One weighed row stands for about %.0f rows of the copy, so the classes are coarser than planned and the phrases' cost can differ from production's.\n",
				searchPhraseBound, r.Samples, r.Planned, r.RowStandsFor)
		}
		if r.Control < r.ControlTaken {
			fmt.Fprintf(b, "\nThe exact count stopped early, at its limit of %s, after %d of %d control phrases.\n", searchPhraseControlBound, r.Control, r.ControlTaken)
		}
	}
	fmt.Fprintln(b, "\n| words of a quoted part | class, all words | class, phrase | production share | held | offered | sent | sent again | sent from the nearest class |")
	fmt.Fprintln(b, "| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |")
	for _, row := range q.Phrases {
		phrase := "not given"
		if row.Phrase > 0 {
			phrase = strconv.Itoa(row.Phrase)
		}
		fmt.Fprintf(b, "| %d | %d | %s | %.4f | %d | %d | %d | %d | %d |\n", row.Words, row.All, phrase, row.ProductionShare, row.Held, row.Offered, row.Sent, row.Again, row.Nearest)
	}
}
