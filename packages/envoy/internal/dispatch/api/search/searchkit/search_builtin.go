package searchkit

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const searchBuiltinPath = "builtin"

// builtinSearchWords is the common table expression that holds each word of $1, a question's words, as a query of its
// own. builtinSearchScore reads it.
const builtinSearchWords = `builtin_words as materialized (
  select array_agg(('''' || replace(replace(word, '\', '\\'), '''', '''''') || '''')::tsquery) as each
    from unnest(tsvector_to_array(to_tsvector('english', $1))) word)`

// builtinSearchScore renders the two columns that order a vector in the built-in ranking, each the lower the better:
// how many of the words of $1 it holds, then PostgreSQL's own rank.
func builtinSearchScore(vector string) string {
	return `-(select count(*) from unnest((select each from builtin_words)) word where ` + vector + ` @@ word)::float8 as first,
            -ts_rank(` + vector + `, ` + searchBM25AnyWord("$1") + `)::float8 as second`
}

const searchVectorByteLimit = 1 << 20

func searchNameFits(search, name string) string {
	return fmt.Sprintf(`pg_column_size(%[1]s) + pg_column_size(%[2]s) - 3 * (length(%[1]s) + length(%[2]s)) < %[3]d`, search, name, searchVectorByteLimit)
}

const (
	searchBuiltinOrder     = "order by first, second, written_at desc, id"
	searchBuiltinReadOrder = searchBM25ReadOrder
)

func searchBuiltinMatched(projects searchProjectScope, kinds SearchKinds, p searchBM25Params, everyWord string, named []string) string {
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
     and not %[8]s`,
			body, builtinSearchScore("v.search"), titled, searchNameFits("w.search", "w.name"), searchBM25Label(projects), matches,
			searchBM25Filters(projects, kinds, p), searchBM25StatusItem(p))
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
  limit %[7]d)`, store.QuoteLiteral(searchListKeyword), builtinSearchScore("projected.search"),
		searchBM25ProjectedComments(projects, p, `numnode(plainto_tsquery('english', $1)) > 0`, searchBM25FiltersOn(projects, 0, p, "")),
		searchBM25AnyWord("$1"), searchBM25ProjectedCondition(p), searchBuiltinOrder, contracts.SearchKindDepth)
}

func searchBuiltinReadSQL(projects searchProjectScope, window searchWindow, kinds SearchKinds, missing store.SearchIndexSet, without int) (read string, names bool) {
	p := searchBM25ReadParams(window)
	p.without = without
	var lists []string
	listed := func(list, kind, which string) {
		lists = append(lists, fmt.Sprintf(`(select %[1]s as list, kind, id, written_at, first, second
   from matched where kind = %[2]s and %[3]s
  %[4]s limit %[5]d)`, store.QuoteLiteral(list), store.QuoteLiteral(kind), which, searchBuiltinOrder, contracts.SearchKindDepth))
	}
	var named []string
	for index, kind := range SearchIndexedKinds {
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
	if kinds&(1<<SearchCommentKind) == 0 {
		lists = append(lists, searchBuiltinProjectedComments(projects, p))
	}
	if !missing.Has(searchBM25NewestIndex) {
		lists = append(lists, searchBM25NewestSQL(p, kinds, searchBM25Label(projects), searchBM25Filters(projects, kinds, p),
			searchBM25FiltersOn(projects, kinds, p, searchBM25NewestCommentVector(searchParam(p.viewer)))))
	}
	everyWord := ""
	if names {
		everyWord = `plainto_tsquery('english', ` + searchBM25NameQuery(p) + `)`
	}
	return `with ` + builtinSearchWords + `,
     ` + searchBuiltinMatched(projects, kinds, p, everyWord, named) + `
select list, kind, id, written_at, ` + searchBM25Loose + `
  from (` + strings.Join(lists, "\n        union all\n        ") + `) lists
 ` + searchBuiltinReadOrder, names
}

func (p SearchParameters) builtinRead() (read string, names bool) {
	statements, window := p.statements(), searchSince
	if p.Until != nil {
		window = searchUntil
	}
	return statements.builtinRead[p.projectScope()][window], statements.builtinReadNames
}
