package searchkit

import (
	"context"
	"errors"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func searchBM25FusedWithItem(p searchBM25Params, condition string) string {
	return `exists (select from search_items s where s.kind = f.kind and s.id = f.id and (` + condition + ` or ` + searchBM25StatusItem(p) + `) offset 0)`
}

func searchBM25FusedMeets(projects searchProjectScope, kinds SearchKinds, p searchBM25Params) string {
	must := searchParam(p.must)
	meets := searchBM25Matches(p) + ` and (` + must + ` = '' or s.search @@ ` + must + `::tsquery)`
	if p.vectors != 0 {
		meets = searchBM25Counted(searchBM25Label(projects), projects, kinds, p)
	}
	return searchBM25FusedWithItem(p, meets)
}

func searchBM25FusedLabeled(projects searchProjectScope, kinds SearchKinds, p searchBM25Params) string {
	return searchBM25FusedWithItem(p, searchBM25Counted(searchBM25Label(projects), projects, kinds, p))
}

func searchBM25Totals(projects searchProjectScope, kinds SearchKinds, p searchBM25Params, missing store.SearchIndexSet) string {
	count := searchParam(p.count) + `::bigint`
	if missing.Has(searchBM25CountIndex) {
		count = `(select count(*) from fused_lists f
    where ` + searchBM25FusedLabeled(projects, kinds, p) + `)`
	}
	unmatched := `(select count(*) from fused_lists f
    where not ` + searchBM25FusedMeets(projects, kinds, p) + `)`
	return `counted as (select ` + count + ` as matched),
totals as (
  select least((select matched from counted), ` + strconv.Itoa(searchTotalCap) + `) + ` + unmatched + ` as total,
         (select count(*) from fused) as reachable,
         (select matched from counted) > ` + strconv.Itoa(searchTotalCap) + ` as capped
),
`
}

func searchBM25Matches(p searchBM25Params) string {
	return searchBM25MatchesOn(p, "s.search")
}

func searchBM25MatchesOn(p searchBM25Params, vector string) string {
	words, must := searchParam(p.words), searchParam(p.must)
	return `(numnode(plainto_tsquery('english', ` + words + `)) > 0 and ` + vector + ` @@ ` + searchBM25AnyWord(words) + `
          or numnode(plainto_tsquery('english', ` + words + `)) = 0 and ` + must + ` <> '' and ` + vector + ` @@ ` + must + `::tsquery)`
}

func searchBM25Counted(label string, projects searchProjectScope, kinds SearchKinds, p searchBM25Params) string {
	return label + ` and ` + searchBM25Matches(p) + searchBM25Filters(projects, kinds, p)
}

func searchBM25CountLabel(projects searchProjectScope, lists SearchKeywordLists) string {
	if lists == SearchOneKeywordList {
		return "(" + projects.of("s.project_key") + ")"
	}
	return searchBM25Label(projects)
}

func searchBM25CountSQL(projects searchProjectScope, kinds SearchKinds, p searchBM25Params) string {
	return `select count(*) from (` + searchBM25CountMatches(projects, kinds, p, "1", "1") + `
   limit ` + strconv.Itoa(searchTotalCap+1) + `) matched`
}

func searchBM25CountKeysSQL(projects searchProjectScope, kinds SearchKinds, p searchBM25Params) string {
	p.without = p.viewer + 1
	return `select matched.kind, matched.id from (` + searchBM25CountMatches(projects, kinds, p, "s.kind, s.id", "'comment'::text, candidate.id") + `
   limit ` + searchParam(p.without+2) + `::bigint) matched(kind, id)`
}

func searchBM25CountMatches(projects searchProjectScope, kinds SearchKinds, p searchBM25Params, item, comment string) string {
	matches := `select ` + item + ` from search_items s where ` + searchBM25Counted(searchBM25CountLabel(projects, p.lists), projects, kinds, p)
	if kinds&(1<<SearchCommentKind) == 0 {
		matches += ` and not ` + searchBM25StatusItem(p) + `
  union all
  select ` + comment + ` ` + searchBM25ProjectedComments(projects, p, "true", searchBM25FiltersOn(projects, 0, p, "")) + `
   where ` + searchBM25MatchesOn(p, "projected.search") + searchBM25ProjectedCondition(p)
	}
	return matches
}

func countBM25(ctx context.Context, tx pgx.Tx, parameters SearchParameters, read searchBM25Read) (searchBM25Read, error) {
	if !parameters.countsAfter(read) {
		return read, nil
	}
	matched, err := countMatched(ctx, tx, parameters, read.engine)
	if err != nil {
		return searchBM25Read{}, err
	}
	read.matched = matched
	return read, nil
}

func (p SearchParameters) countsAfter(read searchBM25Read) bool {
	return read.matched == nil && p.bm25Count() != ""
}

func (p SearchParameters) beforeCount(read searchBM25Read) searchBM25Read {
	if p.countsAfter(read) {
		read.matched = new(int64)
	}
	return read
}

func countAfterPage(ctx context.Context, tx pgx.Tx, parameters SearchParameters, read searchBM25Read, page *searchPage, outcome func(error) string) error {
	if parameters.Versions != nil || !parameters.countsAfter(read) {
		return nil
	}
	clock := parameters.boundClock()
	started := clock.Now()
	err := setSearchRemainingBound(ctx, tx, parameters, read.deadline, 0)
	if err == nil {
		read, err = countBM25(ctx, tx, parameters, read)
	}
	ended := outcome(err)
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		ended = core.SearchOutcomeTimedOut
	}
	SearchTraceOf(ctx).recordPart(searchStepCount, clock.Now().Sub(started), ended)
	switch {
	case err == nil:
		page.Total += int(min(*read.matched, searchTotalCap))
		page.TotalCapped = *read.matched > searchTotalCap
	case page.holdsCallersPage(parameters) && ended == core.SearchOutcomeTimedOut:
		page.Total, page.TotalCapped = page.Reachable, true
	default:
		return err
	}
	return nil
}

func countMatched(ctx context.Context, tx pgx.Tx, parameters SearchParameters, engine searchEngine) (*int64, error) {
	if callerScreens(tx) && parameters.Versions != nil {
		return countCallerMatches(ctx, tx, parameters, engine)
	}
	scan, reset := parameters.countScan()
	batch := &pgx.Batch{}
	for _, setting := range scan {
		store.QueueExec(batch, "set the capped count's settings", setting)
	}
	var matched int64
	if err := store.QueueReadAsOwner(ctx, tx, batch, store.OwnerPicksSearchCandidates, func(batch *pgx.Batch) {
		batch.Queue(parameters.bm25Count(), searchBM25CountArguments(parameters, engine)...).QueryRow(func(row pgx.Row) error {
			return row.Scan(&matched)
		})
	}); err != nil {
		return nil, err
	}
	for _, setting := range reset {
		store.QueueExec(batch, "set the capped count's settings back", setting)
	}
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return nil, err
	}
	return &matched, nil
}

func (p SearchParameters) bm25Count() string {
	return p.bm25CountFrom(false)
}

func (p SearchParameters) bm25CountKeys() string {
	return p.bm25CountFrom(true)
}

func (p SearchParameters) bm25CountFrom(keys bool) string {
	statements := p.statements()
	count, window := statements.bm25Count, searchSince
	switch several, until := p.projectScope() == searchSeveralProjects, p.Until != nil; {
	case several && until:
		count, window = statements.bm25CountSeveralUntil, searchUntil
	case several:
		count = statements.bm25CountSeveral
	case until:
		count, window = statements.bm25CountUntil, searchUntil
	}
	if keys {
		count = statements.bm25CountKeys[p.projectScope()][window]
	}
	if p.countsAuthorFirst() {
		return searchBM25AuthorCount(count, searchBM25ReadParams(window))
	}
	return count
}

func countCallerMatches(ctx context.Context, tx pgx.Tx, parameters SearchParameters, engine searchEngine) (*int64, error) {
	statement, arguments := parameters.bm25CountKeys(), searchBM25CountArguments(parameters, engine)
	counted := searchDropped{kinds: []string{}, ids: []string{}}
	var visible, dropped int64
	for rounds := 1; ; rounds++ {
		want := searchTotalCap + 1 - visible
		var found searchDropped
		scan, reset := parameters.countScan()
		batch := &pgx.Batch{}
		for _, setting := range scan {
			store.QueueExec(batch, "set the capped count's settings", setting)
		}
		if err := store.QueueReadAsOwner(ctx, tx, batch, store.OwnerPicksSearchCandidates, func(batch *pgx.Batch) {
			batch.Queue(statement, counted.after(arguments, want)...).Query(func(rows pgx.Rows) error {
				var kind, id string
				_, err := pgx.ForEachRow(rows, []any{&kind, &id}, func() error {
					found.kinds, found.ids = append(found.kinds, kind), append(found.ids, id)
					return nil
				})
				return err
			})
		}); err != nil {
			return nil, err
		}
		for _, setting := range reset {
			store.QueueExec(batch, "set the capped count's settings back", setting)
		}
		if err := tx.SendBatch(ctx, batch).Close(); err != nil {
			return nil, err
		}
		seen, err := callerSeesKeys(ctx, tx, found.kinds, found.ids)
		if err != nil {
			return nil, err
		}
		for _, visibleKey := range seen {
			if visibleKey {
				visible++
			} else {
				dropped++
			}
		}
		if visible > searchTotalCap || int64(len(found.ids)) < want {
			noteCallerScreen(ctx, "count", rounds, int(dropped))
			return &visible, nil
		}
		counted.add(found)
	}
}
