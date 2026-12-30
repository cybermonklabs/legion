package api

import (
	"context"
	"fmt"
	"math/bits"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const searchAuthorWordsFunction = "search_author_words"

const searchAuthorCountSavepoint = "search_author_count"

var searchAuthorCountScan = slices.Concat(
	[]string{"savepoint " + searchAuthorCountSavepoint},
	strings.Split(searchBM25ReadPlanReset, "; "),
	[]string{searchCountWorkMem, `set local plan_cache_mode = force_custom_plan`},
)

const searchAuthorCountReset = "rollback to savepoint " + searchAuthorCountSavepoint

func (p searchParameters) countsAuthorFirst() bool {
	return p.author != "" && !p.missingIndexes.Has(store.SearchAuthorIndex) && !p.missingIndexes.Has(searchBM25CountIndex)
}

func (p searchParameters) readsAuthorItems() bool {
	if p.matched == nil {
		return false
	}
	if len(searchIndexedKinds)-bits.OnesCount8(uint8(p.kinds.candidateKinds())) == 1 {
		return *p.matched <= searchBM25ConditionCutoff
	}
	return *p.matched <= searchTotalCap
}

func countAuthorFirst(ctx context.Context, tx pgx.Tx, parameters searchParameters, engine searchEngine, deadline time.Time) (*int64, error) {
	if !parameters.countsAuthorFirst() {
		return nil, nil
	}
	return countMatched(ctx, tx, parameters, engine, deadline)
}

func searchBM25AuthorFirst(kind, anyWord, filters, author, must, ordered string, cutoff int) (cte, scan string) {
	matched := "author_" + kind
	words := fmt.Sprintf(`case when %[1]s = '' then %[2]s else %[2]s && %[1]s::tsquery end`, must, searchBM25AnyWord("$1"))
	answered := fmt.Sprintf(`%[1]s <> '' and (select count(*) from %[2]s) <= %[3]d`, author, matched, cutoff)
	cte = fmt.Sprintf(`%[1]s as materialized (
  select s.kind, s.id, s.written_at, s.ctid as item, s.name, true as body, null::float8 as score
    from search_items s
   where s.ctid = any(array(select w.item from public.%[2]s(%[3]s, %[4]s, %[5]s) w
                             where %[3]s <> '' and numnode(plainto_tsquery('english', $1)) > 0))
     and (s.kind = %[4]s) is true and %[6]s%[7]s
   limit %[8]d)`, matched, searchAuthorWordsFunction, author, store.QuoteLiteral(kind), words, anyWord, filters, cutoff+1)
	return cte, fmt.Sprintf(`(select matched.kind, matched.id, matched.written_at, matched.item, matched.name, matched.body, matched.score
   from %[1]s matched
  where %[2]s)
union all
(select unmatched.kind, unmatched.id, unmatched.written_at, unmatched.item, unmatched.name, unmatched.body, unmatched.score
   from (%[3]s) unmatched
  where not (%[2]s))`, matched, answered, ordered)
}
