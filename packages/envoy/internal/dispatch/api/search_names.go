package api

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A search of the present matches a query against the names of issues and documents
// (searchBM25ReadSQL's title list) as a name is written: the query's words as store.SearchNameWords
// writes a name's, with a trailing file extension left out as a document's name leaves it out
// (store.SearchNameOfQuery), each a whole word of the name as typed or as stemmed. In the keystroke
// tier (keywords_only), whose request the bar sends while a person types, the last word of a query
// that writes no operator and no file name matches the start of a word, as Elasticsearch's
// match_bool_prefix reads its last word: in a name, through the names statement's prefix match
// (`picker-rou` matches the name picker-and-route-design.md), and in a text, through the last
// word's completions, the few words that start with it and that most items hold (`contr` finds a
// comment that holds controller). The body list's scans of the typed words, its any-word test and
// the count read the query's own words, as the whole search does; the completions reach a text
// through scans of their own, at the depth of a page, and every candidate's score reads the typed
// words and then the completions, so `unified inb` ranks the comment that holds unified inbox above
// the comments that hold unified alone. A word a text does not hold adds nothing to its score, so a
// text that holds no completion scores as it scores on the typed words alone. The whole search reads
// the last word whole.
//
// A name match adds its item to the answer in the keystroke tier, and in the whole search for a
// query that writes a file name, whatever its text holds. The body list matches a row's vector,
// and a document's vector holds its name and its slug only once the search items refresh has
// written its row after migration 20261221020310, and not where its markdown's vector and the name
// together would pass the 1 MB limit of a tsvector. The whole search of a query that writes no file
// name holds a name match to the body list's condition, its vector holding a word of the query.

// searchCompletions is how many completions of the last word the keystroke tier reads in texts: the
// words of the vocabulary that start with it and that most items hold. Each costs the read the
// postings of a common word, and on the seeded copy of production's shape eight of them made the
// keystroke tier's read about ten times main's.
const searchCompletions = 3

// searchNameCompletions is how many completions of the last word the keystroke tier's ordered
// title scans order names by (searchBM25RankedTitleScan), the first searchCompletions of which the
// text reads too: a page of the picker. Where more names hold the start of the last word than the
// title list keeps, those scans reach a name only through a word they order by, and a name's index
// is small, so a page of words costs them little.
const searchNameCompletions = 8

// searchCompletable is a last word the keystroke tier completes: two or more ASCII letters, as the
// vocabulary's words are read (searchNamesSQL). Its texts read the completions of a word of
// searchTextCompletable letters or more: a two-letter word completes to the most common words of
// all, which cost the read most and say least, so its completions order names alone.
var searchCompletable = regexp.MustCompile(`^[a-z]{2,}$`)

// searchTextCompletable is the fewest letters of a last word whose completions the texts read.
const searchTextCompletable = 3

// searchNames is what the names statement read for a search of the present (readSearchNames): the
// arguments the bm25 read binds for its scores, its completion scans and its title list
// (searchBM25ReadArguments).
type searchNames struct {
	// score is the words a candidate's score reads (searchBM25ScoreWords): the query's own words
	// (searchEngine.ranked), and in the keystroke tier, where the statement found completions of
	// the last word, those words and then the completions, each once: a text that holds no
	// completion scores on them what it scores on the query's own words, which is the score the
	// wide read's index scan gives its candidates past their rescore (searchBM25RescoredScan).
	score string
	// completions is the last word's completions the texts read, the first searchCompletions of
	// the statement's, which the completion scans read: empty where there are none or the last word
	// has fewer than searchTextCompletable letters.
	completions string
	// name is the words a title scan orders names by (the name's BM25 query): the query's words as
	// a name writes them, and in the keystroke tier every completion the statement read.
	name string
	// query is the tsquery a name must match (searchNamesSQL), empty where the query's name holds
	// no word, which no name matches.
	query string
	// items are the ctids of the rows whose names match query where they are at most titleDepth,
	// which the title list reads by ctid (searchBM25FewTitlesScan), and empty otherwise; many is
	// whether more match, which its ordered scans read (searchBM25RankedTitleScan).
	items []string
	many  bool
	// titleDepth is how many names of each kind the title list keeps: contracts.SearchKindDepth in
	// the whole search, and searchKeystrokeTitleDepth in the keystroke tier.
	titleDepth int
	// byNameKinds is the kinds whose name match adds its item to the answer whatever its text
	// holds: issues and documents in the keystroke tier, documents alone for a whole search's query
	// that writes a file name, whose vector may lack the name (above), and none otherwise.
	byNameKinds []string
}

// searchKeystrokeTitleDepth is how many names of each kind the keystroke tier's title list keeps:
// a page of the picker, which sends a limit of 8 and pages no further. The whole search keeps
// contracts.SearchKindDepth, so its pages reach as deep. Every title candidate's text is scored
// (searchBM25TextScore), and on the seeded copy of production's shape a hundred of them made the
// name match most of what the keystroke tier added to main's time on a cut word.
const searchKeystrokeTitleDepth = 8

// searchNamesSQL is the names statement: $1 the query's words as a name writes them
// (store.SearchNameOfQuery), $2 whether the last of them is read as the start of a word, $3 whether
// to read the names that match, $4 the last word to complete (empty for none), $5 the projects the
// search reads (completionProjects, null for every project), $6 the title list's depth
// (searchNames.titleDepth), $7 whether the query writes a file name, $8 the read's bound in
// milliseconds. It answers the name's tsquery, the ctids of the rows of those projects whose names
// match it, to one past that depth, and the completions from those projects' vocabulary, and sets
// statement_timeout, local to the transaction, to what is left of $8 since the transaction began
// (readSearchNames).
//
// The names it counts are the search's own projects', the projects its label reads and its reader
// sees, as the completions are: whether more match than the title list keeps (searchNames.many)
// decides between the few names' scan, which reads the rows by their ctids, and the ordered title
// scans, which reach a name only through a word they order by, the query's and its last word's
// completions. So a prefix that many names of other projects, or of projects the reader may not
// read, hold leaves a search of one project, or a restricted reader's search, its own few names by
// ctid, rather than walking the ordered scans for a name whose word no completion holds
// (TestTheNamesStatementCountsTheSearchsOwnProjects). The project is a test of each row the index
// answers, after the index's own match, written outside a subquery that ends in `offset 0`, which
// Postgres pushes no test into: so it plans the read of the names as it plans it with no project,
// through search_items_name_words. With the test inside it, the plan of a search of one project
// on a small table read search_items by a sequential scan, testing every row's name
// (TestTheNamesStatementReadsTheIndexOfTheNamesWords reads both plans).
//
// The name's tsquery ANDs one clause a word: the word as the simple configuration reads it, the
// word as typed, or as the english configuration stems it, which the vector of a name holds both
// of (store.SearchNameVector). A word the english configuration reads as no lexeme, a stop word, is
// no clause, as plainto_tsquery leaves it out of a query, unless it is the last word read as the
// start of a word: the keystroke tier runs its read for a query of stop words alone too, and
// answers what it finds (runSearch, readSearchBM25), so `over` matches the name overview.md. So,
// with the last word whole, a name holds every clause exactly where its english vector holds every
// word of the query, as the title list read it before this statement; the start of a word is both
// forms marked :*, Postgres's prefix match. A query that writes a file name names a file, whose
// words are as written: each of its clauses is the word's terms as the simple configuration reads
// them, restricted to weight A, the weight the name vector gives a word as typed, so `go.mod`
// matches a name that holds go and not one that holds going, which the english configuration also
// reads as go. The names that match are read through search_items_name_words, whose GIN index holds
// no weight: a term restricted to a weight is tested again on each row the index answers.
//
// The completions are the searchNameCompletions words of the vocabulary that start with $4 or with
// its stem (`controll` stems to `control`) and that most items hold, summed over the projects, in
// search_term_stats, the related-item check's word counts, which its refresh brings up to date
// every SearchTermStatsInterval: a word no item held at its last pass completes nothing until the
// next. Each prefix reads a range of the table's primary key in each project, from the prefix to
// the prefix with its last letter but trailing z's one letter on, which holds every word of ASCII
// letters that starts with the prefix under any collation that orders such words alphabetically,
// and starts_with keeps those that do; a prefix of z's alone has no such end and completes
// nothing. A completion is a lexeme, which the read's text query stems again (to_bm25query), and
// stemming is not idempotent (agre, from agreed, is agr): so each is written as the first of
// itself and five spellings around it that the english stemmer reads back as it, and one with none
// is left out. The last word itself and its stem are no completion: the query holds them already.
var searchNamesSQL = fmt.Sprintf(`with words as (
  select w.at, w.word, w.at = cardinality($1::text[]) and $2::boolean as prefix,
         plainto_tsquery('simple', w.word)::text as typed, plainto_tsquery('english', w.word)::text as stemmed
    from unnest($1::text[]) with ordinality as w(word, at)),
name_query as (
  select coalesce(string_agg('(' || c.clause || ')', ' & ' order by c.at), '') as tsq
    from (select at, case when prefix then concat_ws(' | ', nullif(typed, '') || ':*', nullif(stemmed, '') || ':*')
                          when $7::boolean then (select string_agg(quote_literal(l) || ':A', ' & ' order by l)
                                                   from unnest(tsvector_to_array(to_tsvector('simple', word))) l)
                          when stemmed <> '' then concat_ws(' | ', nullif(typed, ''), stemmed) end as clause
            from words) c
   where c.clause <> ''),
named as (
  select m.ctid
    from (select n.ctid, n.project_key
            from name_query q, search_items n
           where $3::boolean and q.tsq <> '' and n.name <> '' and %[2]s @@ q.tsq::tsquery
          offset 0) m
   where $5::text[] is null or m.project_key = any($5::text[])
   limit $6::integer + 1),
prefixes as (
  select distinct x.low
    from (select $4::text as low union all select s from unnest(ts_lexize('english_stem', $4::text)) s) x
   where $4::text <> '' and x.low ~ '^[a-z]+$' and rtrim(x.low, 'z') <> ''),
ranges as (
  select p.low, left(rtrim(p.low, 'z'), -1) || chr(ascii(right(rtrim(p.low, 'z'), 1)) + 1) as high
    from prefixes p
   where not exists (select from prefixes o where o.low <> p.low and starts_with(p.low, o.low))),
completions as (
  select l.lexeme, sum(l.ndoc) as items
    from ranges x
    join search_term_stats l
      on l.project_key = any(coalesce($5::text[], array(select key from projects)))
     and l.lexeme >= x.low and l.lexeme < x.high and starts_with(l.lexeme, x.low)
   where l.lexeme ~ '^[a-z]+$'
     and l.lexeme <> all(array[$4::text] || coalesce(ts_lexize('english_stem', $4::text), '{}'))
   group by l.lexeme
   order by items desc, l.lexeme
   limit %[1]d)
select q.tsq,
       coalesce((select array_agg(ctid::text) from named), '{}'),
       coalesce((select string_agg(s.word, ' ' order by c.items desc, c.lexeme)
                   from completions c
                   cross join lateral (select v.word
                                         from unnest(array[c.lexeme, c.lexeme || 'e', c.lexeme || 'y', c.lexeme || 's',
                                                           c.lexeme || 'ing', c.lexeme || 'ed']) with ordinality as v(word, at)
                                        where ts_lexize('english_stem', v.word) = array[c.lexeme]
                                        order by v.at limit 1) s), ''),
       set_config('statement_timeout',
                  greatest(1, $8::bigint - floor(extract(epoch from clock_timestamp() - now()) * 1000)::bigint)::text,
                  true)
  from name_query q`, searchNameCompletions, store.SearchNameVector("n.name"))

// readSearchNames runs the names statement on querier for parameters' search of the present, whose
// query engine read, reading the names that match only where the search's statements read a title
// list (titles), and answers what the bm25 read binds. The keystroke tier of a query that writes no
// operator reads its last word as the start of a word, and completes it where it is two or more
// letters (searchCompletable): its names by every completion, its texts by the first
// searchCompletions where it is searchTextCompletable letters or more. A query that writes a file
// name reads its last word whole. querier is the search's transaction (readSearchBM25), whose
// snapshot the read reads, or a test's pool.
//
// The names statement and the read after it share one deadline: the search's transaction's start
// plus bound, the bound the transaction opens with (searchScanSettings), which holds the names
// statement to it. The statement ends by setting statement_timeout, local to the transaction, to
// what is left of bound by Postgres's own clock, from now(), the transaction's start, to
// clock_timestamp() (searchNamesSQL's $8), so the read that follows runs under the rest of it and
// not under a fresh bound, with no round trip of its own. It counts from the transaction's start,
// which is at or before the read's own (readSearchBM25), and not from statement_timestamp(): a
// names statement that waits on a lock of search_items waits while Postgres plans it, at its Parse
// or Bind message, and statement_timestamp() is the receipt of its Execute message, after the wait.
// Where nothing is left the read gets 1 ms, which Postgres ends as it ends any statement past its
// bound (searchStatementEnded). The setting opens no subtransaction.
func readSearchNames(ctx context.Context, querier searchQuerier, parameters searchParameters, engine searchEngine, titles bool, bound time.Duration) (searchNames, error) {
	words, fileName := store.SearchNameOfQuery(engine.ranked)
	keystroke := searchKeystroke(parameters, engine)
	completion, projects := "", completionProjects(parameters)
	if last := len(words) - 1; keystroke && !fileName && last >= 0 && searchCompletable.MatchString(words[last]) {
		completion = words[last]
	}
	if words == nil {
		words = []string{}
	}
	names := searchNames{score: engine.ranked, name: strings.Join(words, " "), titleDepth: contracts.SearchKindDepth,
		byNameKinds: []string{}}
	switch {
	case keystroke:
		names.titleDepth = searchKeystrokeTitleDepth
		names.byNameKinds = []string{"issue", "document"}
	case fileName:
		names.byNameKinds = []string{"document"}
	}
	var completions, readBound string
	if err := querier.QueryRow(ctx, searchNamesSQL, words, keystroke && !fileName, titles,
		completion, projects, names.titleDepth, fileName, bound.Milliseconds()).Scan(&names.query, &names.items, &completions, &readBound); err != nil {
		return searchNames{}, fmt.Errorf("read the search's names: %w", err)
	}
	if len(names.items) > names.titleDepth {
		names.items, names.many = []string{}, true
	}
	if completions == "" {
		return names, nil
	}
	names.name = strings.TrimSpace(names.name + " " + completions)
	if len(completion) >= searchTextCompletable {
		fields := strings.Fields(completions)
		names.completions = strings.Join(fields[:min(len(fields), searchCompletions)], " ")
		names.score = engine.ranked + " " + names.completions
	}
	return names, nil
}

// searchKeystroke is whether parameters' search, whose query engine read, is the keystroke tier's
// of a query that writes no operator: the search whose last word is read as the start of a word.
func searchKeystroke(parameters searchParameters, engine searchEngine) bool {
	return parameters.keywordsOnly && engine.conditions == ""
}

// completionProjects is the projects a search reads, whose vocabulary completes its last word and
// whose names the names statement counts: the projects it names that the reader may read, and with
// none named every project the reader sees, nil where that is every project.
func completionProjects(parameters searchParameters) []string {
	switch {
	case parameters.projectScope() == searchSeveralProjects:
		projects, _ := parameters.projectArgument().([]string)
		return projects
	case parameters.project != "":
		return []string{parameters.project}
	case parameters.viewer.All:
		return nil
	case parameters.viewer.Sees == nil:
		return []string{}
	}
	return parameters.viewer.Sees
}
