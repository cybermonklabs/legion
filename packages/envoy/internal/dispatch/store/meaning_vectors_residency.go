package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// MeaningVectorIndex is a named meaning_vectors partition whose HNSW index is valid, ready and live:
// the project whose partition it is, the partition's table, and the index's name and OID. A
// REINDEX CONCURRENTLY swaps in an index of the same name and another OID, so the OID is what
// tells a prewarmed graph from its replacement. Bytes is the partition's heap, its TOAST and the
// HNSW index together, which a prewarm reads.
type MeaningVectorIndex struct {
	Project string
	Table   string
	Index   string
	OID     uint32
	Bytes   int64
}

// MeaningVectorIndexes is the database's meaning vector graphs a search may walk, and when its
// server last started (pg_postmaster_start_time): shared buffers start empty at each start, so a
// partition prewarmed before a restart is cold after it.
type MeaningVectorIndexes struct {
	ServerStarted time.Time
	Indexes       []MeaningVectorIndex
}

// MeaningVectorQuerier is a pool or a transaction a catalog read of the graphs runs on.
type MeaningVectorQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// meaningVectorIndexesSQL lists, smallest first, each named partition of a project that exists
// whose `<partition>_hnsw` index is valid, ready and live, beside the server's start time, as one
// row of arrays so a database with no such partition still answers the start. $1 null lists every
// project; a list names the projects to read.
const meaningVectorIndexesSQL = `select pg_postmaster_start_time(),
       coalesce(array_agg(g.project order by g.bytes, g.project), '{}'),
       coalesce(array_agg(g.partition order by g.bytes, g.project), '{}'),
       coalesce(array_agg(g.index order by g.bytes, g.project), '{}'),
       coalesce(array_agg(g.oid order by g.bytes, g.project), '{}'),
       coalesce(array_agg(g.bytes order by g.bytes, g.project), '{}')
  from (select p.key as project, c.relname::text as partition, x.relname::text as index, x.oid::bigint as oid,
               pg_relation_size(c.oid) + coalesce(pg_total_relation_size(c.reltoastrelid), 0) + pg_relation_size(x.oid) as bytes
          from pg_inherits h
          join pg_class c on c.oid = h.inhrelid
          join pg_namespace n on n.oid = c.relnamespace and n.nspname = 'public'
          join public.projects p on c.relname = public.meaning_vectors_partition_name(p.key)
          join pg_class x on x.relnamespace = c.relnamespace and x.relname = c.relname || '_hnsw'
          join pg_index i on i.indexrelid = x.oid and i.indrelid = c.oid
         where h.inhparent = 'public.meaning_vectors'::regclass
           and ` + searchIndexReadable + `
           and ($1::text[] is null or p.key = any($1::text[]))) g`

// ReadMeaningVectorIndexes answers the graphs of projects (every project's where projects is nil)
// that a search may walk, on q, smallest partition first, with the server's start time.
func ReadMeaningVectorIndexes(ctx context.Context, q MeaningVectorQuerier, projects []string) (MeaningVectorIndexes, error) {
	var (
		read                MeaningVectorIndexes
		keys, tables, names []string
		oids, sizes         []int64
	)
	if err := q.QueryRow(ctx, meaningVectorIndexesSQL, projects).Scan(&read.ServerStarted, &keys, &tables, &names, &oids, &sizes); err != nil {
		return MeaningVectorIndexes{}, fmt.Errorf("read the meaning vector graphs: %w", err)
	}
	read.Indexes = make([]MeaningVectorIndex, len(keys))
	for i := range keys {
		read.Indexes[i] = MeaningVectorIndex{Project: keys[i], Table: tables[i], Index: names[i], OID: uint32(oids[i]), Bytes: sizes[i]}
	}
	return read, nil
}

// ErrMeaningVectorPrewarmUnavailable is a database where pg_prewarm is not installed and this
// login may not install it, so no meaning vector partition can be prewarmed.
var ErrMeaningVectorPrewarmUnavailable = errors.New("pg_prewarm is not installed and this login may not create it")

// PrewarmMeaningVectorPartition reads index's partition into shared buffers with pg_prewarm's
// buffer mode: its heap, which the walk reads for each candidate's owner and kind, its TOAST table
// and that table's index, which hold the vector each candidate's walk distance detoasts, and the
// HNSW index itself, last. It answers the blocks read. The OID must still name the index: a graph
// a rebuild replaced since index was read fails the call rather than warming the new one under the
// old one's name.
//
// pg_prewarm ships with PostgreSQL but is not a trusted extension. Where it is missing, the call
// creates it, as Cloud SQL's dispatch login (a member of cloudsqlsuperuser) and a superuser may;
// elsewhere it answers ErrMeaningVectorPrewarmUnavailable.
func (s *Store) PrewarmMeaningVectorPartition(ctx context.Context, index MeaningVectorIndex) (int64, error) {
	var installed bool
	if err := s.Pool.QueryRow(ctx, `select exists (select from pg_extension where extname = 'pg_prewarm')`).Scan(&installed); err != nil {
		return 0, fmt.Errorf("read whether pg_prewarm is installed: %w", err)
	}
	if !installed {
		if _, err := s.Pool.Exec(ctx, `create extension if not exists pg_prewarm`); err != nil {
			return 0, fmt.Errorf("%w: %w", ErrMeaningVectorPrewarmUnavailable, err)
		}
	}
	var blocks int64
	err := s.Pool.QueryRow(ctx, `select coalesce(sum(pg_prewarm(r.oid::regclass, 'buffer')), 0)::bigint
		  from pg_index i
		  join pg_class c on c.oid = i.indrelid
		  cross join lateral (values (1, c.oid), (2, c.reltoastrelid),
		         (3, (select t.indexrelid from pg_index t where t.indrelid = c.reltoastrelid and c.reltoastrelid <> 0 limit 1)),
		         (4, i.indexrelid)) r(step, oid)
		 where i.indexrelid = $1::oid and c.relname = $2 and r.oid is not null and r.oid <> 0
		   and `+searchIndexReadable, index.OID, index.Table).Scan(&blocks)
	if err != nil {
		return 0, fmt.Errorf("prewarm meaning vector partition %s: %w", index.Table, err)
	}
	if blocks == 0 {
		return 0, fmt.Errorf("prewarm meaning vector partition %s: index %s (OID %d) is no longer its valid graph", index.Table, index.Index, index.OID)
	}
	return blocks, nil
}
