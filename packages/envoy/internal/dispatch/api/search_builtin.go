package api

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const searchBuiltinPath = "builtin"

const searchVectorByteLimit = 1 << 20

const searchBuiltinWords = `builtin_words as materialized (
  select array_agg(('''' || replace(replace(word, '\', '\\'), '''', '''''') || '''')::tsquery) as each
    from unnest(tsvector_to_array(to_tsvector('english', $1))) word)`

const searchBuiltinNameFits = `(case
  when pg_column_size(w.search) + pg_column_size(w.name) - 3 * (length(w.search) + length(w.name)) < %[1]d then true
  else (select coalesce(sum(letters + case when run > 0 then mod(letters, 2) + 2 + 2 * places else 0 end), 0) < %[1]d
          from (select run, sum(octet_length(lexeme)) as letters, sum(places) as places
                  from (select lexeme, places, count(*) filter (where places > 0) over (order by lexeme desc) as run
                          from (select lexeme, least(256, count(distinct least(16383, place)) filter (where place is not null)) as places
                                  from (select lexeme collate "C" as lexeme, place::int as place
                                          from unnest(w.name) left join lateral unnest(positions) p(place) on true
                                        union all
                                        select lexeme collate "C", place::int + (select coalesce(max(p.place), 0) from unnest(w.name), unnest(positions) p(place))
                                          from unnest(w.search) left join lateral unnest(positions) p(place) on true) placed
                                 group by lexeme) merged) entries
                 group by run) runs)
  end)`

func searchBuiltinScore(vector string) string {
	return `-(select count(*) from unnest((select each from builtin_words)) word where ` + vector + ` @@ word)::float8 as first,
            -ts_rank(` + vector + `, ` + searchBM25AnyWord("$1") + `)::float8 as second`
}

const (
	searchBuiltinOrder     = "order by first, second, written_at desc, id"
	searchBuiltinReadOrder = "order by list, first, second, written_at desc, id, kind"
)

// searchBuiltinMatched is the rows the built-in read lists: each row whose vector holds a word of
// the query ($1), with body true; and, where named lists a kind, each row of a named kind whose name
// holds every word of the name query (everyWord) and whose vector holds none, with body false. A
// name splits a word the parser keeps in one token, as legion in dispatch/legion/envoy
// (store.SearchNameWords), so a title can hold every word and its item's vector none. The second
// arm reads every row of the named kinds through search_items_kind_written_at, since no index holds
// the names' words, and takes no row the first arm takes. Its case tests the name before the
// vector, which PostgreSQL would test first by its costs: a document's vector is mostly stored out
// of line, and reading it for each of 61,250 documents cost about 170,000 buffers a search.
func searchBuiltinMatched(projects searchProjectScope, kinds searchKinds, p searchBM25Params, everyWord string, named []string) string {
	anyWord := `numnode(plainto_tsquery('english', $1)) > 0 and s.search @@ ` + searchBM25AnyWord("$1")
	titled := "false"
	if everyWord != "" {
		titled = `numnode(` + everyWord + `) > 0 and v.name @@ ` + everyWord
	}
	arm := func(body, matches string) string {
		return fmt.Sprintf(`select s.kind, s.id, s.written_at, scored.first, scored.second, scored.titled, %[1]s as body
    from search_items s
   cross join lateral (
     select %[2]s,
            %[3]s as titled
       from (select w.name, case when s.kind = 'document' and %[4]s
                                 then setweight(w.name, 'A') || w.search else w.search end as search
               from (select setweight(s.search, 'D', '{}'::text[]) as search, to_tsvector('english', s.name) as name offset 0) w
             offset 0) v
     offset 0) scored
   where %[5]s and %[6]s%[7]s
     and not (s.kind = 'comment' and %[8]s)`,
			body, searchBuiltinScore("v.search"), titled, fmt.Sprintf(searchBuiltinNameFits, searchVectorByteLimit), searchBM25Label(projects), matches,
			searchBM25Filters(projects, kinds, p), searchBM25StatusComment(searchParam(p.viewer)))
	}
	matched := arm("true", anyWord)
	if everyWord != "" && len(named) > 0 {
		quoted := make([]string, len(named))
		for i, kind := range named {
			quoted[i] = store.QuoteLiteral(kind)
		}
		matched += "\n  union all\n  " + arm("false", `s.kind in (`+strings.Join(quoted, ", ")+`) and s.name <> ''
     and numnode(`+everyWord+`) > 0
     and case when to_tsvector('english', s.name) @@ `+everyWord+` then not (`+anyWord+`) else false end`)
	}
	return "matched as materialized (\n  " + matched + ")"
}

func searchBuiltinProjectedComments(projects searchProjectScope, p searchBM25Params) string {
	return fmt.Sprintf(`(select %[1]s as list, 'comment' as kind, candidate.id, candidate.written_at,
          %[2]s
   %[3]s
  where projected.search @@ %[4]s%[5]s
  %[6]s
  limit %[7]d)`, store.QuoteLiteral(searchListKeyword), searchBuiltinScore("projected.search"),
		searchBM25ProjectedComments(projects, p, `numnode(plainto_tsquery('english', $1)) > 0`),
		searchBM25AnyWord("$1"), searchBM25ProjectedCondition(p), searchBuiltinOrder, contracts.SearchKindDepth)
}

func searchBuiltinReadSQL(projects searchProjectScope, window searchWindow, kinds searchKinds, missing store.SearchIndexSet) (read string, names bool) {
	p := searchBM25ReadParams(window)
	var lists []string
	listed := func(list, kind, which string) {
		lists = append(lists, fmt.Sprintf(`(select %[1]s as list, kind, id, written_at, first, second
   from matched where kind = %[2]s and %[3]s
  %[4]s limit %[5]d)`, store.QuoteLiteral(list), store.QuoteLiteral(kind), which, searchBuiltinOrder, contracts.SearchKindDepth))
	}
	var named []string
	for index, kind := range searchIndexedKinds {
		if kinds&(1<<index) != 0 {
			continue
		}
		listed(searchListKeyword, kind, "body")
		if searchBM25Named(kind) {
			named = append(named, kind)
			listed(searchListTitle, kind, "titled")
		}
	}
	names = len(named) > 0
	if len(lists) == 0 {
		return "", false
	}
	if kinds&(1<<searchCommentKind) == 0 {
		lists = append(lists, searchBuiltinProjectedComments(projects, p))
	}
	if !missing.Has(searchBM25NewestIndex) {
		lists = append(lists, searchBM25NewestSQL(kinds, searchBM25Label(projects), searchBM25Filters(projects, kinds, p),
			searchBM25FiltersOn(projects, kinds, p, searchBM25NewestCommentVector(searchParam(p.viewer)))))
	}
	everyWord := ""
	if names {
		everyWord = `plainto_tsquery('english', ` + searchBM25NameQuery(p) + `)`
	}
	return `with ` + searchBuiltinWords + `,
     ` + searchBuiltinMatched(projects, kinds, p, everyWord, named) + `
select list, kind, id, written_at
  from (` + strings.Join(lists, "\n        union all\n        ") + `) lists
 ` + searchBuiltinReadOrder, names
}

func (p searchParameters) builtinRead() (read string, names bool) {
	statements, window := p.statements(), searchSince
	if p.until != nil {
		window = searchUntil
	}
	return statements.builtinRead[p.projectScope()][window], statements.builtinReadNames
}
