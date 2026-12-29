package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const copySearchItemWorkers = 16

// copySearchSource is one kind of search item as store's searchItemSources writes it.
// TestTheCopyWritesTheSearchItemsTheServersFillWrites holds the two to the same rows.
type copySearchSource struct {
	kind, table, key, keyType string
	shardRows                 int
	names                     string
	name                      func(first, second string) string
	columns, from             string
}

func copySearchSources(form versions.Form) []copySearchSource {
	return []copySearchSource{
		{
			kind: "issue", table: "issues i", key: "i.key", keyType: "text", shardRows: 5000,
			names: "i.key, i.title", name: store.SearchNameOfIssue,
			columns: `i.key, i.project_key, i.key, i.created_by, i.created_at, 'issue', i.key, n.name,
				search_text(i.key) || ' ' || search_text(i.title) || E'\n' || search_document_text(coalesce(issue_embedding_spec(i.key), '')),
				coalesce(i.search, ''::tsvector)`,
			from: `issues i`,
		},
		{
			kind: "document", table: "artifacts a", key: "a.id", keyType: "uuid", shardRows: 5000,
			names: "a.name, a.slug", name: store.SearchNameOfDocument,
			columns: `a.id::text, a.project_key, a.issue_key, a.created_by, d.created_at, 'artifact', a.ref_key, n.name,
				search_text(a.name) || ' ' || search_text(a.slug) || E'\n' || search_document_text(coalesce(` + form.TextOf("v") + `, '')),
				coalesce(d.search, ''::tsvector)`,
			from: `artifacts a
				join projects p on p.key = a.project_key
				join document_search d on d.artifact_id = a.id
				join artifact_versions v on v.artifact_id = a.id and v.number = d.number and a.kind = 'doc'`,
		},
		{
			kind: "comment", table: "comments c", key: "c.id", keyType: "uuid", shardRows: 20000,
			columns: `c.id::text, coalesce(i.project_key, a.project_key), c.issue_key, c.author, coalesce(c.edited_at, c.created_at), 'comment', c.id::text, '',
				search_text(c.body), coalesce(c.search, ''::tsvector)`,
			from: `comments c left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id`,
		},
		{
			kind: "ask", table: "asks k", key: "k.id", keyType: "uuid", shardRows: 20000,
			columns: `k.id::text, coalesce(i.project_key, a.project_key), k.issue_key, k.author, coalesce(k.edited_at, k.created_at), 'ask', k.id::text, '',
				search_text(k.question || ' ' || ask_search_suffix(k.options, k.answer)), coalesce(k.search, ''::tsvector)`,
			from: `asks k left join issues i on i.key = k.issue_key left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)`,
		},
		{
			kind: "message", table: "messages m", key: "m.id", keyType: "uuid", shardRows: 20000,
			columns: `m.id::text, i.project_key, m.issue_key, m.author, coalesce(m.edited_at, m.created_at), 'message', m.id::text, '',
				search_text(m.body), coalesce(m.search, ''::tsvector)`,
			from: `messages m join issues i on i.key = m.issue_key`,
		},
	}
}

type copySearchShard struct {
	source      copySearchSource
	number      int
	after, upto *string
}

func (s copySearchShard) where() (string, []any) {
	predicate, args := "true", []any{}
	if s.after != nil {
		args = append(args, *s.after)
		predicate += fmt.Sprintf(" and %s > $%d::%s", s.source.key, len(args), s.source.keyType)
	}
	if s.upto != nil {
		args = append(args, *s.upto)
		predicate += fmt.Sprintf(" and %s <= $%d::%s", s.source.key, len(args), s.source.keyType)
	}
	return predicate, args
}

func (s copySearchShard) write(ctx context.Context, tx pgx.Tx) error {
	where, args := s.where()
	named := ""
	if s.source.name != nil {
		rows, err := tx.Query(ctx, fmt.Sprintf("select %s::text, %s from %s where %s", s.source.key, s.source.names, s.source.table, where), args...)
		if err != nil {
			return err
		}
		var ids, names []string
		var id, first, second string
		if _, err := pgx.ForEachRow(rows, []any{&id, &first, &second}, func() error {
			ids, names = append(ids, id), append(names, s.source.name(first, second))
			return nil
		}); err != nil {
			return err
		}
		args = append(args, ids, names)
		named = fmt.Sprintf(" join unnest($%d::text[], $%d::text[]) n (id, name) on n.id::%s = %s", len(args)-1, len(args), s.source.keyType, s.source.key)
	}
	_, err := tx.Exec(ctx, fmt.Sprintf(`insert into search_items (kind, id, project_key, issue_key, author, written_at, node_kind, node_id, name, text, search)
		select '%s', %s from %s%s where %s on conflict (kind, id) do nothing`, s.source.kind, s.source.columns, s.source.from, named, where), args...)
	return err
}

func copySearchIndexSet(opts copyOptions) copyIndexSet {
	tuples, _ := copyIndexSets(opts)
	return copyIndexSet{
		table: "search_items", step: copyStepDropIndex + " search_items", kept: copyScratchSchema + ".search_items_indexes", where: "not x.indisprimary",
		memoryGiB: tuples.memoryGiB, workers: tuples.workers,
	}
}

// writeSearchItems writes the row of every item of the copy, which the server's own worker writes
// one batch at a time under one lock, and records the server's one-time fill as done. A database
// that keeps the search word counts serves already: there it keeps the table's indexes and writes
// one shard at a time under the server's lock, since two concurrent merges of one word's count fail.
func (mp *copyMultiplier) writeSearchItems(ctx context.Context, logger *log.Logger, opts copyOptions) error {
	if done, err := mp.progress.done(ctx, copyStepSearch, "", 0); err != nil || done {
		return err
	}
	if _, err := mp.db.Pool.Exec(ctx, "create schema if not exists "+copyScratchSchema); err != nil {
		return err
	}
	var serves bool
	if err := mp.db.Pool.QueryRow(ctx, "select to_regclass('public.search_word_projects') is not null").Scan(&serves); err != nil {
		return err
	}
	set, workers := copySearchIndexSet(opts), copySearchItemWorkers
	if serves {
		workers = 1
	} else if err := mp.dropIndexes(ctx, set); err != nil {
		return err
	}
	form, err := versions.ReadForm(ctx, mp.db.Pool)
	if err != nil {
		return err
	}
	sources := copySearchSources(form)
	if opts.SearchShardRows > 0 {
		for i := range sources {
			sources[i].shardRows = opts.SearchShardRows
		}
	}
	shards, err := mp.searchShards(ctx, sources)
	if err != nil {
		return fmt.Errorf("cut the search items into shards: %w", err)
	}
	began := time.Now()
	logger.Printf("%s: writing %d shards of search_items with %d workers", copyStepSearch, len(shards), workers)
	if err := mp.writeSearchShards(ctx, shards, workers, serves); err != nil {
		return err
	}
	logger.Printf("%s: wrote them in %s", copyStepSearch, time.Since(began).Round(time.Millisecond))
	if !serves {
		if err := mp.writeSearchTerms(ctx, logger); err != nil {
			return err
		}
	}
	if err := mp.buildIndexesLeft(ctx, logger, opts.EndBy, set); err != nil {
		return err
	}
	_, err = mp.runStep(ctx, copyStepSearch, "", 0, func(tx pgx.Tx) error {
		if err := mp.checkIndexesBuilt(ctx, tx, set); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "update search_items_fill set kind = 'message', id = '', done = true, completed_at = now()"); err != nil {
			return fmt.Errorf("record the search items fill done: %w", err)
		}
		_, err := tx.Exec(ctx, "drop schema if exists "+copyScratchSchema+" cascade")
		return err
	})
	return err
}

// writeSearchTerms writes each project's term statistics as the server's full rebuild leaves them.
// The server rebuilds a project with one serial statement under a time limit that a tenfold project
// passes, and from then on takes only the changes since the snapshot it recorded.
func (mp *copyMultiplier) writeSearchTerms(ctx context.Context, logger *log.Logger) error {
	began := time.Now()
	wrote, err := mp.runStep(ctx, copyStepSearch+" terms", "", 0, func(tx pgx.Tx) error {
		if err := allowScanWorkers(ctx, tx); err != nil {
			return err
		}
		for _, statement := range []string{
			`set local work_mem = '1GB'`,
			`create table ` + copyScratchSchema + `.search_terms as select s.project_key, w.word, count(*)::integer as items
				from search_items s cross join lateral unnest(tsvector_to_array(s.search)) as w (word) where s.project_key is not null group by 1, 2`,
			`insert into search_term_stats (project_key, lexeme, ndoc) select project_key, word, items from ` + copyScratchSchema + `.search_terms order by 1, 2`,
			`insert into search_term_totals (project_key, items, refreshed_at, snapshot, snapshot_at)
				select p.key, (select count(*) from search_items s where s.project_key = p.key), now(), pg_current_snapshot(), now() from projects p`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return fmt.Errorf("write the search terms (%s): %w", firstLine(statement), err)
			}
		}
		return nil
	})
	if wrote {
		logger.Printf("%s: wrote the term statistics of each project in %s", copyStepSearch, time.Since(began).Round(time.Millisecond))
	}
	return err
}

func (mp *copyMultiplier) searchShards(ctx context.Context, sources []copySearchSource) ([]copySearchShard, error) {
	const kept = copyScratchSchema + ".search_items_shards"
	if _, err := mp.runStep(ctx, copyStepSearch+" shards", "", 0, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "create table "+kept+" (kind text, number integer, after text, upto text)"); err != nil {
			return err
		}
		for _, source := range sources {
			if _, err := tx.Exec(ctx, fmt.Sprintf(`insert into %s
				with bounds as (select (n / $2)::integer as number, id from (select %s::text as id, row_number() over (order by %s) as n from %s) numbered where n %% $2 = 0),
				starts as (select 0 as number, null::text as id union all select number, id from bounds)
				select $1, s.number, s.id, b.id from starts s left join bounds b on b.number = s.number + 1`,
				kept, source.key, source.key, source.table), source.kind, int64(source.shardRows)); err != nil {
				return fmt.Errorf("%s: %w", source.kind, err)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	var shards []copySearchShard
	for _, source := range sources {
		rows, err := mp.db.Pool.Query(ctx, `select k.number, k.after, k.upto from `+kept+` k where k.kind = $3
			and not exists (select from public.loadtest_copy_progress p where p.copy_id = $1 and p.step = $2 and p.table_name = k.kind and p.replica = k.number)
			order by k.number`, mp.progress.copyID, copyStepSearch, source.kind)
		if err != nil {
			return nil, err
		}
		shard := copySearchShard{source: source}
		if _, err := pgx.ForEachRow(rows, []any{&shard.number, &shard.after, &shard.upto}, func() error {
			shards = append(shards, shard)
			return nil
		}); err != nil {
			return nil, err
		}
	}
	return shards, nil
}

func (mp *copyMultiplier) writeSearchShards(ctx context.Context, shards []copySearchShard, workers int, locked bool) error {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	queue := make(chan copySearchShard)
	var running sync.WaitGroup
	var stopping sync.Mutex
	for range workers {
		running.Go(func() {
			for shard := range queue {
				if _, err := mp.runStep(ctx, copyStepSearch, shard.source.kind, shard.number, func(tx pgx.Tx) error {
					if _, err := tx.Exec(ctx, "set local plan_cache_mode = force_custom_plan"); err != nil {
						return err
					}
					if locked {
						if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0)"); err != nil {
							return err
						}
					}
					return shard.write(ctx, tx)
				}); err != nil {
					stop(fmt.Errorf("write shard %d of the %s rows of search_items: %w", shard.number, shard.source.kind, err))
					return
				}
				stopping.Lock()
				err := mp.stopper.step()
				stopping.Unlock()
				if err != nil {
					stop(err)
					return
				}
			}
		})
	}
	for _, shard := range shards {
		select {
		case queue <- shard:
		case <-ctx.Done():
		}
	}
	close(queue)
	running.Wait()
	if err := context.Cause(ctx); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return ctx.Err()
}
