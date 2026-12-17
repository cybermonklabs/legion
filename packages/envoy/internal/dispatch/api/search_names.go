package api

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A search of the present matches a query against the names of issues and documents
// (searchBM25ReadSQL's title list) as a name is written: the query's words as store.SearchNameWords
// writes a name's, with a trailing file extension left out as a document's name leaves it out
// (store.SearchNameOfQuery), each a whole word of the name as typed or as stemmed. In the keystroke
// tier (keywords_only), whose request the bar sends while a person types, the last word of a query
// that writes no operator and no file name matches the start of a word of the name, and the words
// the body list ranks by gain that word's completions, as Elasticsearch's match_bool_prefix reads
// its last word: `picker-rou` matches the name picker-and-route-design.md, and `comman` ranks an
// item that holds command. The whole search reads the last word whole and ranks the body list by
// the query's own words.
//
// A name match adds its item to the answer in the keystroke tier, and in the whole search for a
// query that writes a file name, whatever its text holds: a document's name is in its text but not
// in its vector, which the body list matches. The whole search of a query that writes no file name
// holds a name match to the body list's condition, its vector holding a word of the query.

// searchCompletions is how many completions of the last word the keystroke tier adds to the words
// its body list ranks by: the words of the vocabulary that start with it and that most items hold.
const searchCompletions = 8

// searchCompletable is a last word the keystroke tier completes: two or more ASCII letters, as the
// vocabulary's words are read (searchNamesSQL).
var searchCompletable = regexp.MustCompile(`^[a-z]{2,}$`)

// searchNames is what the names statement read for a search of the present (readSearchNames): the
// arguments the bm25 read binds for its title list and its body list (searchBM25ReadArguments).
type searchNames struct {
	// ranked is the words the body list ranks by and the count counts: the query's own words
	// (searchEngine.ranked), and in the keystroke tier, where the statement found more to add,
	// those words and the words of a file or host name Postgres's parser keeps whole as a name
	// splits them, twice, then the completions of the last word once, so an item that holds a
	// word as typed ranks above one that holds a completion alone.
	ranked string
	// name is the words a title scan orders names by (the name's BM25 query): the query's words as
	// a name writes them, and in the keystroke tier the last word's completions.
	name string
	// query is the tsquery a name must match (searchNamesSQL), empty where the query's name holds
	// no word, which no name matches.
	query string
	// items are the ctids of the rows whose names match query where they are at most
	// contracts.SearchKindDepth, which the title list reads by ctid (searchBM25FewTitlesScan), and
	// empty otherwise; many is whether more match, which its ordered scans read
	// (searchBM25RankedTitleScan).
	items []string
	many  bool
	// byName is whether a name match adds its item to the answer whatever its text holds: the
	// keystroke tier, and a query that writes a file name.
	byName bool
}

// searchNamesSQL is the names statement: $1 the query's own words (searchEngine.ranked), $2 the
// query's words as a name writes them (store.SearchNameOfQuery), $3 whether the last of them is
// read as the start of a word, $4 whether to read the names that match, $5 whether to split a file
// or host name the query writes, $6 the last word to complete ('' for none), $7 the projects whose
// vocabulary completes it (null for every project). It answers the name's tsquery, the ctids of
// the rows whose names match it, to one past contracts.SearchKindDepth, the split and the
// completions.
//
// The name's tsquery ANDs one clause a word: the word as the simple configuration reads it, the
// word as typed, or as the english configuration stems it, which the vector of a name holds both
// of (store.SearchNameVector). A word the english configuration reads as no lexeme, a stop word, is
// no clause, as plainto_tsquery leaves it out of a query, unless it is the last word read as the
// start of a word. So, with the last word whole, a name holds every clause exactly where its
// english vector holds every word of the query, as the title list read it before this statement;
// the start of a word is both forms marked :*, Postgres's prefix match. The names that match are
// read through search_items_name_words.
//
// The split is the query's name words where they hold a lexeme the query's own words do not, as
// for `world-class-search.md`, which Postgres's parser keeps as one host name.
//
// The completions are the searchCompletions words of the vocabulary that start with $6 or with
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
  select w.at, w.at = cardinality($2::text[]) and $3::boolean as prefix,
         plainto_tsquery('simple', w.word)::text as typed, plainto_tsquery('english', w.word)::text as stemmed
    from unnest($2::text[]) with ordinality as w(word, at)),
name_query as (
  select coalesce(string_agg('(' || c.clause || ')', ' & ' order by c.at), '') as tsq
    from (select at, case when prefix then concat_ws(' | ', nullif(typed, '') || ':*', nullif(stemmed, '') || ':*')
                          when stemmed <> '' then concat_ws(' | ', nullif(typed, ''), stemmed) end as clause
            from words) c
   where c.clause <> ''),
named as (
  select n.ctid
    from name_query q, search_items n
   where $4::boolean and q.tsq <> '' and n.name <> '' and %[3]s @@ q.tsq::tsquery
   limit %[2]d),
prefixes as (
  select distinct x.low
    from (select $6::text as low union all select s from unnest(ts_lexize('english_stem', $6::text)) s) x
   where $6::text <> '' and x.low ~ '^[a-z]+$' and rtrim(x.low, 'z') <> ''),
ranges as (
  select p.low, left(rtrim(p.low, 'z'), -1) || chr(ascii(right(rtrim(p.low, 'z'), 1)) + 1) as high
    from prefixes p
   where not exists (select from prefixes o where o.low <> p.low and starts_with(p.low, o.low))),
completions as (
  select l.lexeme, sum(l.ndoc) as items
    from ranges x
    join search_term_stats l
      on l.project_key = any(coalesce($7::text[], array(select key from projects)))
     and l.lexeme >= x.low and l.lexeme < x.high and starts_with(l.lexeme, x.low)
   where l.lexeme ~ '^[a-z]+$'
     and l.lexeme <> all(array[$6::text] || coalesce(ts_lexize('english_stem', $6::text), '{}'))
   group by l.lexeme
   order by items desc, l.lexeme
   limit %[1]d)
select q.tsq,
       coalesce((select array_agg(ctid::text) from named), '{}'),
       case when $5::boolean and exists (select from unnest(tsvector_to_array(to_tsvector('english', array_to_string($2::text[], ' ')))) l
                                          where not l = any(tsvector_to_array(to_tsvector('english', $1::text))))
            then array_to_string($2::text[], ' ') else '' end,
       coalesce((select string_agg(s.word, ' ' order by c.items desc, c.lexeme)
                   from completions c
                   cross join lateral (select v.word
                                         from unnest(array[c.lexeme, c.lexeme || 'e', c.lexeme || 'y', c.lexeme || 's',
                                                           c.lexeme || 'ing', c.lexeme || 'ed']) with ordinality as v(word, at)
                                        where ts_lexize('english_stem', v.word) = array[c.lexeme]
                                        order by v.at limit 1) s), '')
  from name_query q`, searchCompletions, contracts.SearchKindDepth+1, store.SearchNameVector("n.name"))

// readSearchNames runs the names statement on querier for parameters' search of the present, whose
// query engine read, reading the names that match only where the search's statements read a title
// list (titles), and answers what the bm25 read binds. The keystroke tier of a query that writes no
// operator reads its last word as the start of a word, and completes it where it is two or more
// letters (searchCompletable); a query that writes a file name reads its last word whole. querier
// is the pool (runSearch), not the search's transaction: the bm25 read's plan settings, which that
// transaction opens with, turn off the bitmap scan, the one scan of a GIN index, and leave the
// names' read a whole table's scan (searchBM25ReadPlanSettings).
func readSearchNames(ctx context.Context, querier searchQuerier, parameters searchParameters, engine searchEngine, titles bool) (searchNames, error) {
	words, fileName := store.SearchNameOfQuery(engine.ranked)
	keystroke := parameters.keywordsOnly && engine.conditions == ""
	completion, projects := "", []string(nil)
	if last := len(words) - 1; keystroke && !fileName && last >= 0 && searchCompletable.MatchString(words[last]) {
		completion, projects = words[last], completionProjects(parameters)
	}
	if words == nil {
		words = []string{}
	}
	names := searchNames{ranked: engine.ranked, name: strings.Join(words, " "), byName: keystroke || fileName}
	var split, completions string
	if err := querier.QueryRow(ctx, searchNamesSQL, engine.ranked, words, keystroke && !fileName, titles, keystroke,
		completion, projects).Scan(&names.query, &names.items, &split, &completions); err != nil {
		return searchNames{}, fmt.Errorf("read the search's names: %w", err)
	}
	if len(names.items) > contracts.SearchKindDepth {
		names.items, names.many = []string{}, true
	}
	if typed := strings.TrimSpace(engine.ranked + " " + split); keystroke && (split != "" || completions != "") {
		names.ranked = strings.TrimSpace(typed + " " + typed + " " + completions)
		names.name = strings.TrimSpace(names.name + " " + completions)
	}
	return names, nil
}

// completionProjects is the projects whose vocabulary completes a search's last word: the projects
// it names that the reader may read, and with none named every project the reader sees, nil where
// that is every project.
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
