package searchkit

import (
	"cmp"
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	searchConditionListed         = 1000
	searchConditionDocumentsShare = 4
	searchConditionMetShare       = 20
	searchConditionRowsName       = "condition_rows"
	searchNamedKinds              = SearchKinds(1<<searchIssueKind | 1<<searchDocumentKind)
)

var searchConditionScan, searchConditionScanReset = func() (set, reset []string) {
	set, reset = []string{"set local enable_bitmapscan = on", "set local work_mem = '64MB'"}, []string{"set local enable_bitmapscan = off", searchCountWorkMemReset}
	for _, setting := range []string{"max_parallel_workers_per_gather = 4", "min_parallel_table_scan_size = '64kB'", "parallel_setup_cost = 0", "parallel_tuple_cost = 0", "cpu_tuple_cost = 10"} {
		name, _, _ := strings.Cut(setting, " ")
		set, reset = append(set, "set local "+setting), append(reset, "set local "+name+" to default")
	}
	return set, reset
}()

type searchConditionRows struct {
	kinds, items []string
	matched      *int64
}

func (r *searchConditionRows) add(kind, item string) {
	r.kinds, r.items = append(r.kinds, kind), append(r.items, item)
}

func (r *searchConditionRows) scanEach(asked SearchKinds) {
	for at, kind := range SearchIndexedKinds {
		if asked&(1<<at) == 0 {
			r.add(kind, "")
		}
	}
}

func searchReadsConditionRows(parts SearchQueryParts, path searchBM25Path, missing store.SearchIndexSet) bool {
	return parts.Words && (path == searchBM25FromProjects || parts.Conditions && path != searchBM25Wide) && !missing.Has(searchBM25CountIndex)
}

func (p SearchParameters) readsConditionRows(parts SearchQueryParts, path searchBM25Path) bool {
	return (p.lists == SearchOneKeywordList || path == searchBM25FromProjects) && searchReadsConditionRows(parts, path, p.missingIndexes)
}

func searchConditionOf(projects searchProjectScope, p searchBM25Params, parts SearchQueryParts) string {
	label := searchBM25CountLabel(projects, SearchOneKeywordList)
	if !parts.Conditions {
		return label + ` and ` + searchParam(p.must) + ` = '' and s.search @@ ` + searchBM25AnyWord("$1")
	}
	must := searchParam(p.must) + `::tsquery`
	return label + ` and s.search @@ ` + must + `
   and (` + searchConditionRanksEveryWord(must) + ` or s.search @@ ` + searchBM25AnyWord("$1") + `) is true`
}

func searchConditionRanksEveryWord(must string) string {
	return `plainto_tsquery('english', $1) @> querytree(` + must + `)::tsquery`
}

func searchConditionMetRows(projects searchProjectScope, p searchBM25Params, kinds SearchKinds, parts SearchQueryParts) string {
	met := `
  from search_items s
 where ` + searchConditionOf(projects, p, parts) + searchBM25KindFilter(kinds) + `
   and ` + searchBM25AuthorFilter(p) + `
   and (` + searchParam(p.since) + `::timestamptz is null or s.kind = 'issue' or s.written_at >= ` + searchParam(p.since) + `)`
	if p.until > 0 {
		met += `
   and (` + searchParam(p.until) + `::timestamptz is null or s.kind = 'issue' or s.written_at < ` + searchParam(p.until) + `)`
	}
	return met
}

func searchConditionMetSQL(projects searchProjectScope, window searchWindow, kinds SearchKinds, parts SearchQueryParts) string {
	p := searchBM25Params{must: 3, author: 4, since: 5, seen: 6}
	if window == searchUntil {
		p.until, p.seen = 6, 7
	}
	return `select s.ctid::text` + searchConditionMetRows(projects, p, kinds, parts) + "\n limit " + searchParam(p.seen)
}

func (p SearchParameters) conditionMet(engine searchEngine, asked SearchKinds, most int) (statement string, arguments []any) {
	arguments = []any{engine.ranked, p.readProjectArgument(), engine.conditions, p.Author, p.Since}
	if p.Until != nil {
		arguments = append(arguments, p.Until)
	}
	return searchConditionMetSQL(p.readScope(), p.conditionWindow(), asked, engine.parts()), append(arguments, most)
}

func searchConditionReadableSQL(projects searchProjectScope, p searchBM25Params, kinds SearchKinds, parts SearchQueryParts) string {
	met, most := "s.ctid = any($"+strconv.Itoa(p.viewer+1)+"::text[]::tid[])", "$"+strconv.Itoa(p.viewer+2)+"::bigint"
	filters, projected := searchBM25FiltersOn(projects, kinds, p, ""), "0"
	if kinds&(1<<SearchCommentKind) == 0 {
		filters += "\n     and not " + searchBM25StatusItem(p)
		projected = `(select count(*) from (select 1 ` + searchBM25ProjectedComments(projects, p, "true", searchBM25FiltersOn(projects, 0, p, "")) + `
   where ` + searchBM25MatchesOn(p, "projected.search") + searchBM25ProjectedCondition(p) + `
   limit ` + strconv.Itoa(searchTotalCap+1) + `) matched)`
	}
	return fmt.Sprintf(`with readable as materialized (
  select s.kind, s.ctid::text as item
    from search_items s
   where %[1]s%[2]s
   limit %[3]s)
select kind, item, 0 from readable
union all
select '', '', %[4]s + case when %[3]s is null or (select count(*) from readable) > %[5]d then 0
  else (select count(*) from (select 1 from search_items s where %[6]s%[2]s
   limit %[7]d) matched) end`, met, filters, most, projected, searchTotalCap, searchConditionOf(projects, p, parts), searchTotalCap+1)
}

func (p SearchParameters) conditionRows(ctx context.Context, tx pgx.Tx, engine searchEngine, path searchBM25Path, authored *int64, deadline time.Time) (searchConditionRows, error) {
	found, asked := searchConditionRows{kinds: []string{}, items: []string{}}, p.Kinds.candidateKinds()
	if path == searchBM25Author && authored != nil && *authored <= SearchKeywordListMatches {
		found.scanEach(asked)
		return found, nil
	}
	most := cmp.Or(p.lookedRows, searchConditionListed) * searchConditionMetShare
	met, err := p.rowsThatMeetTheCondition(ctx, tx, engine, asked, most+1)
	if err != nil {
		return found, fmt.Errorf("find the rows that meet the search's condition: %w", err)
	}
	if err := setSearchRemainingBound(ctx, tx, p, deadline, 0); err != nil {
		return found, err
	}
	rows, err := p.readableOf(ctx, tx, engine, asked, met, len(met) <= most)
	if err != nil {
		return found, fmt.Errorf("read which rows that meet the search's condition its reader may read: %w", err)
	}
	return rows, setSearchRemainingBound(ctx, tx, p, deadline, 0)
}

func (p SearchParameters) conditionWindow() searchWindow {
	if p.Until != nil {
		return searchUntil
	}
	return searchSince
}

func (p SearchParameters) rowsThatMeetTheCondition(ctx context.Context, tx pgx.Tx, engine searchEngine, asked SearchKinds, most int) (items []string, err error) {
	batch := &pgx.Batch{}
	for _, setting := range searchConditionScan {
		store.QueueExec(batch, "set the settings of the scan", setting)
	}
	statement, arguments := p.conditionMet(engine, asked, most)
	batch.Queue(statement, arguments...).Query(func(rows pgx.Rows) (err error) {
		items, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	err = tx.SendBatch(ctx, batch).Close()
	return items, err
}

func (p SearchParameters) readableOf(ctx context.Context, tx pgx.Tx, engine searchEngine, asked SearchKinds, met []string, whole bool) (searchConditionRows, error) {
	found, counted := searchConditionRows{kinds: []string{}, items: []string{}}, int64(0)
	var most *int64
	if !whole {
		most = new(int64(searchTotalCap + 1))
	}
	batch := &pgx.Batch{}
	batch.Queue(searchConditionReadableSQL(p.readScope(), searchBM25ReadParams(p.conditionWindow()), asked, engine.parts()), append(searchBM25CountArguments(p, engine), met, most)...).Query(func(rows pgx.Rows) error {
		var kind, item string
		var apart int64
		_, err := pgx.ForEachRow(rows, []any{&kind, &item, &apart}, func() error {
			if counted += apart; kind != "" {
				found.add(kind, item)
			}
			return nil
		})
		return err
	})
	for _, setting := range searchConditionScanReset {
		store.QueueExec(batch, "set the settings back", setting)
	}
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return found, err
	}
	if whole || len(found.items) > searchTotalCap {
		counted += int64(len(found.items))
	}
	found.matched = new(min(counted, searchTotalCap+1))
	if !whole {
		found.kinds, found.items = []string{}, []string{}
		found.scanEach(asked)
	}
	return found, nil
}

func searchConditionRowsCTE(after int) string {
	return fmt.Sprintf(`%s as materialized (
  select w.kind, nullif(w.item, '')::tid as item from unnest($%d::text[], $%d::text[]) w(kind, item))`, searchConditionRowsName, after+1, after+2)
}

func searchConditionRowsOf(kind string) string {
	return searchConditionRowsName + " c where c.kind = " + kind
}

func searchConditionRowsListed(kind string, listed int) string {
	return fmt.Sprintf("(select count(*) = count(c.item) and count(*) <= case %s when 'document' then %d else %d end from %s)",
		kind, listed/searchConditionDocumentsShare, listed, searchConditionRowsOf(kind))
}

func searchConditionRowsMatches(kind string, listed int) string {
	quoted := store.QuoteLiteral(kind)
	return fmt.Sprintf(`condition_%s as materialized (
  select s.kind, s.id, s.written_at, s.ctid as item, s.name
    from search_items s
   where %s and s.ctid = any(array(select c.item from %s)))`, kind, searchConditionRowsListed(quoted, listed), searchConditionRowsOf(quoted))
}

func searchConditionRowsTests(kind, tests string) string {
	rows := searchConditionRowsOf(store.QuoteLiteral(kind))
	return fmt.Sprintf(`case when (select count(c.item) > 0 from %[1]s) then s.ctid in (select c.item from %[1]s) else %[2]s end`, rows, tests)
}
