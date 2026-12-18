package store

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// WantIndexUpkeep records, inside tx, a want of a rebuild of each HNSW index of table, written
// <schema>.<table> as the catalog spells it: one row of index_upkeep_wants with tx's transaction ID
// (pg_current_xact_id) and tx's start, which a second want in tx leaves as it is. It answers false,
// and records nothing, where the index upkeep (indexupkeep) does not hold the table: its record has
// no row of the table, or the table has no valid HNSW index that IndexRetired does not name. An
// unnamed table is autovacuum's to repair; a named table is recorded at the upkeep's pass after its
// first graph, so the caller asks again at its next check.
//
// The upkeep's passes rebuild each of the table's graphs, in turn with a due cycle's rebuilds and
// after the cleanups due cycles owe, once their own snapshot's xmin is above the want's transaction
// ID, while the cycle's cuts leave the want room, and delete the want once the table's clean
// horizon (IndexUpkeepCleanHorizon) is above it. A served want covers each delete that committed
// before tx ended, so a caller wants in a transaction that starts after each delete it must cover
// has committed. The insert locks no row the upkeep writes, so tx, open or not, holds back no pass.
//
// Each call adds a row, and the upkeep deletes only the wants below the horizon of the rebuild it
// recorded, so a want made while that rebuild ran outlives it and costs another. A caller therefore
// asks once for what it waits on (StandingIndexUpkeepWant) and forgets its wants once it finds the
// table clean (ForgetIndexUpkeepWants). The meaning vector pass is the one caller today, for the
// meaning_vectors partitions it cleans (CleanMeaningVectorPartition); a second caller of the same
// table would have its wants deleted by that pass once the pass finds the table clean.
func WantIndexUpkeep(ctx context.Context, tx pgx.Tx, table string) (bool, error) {
	schema, name, err := splitIndexUpkeepTable(table)
	if err != nil {
		return false, err
	}
	var recorded bool
	if err := tx.QueryRow(ctx, `select exists (select from public.index_upkeep_tables where table_name = $1)`, table).Scan(&recorded); err != nil {
		return false, fmt.Errorf("read whether the index upkeep holds %s: %w", table, err)
	}
	if !recorded {
		return false, nil
	}
	graphs, err := graphHorizons(ctx, tx, schema, name, IndexRetired)
	if err != nil {
		return false, err
	}
	if len(graphs) == 0 {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `insert into public.index_upkeep_wants (table_name, wanted_xid, wanted_at)
		values ($1, pg_current_xact_id(), now()) on conflict (table_name, wanted_xid) do nothing`, table); err != nil {
		return false, fmt.Errorf("want the index upkeep of %s: %w", table, err)
	}
	return true, nil
}

// StandingIndexUpkeepWant answers whether table, written <schema>.<table>, has a want of a rebuild
// at or past xid, which the upkeep serves with a rebuild whose horizon is above it, and when the
// oldest want of the table that still stands was recorded, zero where none stands.
func StandingIndexUpkeepWant(ctx context.Context, q Queryer, table string, xid uint64) (bool, time.Time, error) {
	var standing bool
	var since *time.Time
	if err := q.QueryRow(ctx, `select coalesce(bool_or(w.wanted_xid >= $2::text::xid8), false), min(w.wanted_at)
		  from public.index_upkeep_wants w where w.table_name = $1`,
		table, strconv.FormatUint(xid, 10)).Scan(&standing, &since); err != nil {
		return false, time.Time{}, fmt.Errorf("read the wants of %s: %w", table, err)
	}
	if since == nil {
		return standing, time.Time{}, nil
	}
	return standing, *since, nil
}

// ForgetIndexUpkeepWants deletes, inside tx, every want of table, written <schema>.<table>: the
// caller found the table clean, so a want the upkeep has not served yet would cost a rebuild of
// indexes that hold nothing the caller waited on.
func ForgetIndexUpkeepWants(ctx context.Context, tx pgx.Tx, table string) error {
	if _, err := tx.Exec(ctx, `delete from public.index_upkeep_wants where table_name = $1`, table); err != nil {
		return fmt.Errorf("forget the wants of %s: %w", table, err)
	}
	return nil
}

// IndexUpkeepCleanHorizon answers the clean horizon of table, written <schema>.<table> as the
// catalog spells it: the least horizon the index upkeep's record keeps for the table's valid HNSW
// indexes that IndexRetired does not name, each matched to its record by its name, its OID and its
// file node. A rebuild's horizon is the snapshot xmin it read before its REINDEX, so none of those
// indexes holds an entry of a row version whose delete committed before the rebuild read it; a
// horizon above a transaction ID says each index was rebuilt after that transaction ended. It
// answers ok false where one of those indexes has no horizon, as one the upkeep has not rebuilt
// since it was created or rewritten, or the table has no such index: the caller wants
// (WantIndexUpkeep) and waits.
func IndexUpkeepCleanHorizon(ctx context.Context, q Queryer, table string) (horizon uint64, ok bool, err error) {
	return indexUpkeepCleanHorizon(ctx, q, table, IndexRetired)
}

// indexUpkeepGraphHorizons reads each valid HNSW index of the table $1.$2 by its schema-qualified
// name, with the horizon the record keeps for it at its present OID and file node, null where it
// keeps none.
const indexUpkeepGraphHorizons = `select n.nspname || '.' || ic.relname, u.rebuild_horizon::text
	from pg_catalog.pg_class c
	join pg_catalog.pg_namespace cn on cn.oid = c.relnamespace
	join pg_catalog.pg_index i on i.indrelid = c.oid
	join pg_catalog.pg_class ic on ic.oid = i.indexrelid
	join pg_catalog.pg_namespace n on n.oid = ic.relnamespace
	join pg_catalog.pg_am am on am.oid = ic.relam
	left join public.index_upkeep u on u.index_name = n.nspname || '.' || ic.relname and u.index_oid = ic.oid
		and u.rebuild_filenode = ic.relfilenode
	where cn.nspname = $1 and c.relname = $2 and am.amname = 'hnsw' and i.indisvalid`

// graphHorizon is one valid HNSW index of a table and the horizon the record keeps for it, nil
// where it keeps none.
type graphHorizon struct {
	name    string
	horizon *uint64
}

// graphHorizons reads the valid HNSW indexes of schema.name that retired does not name, each with
// the horizon the record keeps for it.
func graphHorizons(ctx context.Context, q Queryer, schema, name string, retired func(qualifiedName string) bool) ([]graphHorizon, error) {
	rows, err := q.Query(ctx, indexUpkeepGraphHorizons, schema, name)
	if err != nil {
		return nil, fmt.Errorf("read the graph horizons of %s.%s: %w", schema, name, err)
	}
	type read struct {
		name    string
		horizon *string
	}
	all, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (read, error) {
		var r read
		err := row.Scan(&r.name, &r.horizon)
		return r, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the graph horizons of %s.%s: %w", schema, name, err)
	}
	var graphs []graphHorizon
	for _, r := range all {
		if retired(r.name) {
			continue
		}
		g := graphHorizon{name: r.name}
		if r.horizon != nil {
			horizon, err := strconv.ParseUint(*r.horizon, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("read the horizon %q of %s: %w", *r.horizon, r.name, err)
			}
			g.horizon = &horizon
		}
		graphs = append(graphs, g)
	}
	return graphs, nil
}

// indexUpkeepCleanHorizon is IndexUpkeepCleanHorizon with the retired test given.
func indexUpkeepCleanHorizon(ctx context.Context, q Queryer, table string, retired func(qualifiedName string) bool) (uint64, bool, error) {
	schema, name, err := splitIndexUpkeepTable(table)
	if err != nil {
		return 0, false, err
	}
	graphs, err := graphHorizons(ctx, q, schema, name, retired)
	if err != nil {
		return 0, false, err
	}
	var least uint64
	for i, g := range graphs {
		if g.horizon == nil {
			return 0, false, nil
		}
		if i == 0 || *g.horizon < least {
			least = *g.horizon
		}
	}
	return least, len(graphs) > 0, nil
}

// splitIndexUpkeepTable splits a <schema>.<table> name at its first dot.
func splitIndexUpkeepTable(table string) (schema, name string, err error) {
	schema, name, found := strings.Cut(table, ".")
	if !found || schema == "" || name == "" {
		return "", "", fmt.Errorf("the index upkeep names a table as <schema>.<table>, not %q", table)
	}
	return schema, name, nil
}
