package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

var firstTryBuiltSQL = `exists (select from pg_namespace n join pg_class t on t.relnamespace = n.oid
	join pg_index i on i.indrelid = t.oid join pg_class x on x.oid = i.indexrelid
	where n.nspname = d.schema and t.relname = d.table_name and x.relname = d.index_name
	and ` + pgmigrate.BuiltIndexSQL("i", "d.unique_build") + `)`

func clearBuiltFirstTries(ctx context.Context, q *Pool) error {
	_, err := q.Exec(ctx, `delete from public.index_build_declarations d where d.version = 0 and `+firstTryBuiltSQL)
	if err != nil {
		return fmt.Errorf("clear the first tries of built indexes: %w", err)
	}
	return nil
}

func (s *Store) searchFirstTries(ctx context.Context, indexes []SearchIndex) error {
	ranking, err := s.SearchRanking(ctx, s.Pool)
	if err != nil {
		return err
	}
	if err := s.clearSearchFirstTries(ctx, ranking); err != nil {
		return err
	}
	names, err := searchBuildNames(ctx, s.Pool, ranking.needs(indexes))
	if err != nil {
		return err
	}
	_, err = s.Pool.Exec(ctx, `insert into public.index_build_declarations
		(version, schema, table_name, index_name, unique_build, owed_since)
		select 0, 'public', 'search_items', name, false, now() from unnest($1::text[]) name
		where not exists (select from pg_index i join pg_class c on c.oid = i.indexrelid
			where i.indrelid = to_regclass('public.search_items') and c.relname = name and `+searchIndexReadable+`)
		on conflict do nothing`, names)
	if err != nil {
		return fmt.Errorf("record search index first tries: %w", err)
	}
	return nil
}

func searchBuildNames(ctx context.Context, q Queryer, indexes []SearchIndex) ([]string, error) {
	names := make([]string, 0, len(indexes))
	for _, index := range indexes {
		catalog, err := searchIndexCatalogOn(ctx, q, index)
		if err != nil {
			return nil, err
		}
		if catalog.replaced() || catalog.next != searchIndexMissing {
			names = append(names, searchIndexNext(index.Name))
		}
		if !catalog.replaced() {
			names = append(names, index.Name)
		}
	}
	return names, nil
}

// ClearSearchIndexFirstTries removes the first-try rows of valid search indexes, of replacements
// (searchIndexNext) that no definition change needs any longer, and of bm25 indexes when this process
// ranks with the built-in read and the database does not hold pg_textsearch, so a
// newer process that ranks with BM25 keeps its rows. A worker calls it at start even when it needs
// no build pass.
func (s *Store) ClearSearchIndexFirstTries(ctx context.Context) error {
	ranking, err := s.SearchRanking(ctx, s.Pool)
	if err != nil {
		return err
	}
	return s.clearSearchFirstTries(ctx, ranking)
}

func (s *Store) clearSearchFirstTries(ctx context.Context, ranking SearchRanking) error {
	needed := ranking.needs(searchIndexes)
	names, err := searchBuildNames(ctx, s.Pool, needed)
	if err != nil {
		return err
	}
	bm25Names := []string{}
	if len(needed) != len(searchIndexes) {
		for _, index := range searchIndexes {
			if index.bm25() {
				bm25Names = append(bm25Names, index.Name, searchIndexNext(index.Name))
			}
		}
	}
	_, err = s.Pool.Exec(ctx, `delete from public.index_build_declarations d
		where d.version = 0 and d.schema = 'public' and d.table_name = 'search_items'
		and (not (d.index_name = any($1::text[]) or (d.index_name = any($2::text[])
			and exists (select from pg_extension where extname = 'pg_textsearch')))
			or `+firstTryBuiltSQL+`)`, names, bm25Names)
	return err
}

func (s *Store) meaningVectorFirstTries(ctx context.Context, record bool) error {
	if _, err := s.Pool.Exec(ctx, `delete from public.index_build_declarations d
		where d.version = 0 and d.schema = 'public' and d.index_name = d.table_name || '_hnsw'
		and starts_with(d.table_name, 'meaning_vectors_')
		and (`+firstTryBuiltSQL+` or not exists (select from pg_inherits h
			join pg_class c on c.oid = h.inhrelid join pg_namespace n on n.oid = c.relnamespace
			join public.projects p on c.relname = public.meaning_vectors_partition_name(p.key)
			where h.inhparent = 'public.meaning_vectors'::regclass and n.nspname = d.schema and c.relname = d.table_name))`); err != nil {
		return fmt.Errorf("clear settled meaning-vector first tries: %w", err)
	}
	if !record {
		return nil
	}
	_, err := s.Pool.Exec(ctx, `insert into public.index_build_declarations
		(version, schema, table_name, index_name, unique_build, owed_since)
		select 0, 'public', c.relname, c.relname || '_hnsw', false, now()
		from pg_inherits h join pg_class c on c.oid = h.inhrelid join pg_namespace n on n.oid = c.relnamespace
		join public.projects p on c.relname = public.meaning_vectors_partition_name(p.key)
		where h.inhparent = 'public.meaning_vectors'::regclass and n.nspname = 'public'
		and not exists (select from pg_index i join pg_class x on x.oid = i.indexrelid
			where i.indrelid = c.oid and x.relname = c.relname || '_hnsw' and `+searchIndexReadable+`)
		on conflict do nothing`)
	if err != nil {
		return fmt.Errorf("record meaning-vector first tries: %w", err)
	}
	return nil
}

func deleteFirstTry(ctx context.Context, session interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}, schema, index string) error {
	_, err := session.Exec(ctx, `delete from public.index_build_declarations where version = 0 and schema = $1 and index_name = $2`, schema, index)
	return err
}
