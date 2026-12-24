package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	searchroutes "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const searchBM25WideShare = 0.08

const searchBM25ProjectShares = `select coalesce(sum(m.frequency), 0)::float8
  from pg_class c
  join pg_namespace n on n.oid = c.relnamespace
  join pg_stats s on s.schemaname = n.nspname and s.tablename = c.relname and s.attname = 'project_key'
 cross join lateral unnest(s.most_common_vals::text::text[], s.most_common_freqs) as m(project, frequency)
 where c.oid = 'search_items'::regclass
   and m.project = any($1::text[])`

func countBM25(ctx context.Context, tx pgx.Tx, parameters searchroutes.SearchParameters, read searchBM25Read) (searchBM25Read, error) {
	statement := parameters.Bm25Count()
	if statement == "" {
		return read, nil
	}
	scan := parameters.CountScan()
	batch := &pgx.Batch{}
	for _, setting := range scan {
		store.QueueExec(batch, "set the capped count's settings", setting)
	}
	var matched int64
	batch.Queue(statement, searchBM25CountArguments(parameters, read.engine)...).QueryRow(func(row pgx.Row) error {
		return row.Scan(&matched)
	})
	if len(scan) > 0 {
		store.QueueExec(batch, "set the capped count's work_mem back", searchroutes.SearchCountWorkMemReset)
	}
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return searchBM25Read{}, err
	}
	if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(read.deadline.Sub(parameters.BoundClock().Now()))); err != nil {
		return searchBM25Read{}, err
	}
	read.matched = &matched
	return read, nil
}

const searchEngineReadingSQL = `select case when not q.operators then regexp_replace(q.text, '(?<=^[^"]*(?:"[^"]*"[^"]*)*):', ' ', 'g')
            when querytree(q.full)::text = 'T' then ''
            else coalesce((select string_agg(w.token, ' ' order by w.at)
                             from (select distinct on (lower(d.token)) d.token, d.at
                                     from ts_debug('english', $1) with ordinality
                                          as d(alias, description, token, dictionaries, dictionary, lexemes, at)
                                    where cardinality(d.lexemes) > 0
                                      and querytree(q.full)::tsquery @> plainto_tsquery('english', d.token)
                                    order by lower(d.token), d.at) w), '') end,
       case when q.operators then q.full::text else '' end,
       q.operators and q.full::text ~ '<(-|[0-9]+)>',
       q.operators and position(' | ' in q.full::text) > 0,
       q.operators and position('!' in regexp_replace(q.full::text, '''(?:[^'']|'''')*''', '', 'g')) > 0,
       numnode(q.full)
  from (select w.full, w.text, w.full <> coalesce(
                 (select string_agg('(' || p.alone::text || ')', ' & ' order by t.at)
                    from regexp_matches(w.text, '"[^"]*"|[^ \t\n\r\f\v()!&|<":]+', 'g') with ordinality as t(word, at)
                    cross join lateral (select phraseto_tsquery('english', t.word[1]) as alone) p
                   where numnode(p.alone) > 0)::tsquery, ''::tsquery)
                 or position('"' in $1) > 0 as operators
          from (select websearch_to_tsquery('english', r.text) as full, r.text
                  from (select ` + searchroutes.SearchWebsearchText + ` as text) r) w) q`

type searchQuerier interface {
	QueryRow(ctx context.Context, sql string, arguments ...any) pgx.Row
}

func readSearchEngine(ctx context.Context, querier searchQuerier, q string) (searchroutes.SearchEngine, error) {
	var engine searchroutes.SearchEngine
	if err := querier.QueryRow(ctx, searchEngineReadingSQL, q).Scan(&engine.Ranked, &engine.Conditions, &engine.Phrase, &engine.Or, &engine.Exclude, &engine.Nodes); err != nil {
		return searchroutes.SearchEngine{}, fmt.Errorf("read the search's query: %w", err)
	}
	return engine, nil
}

type searchBM25Read struct {
	lists, kinds, ids []string
	written           []time.Time
	engine            searchroutes.SearchEngine
	deadline          time.Time
	matched           *int64
	broadened         bool
	path              string
}

func searchBM25CountArguments(parameters searchroutes.SearchParameters, engine searchroutes.SearchEngine) []any {
	return append(searchBM25FilterArguments(parameters, engine), refs.VisibilityArg(parameters.Who), access.VisibilityArgument(parameters.Viewer))
}

func searchBM25FilterArguments(parameters searchroutes.SearchParameters, engine searchroutes.SearchEngine) []any {
	arguments := []any{engine.Ranked, parameters.ProjectArgument(), engine.Conditions, parameters.Status, parameters.Author, parameters.Since}
	if parameters.Until != nil {
		arguments = append(arguments, parameters.Until)
	}
	return arguments
}

func searchBM25ReadArguments(parameters searchroutes.SearchParameters, engine searchroutes.SearchEngine, names bool) []any {
	credential := refs.VisibilityArg(parameters.Who)
	if encoded, ok := credential.([]byte); ok {
		credential = string(encoded)
	}
	arguments := append(append([]any{pgx.QueryExecModeSimpleProtocol}, searchBM25FilterArguments(parameters, engine)...),
		credential, string(access.VisibilityArgument(parameters.Viewer)))
	if names {
		arguments = append(arguments, store.SearchNameWords(engine.Ranked))
	}
	return arguments
}

func readBM25(ctx context.Context, tx pgx.Tx, parameters searchroutes.SearchParameters, bound time.Duration) (searchBM25Read, error) {
	boundClock := parameters.BoundClock()
	started := boundClock.Now()
	var engine searchroutes.SearchEngine
	if parameters.Engine != nil {
		engine = *parameters.Engine
	} else {
		read, err := readSearchEngine(ctx, tx, parameters.Text)
		if err != nil {
			return searchBM25Read{}, err
		}
		engine = read
	}
	read, ran, err := readBM25As(ctx, tx, parameters, engine)
	if err != nil {
		return read, err
	}
	if broadened, ok := engine.Broadened(); ok && ran && len(read.ids) == 0 {
		if read, err = readBM25Broadened(ctx, tx, parameters, broadened, read, (bound-boundClock.Now().Sub(started))/2); err != nil {
			return read, err
		}
	}
	if _, err := tx.Exec(ctx, searchroutes.SearchBM25ReadPlanReset+"; "+store.StatementTimeoutSetting(bound-boundClock.Now().Sub(started))); err != nil {
		return searchBM25Read{path: read.path}, err
	}
	read.deadline = started.Add(bound)
	return read, nil
}

const searchBM25BroadenedSavepoint = "search_broadened_read"

const searchBroadenedReadEndedLine = "dispatch search: broadened read ended at its bound"

func readBM25Broadened(ctx context.Context, tx pgx.Tx, parameters searchroutes.SearchParameters, broadened searchroutes.SearchEngine, first searchBM25Read, bound time.Duration) (searchBM25Read, error) {
	if _, err := tx.Exec(ctx, "savepoint "+searchBM25BroadenedSavepoint+"; "+store.StatementTimeoutSetting(bound)); err != nil {
		return searchBM25Read{path: first.path}, err
	}
	read, _, err := readBM25As(ctx, tx, parameters, broadened)
	if err != nil {
		if !searchStatementEnded(err) || ctx.Err() != nil {
			return read, err
		}
		if _, err := tx.Exec(ctx, "rollback to savepoint "+searchBM25BroadenedSavepoint+"; release savepoint "+searchBM25BroadenedSavepoint); err != nil {
			return searchBM25Read{path: first.path}, err
		}
		slog.WarnContext(ctx, searchBroadenedReadEndedLine, "search_id", searchroutes.SearchTraceOf(ctx).RecordID(),
			"timeout_ms", store.StatementTimeout(bound).Milliseconds(), "search_key", parameters.LogKey)
		return first, nil
	}
	if _, err := tx.Exec(ctx, "release savepoint "+searchBM25BroadenedSavepoint); err != nil {
		return searchBM25Read{path: read.path}, err
	}
	if len(read.ids) == 0 {
		return first, nil
	}
	read.broadened = true
	return read, nil
}

func readBM25As(ctx context.Context, tx pgx.Tx, parameters searchroutes.SearchParameters, engine searchroutes.SearchEngine) (read searchBM25Read, ran bool, err error) {
	path, err := searchBM25PathFor(ctx, tx, parameters, engine)
	if err != nil {
		return searchBM25Read{}, false, err
	}
	read = searchBM25Read{engine: engine, path: path.String()}
	statement, names := parameters.Bm25Read(path)
	if statement == "" {
		return read, false, nil
	}
	rows, err := tx.Query(ctx, statement, searchBM25ReadArguments(parameters, engine, names)...)
	if err != nil {
		return searchBM25Read{path: read.path}, true, err
	}
	answered, err := scanBM25Read(rows, engine)
	if err != nil {
		return searchBM25Read{path: read.path}, true, err
	}
	answered.path = read.path
	return answered, true, nil
}

func searchBM25PathFor(ctx context.Context, tx pgx.Tx, parameters searchroutes.SearchParameters, engine searchroutes.SearchEngine) (searchroutes.SearchBM25Path, error) {
	switch {
	case parameters.MissingIndexes.Has(searchroutes.SearchBM25Index) || parameters.Filtered() || engine.Conditions != "":
		return searchroutes.SearchBM25Narrow, nil
	case parameters.ProjectScope() == searchroutes.SearchOneProject && parameters.Project == "":
		if parameters.Viewer.Restricted {
			return searchroutes.SearchBM25Narrow, nil
		}
		return searchroutes.SearchBM25Wide, nil
	}
	projects := parameters.ReadableProjects()
	if len(projects) == 0 {
		return searchroutes.SearchBM25Narrow, nil
	}
	var share float64
	if err := tx.QueryRow(ctx, searchBM25ProjectShares, projects).Scan(&share); err != nil {
		return 0, fmt.Errorf("read the share of search_items the search's projects hold: %w", err)
	}
	if share >= searchBM25WideShare {
		return searchroutes.SearchBM25Wide, nil
	}
	return searchroutes.SearchBM25Narrow, nil
}

func scanBM25Read(rows pgx.Rows, engine searchroutes.SearchEngine) (searchBM25Read, error) {
	defer rows.Close()
	read := searchBM25Read{engine: engine}
	for rows.Next() {
		var list, kind, id string
		var written time.Time
		if err := rows.Scan(&list, &kind, &id, &written); err != nil {
			return searchBM25Read{}, err
		}
		read.lists, read.kinds, read.ids = append(read.lists, list), append(read.kinds, kind), append(read.ids, id)
		read.written = append(read.written, written)
	}
	if err := rows.Err(); err != nil {
		return searchBM25Read{}, err
	}
	return read, nil
}

func searchBM25StatementArguments(arguments []any, read searchBM25Read) []any {
	lists, kinds, ids, written := read.lists, read.kinds, read.ids, read.written
	if lists == nil {
		lists, kinds, ids, written = []string{}, []string{}, []string{}, []time.Time{}
	}
	if read.broadened {
		arguments[0] = searchBroadenedSnippetQuery(read.engine.Ranked)
	}
	arguments = append(arguments, read.engine.Ranked, read.engine.Conditions, lists, kinds, ids, written)
	if read.matched != nil {
		arguments = append(arguments, *read.matched)
	}
	return arguments
}

func searchBroadenedSnippetQuery(ranked string) string {
	words := strings.Fields(ranked)
	for index, word := range words {
		words[index] = `"` + word + `"`
	}
	return strings.Join(words, " OR ")
}

var searchItemsNotFilledRefusal = apicode.Refusal{Condition: apicode.SearchItemsUnfilled, Code: apicode.SearchItemsNotFilled}

func (s *server) prepareSearchOfThePresent(ctx context.Context) (store.SearchIndexSet, error) {
	if err := s.searchItemsReady(ctx); err != nil {
		return 0, err
	}
	missing, err := s.searchIndexesMissing(ctx)
	if err != nil {
		return 0, err
	}
	return missing, s.drainSearchItemsBeforeSearch(ctx)
}

func (s *server) searchIndexesMissing(ctx context.Context) (store.SearchIndexSet, error) {
	if s.searchIndexesBuilt.Load() {
		return 0, nil
	}
	missing, err := s.deps.Store.MissingSearchIndexes(ctx)
	if err != nil {
		return 0, err
	}
	if missing == 0 {
		s.searchIndexesBuilt.Store(true)
	}
	return missing, nil
}

func (s *server) searchItemsReady(ctx context.Context) error {
	if s.searchItemsFilled.Load() {
		return nil
	}
	done, err := s.deps.Store.SearchItemsFillDone(ctx)
	if errors.Is(err, store.ErrSearchItemsFillGone) {
		slog.ErrorContext(ctx, searchItemsFillGoneLine, "error", err)
		return errorf(apicode.SearchItemsNotFilled,
			"search is not ready: the search table's fill has no record of its progress, so whether the table holds every item is unknown")
	}
	if err != nil {
		return err
	}
	if !done {
		return errorf(apicode.SearchItemsNotFilled,
			"search is not ready: the search table is still filling with the items written before it existed; try again in a few minutes")
	}
	s.searchItemsFilled.Store(true)
	return nil
}

const searchItemsFillGoneLine = "dispatch: search refused: the search items fill has no record, so search cannot tell whether search_items holds every item"

func (s *server) drainSearchItemsBeforeSearch(ctx context.Context) error {
	if s.deps.SearchItemsWorkerRuns {
		return nil
	}
	for {
		taken, err := s.deps.Store.DrainSearchItemsQueue(ctx, versions.HeadForm)
		if err != nil {
			return err
		}
		if taken < store.SearchItemsQueueBatch {
			return nil
		}
	}
}
