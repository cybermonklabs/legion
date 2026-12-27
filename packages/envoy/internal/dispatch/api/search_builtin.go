package api

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const searchBuiltinPath = "builtin"

const (
	searchBuiltinOrder     = "order by first, second, written_at desc, id"
	searchBuiltinReadOrder = "order by list, first, second, written_at desc, id, kind"
)

func searchBuiltinMatched(projects searchProjectScope, kinds searchKinds, p searchBM25Params, nameWords string) string {
	return `matched as materialized (
  select c.kind, c.id, c.written_at, c.first, c.second, c.titled
    from public.dispatch_search_builtin_candidates($1, ` + nameWords + `, (` + searchParam(p.must) + `)::tsquery, ` +
		searchCandidateFilters(projects, kinds, p) + `, ` + searchCandidateCredential(p) + `) c)`
}

func searchBuiltinProjectedComments(p searchBM25Params) string {
	return fmt.Sprintf(`(select %[1]s as list, 'comment' as kind, candidate.id, candidate.written_at,
          %[2]s
   %[3]s
  where projected.search @@ %[4]s%[5]s
  %[6]s
  limit %[7]d)`, store.QuoteLiteral(searchListKeyword), store.BuiltinSearchScore("projected.search"),
		searchBM25ProjectedComments(searchBM25StatusCommentsWhere(`numnode(plainto_tsquery('english', $1)) > 0`), p),
		searchBM25AnyWord("$1"), searchBM25ProjectedCondition(p), searchBuiltinOrder, contracts.SearchKindDepth)
}

func searchBuiltinReadSQL(projects searchProjectScope, window searchWindow, kinds searchKinds, missing store.SearchIndexSet) (read string, names bool) {
	p := searchBM25ReadParams(window)
	var lists []string
	listed := func(list, kind, titled string) {
		lists = append(lists, fmt.Sprintf(`(select %[1]s as list, kind, id, written_at, first, second
   from matched where kind = %[2]s%[3]s
  %[4]s limit %[5]d)`, store.QuoteLiteral(list), store.QuoteLiteral(kind), titled, searchBuiltinOrder, contracts.SearchKindDepth))
	}
	for index, kind := range searchIndexedKinds {
		if kinds&(1<<index) != 0 {
			continue
		}
		listed(searchListKeyword, kind, "")
		if searchBM25Named(kind) {
			names = true
			listed(searchListTitle, kind, " and titled")
		}
	}
	if len(lists) == 0 {
		return "", false
	}
	nameWords := "null"
	if names {
		nameWords = searchBM25NameQuery(p)
	}
	ctes := []string{searchBuiltinMatched(projects, kinds, p, nameWords)}
	if kinds&(1<<searchCommentKind) == 0 {
		ctes = append(ctes, store.BuiltinSearchWords, searchBM25StatusComments(projects, p))
		lists = append(lists, searchBuiltinProjectedComments(p))
	}
	if !missing.Has(searchBM25NewestIndex) {
		lists = append(lists, searchBM25NewestSQLFor(projects, p, kinds))
	}
	return `with ` + strings.Join(ctes, ",\n     ") + `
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
