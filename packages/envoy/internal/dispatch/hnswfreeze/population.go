package hnswfreeze

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// FreezePopulation is the condition, over pg_class c, of every relation the freeze may vacuum:
// a table, partition or materialized view, never a partitioned parent, a temporary table or a
// shared catalog, that this login may vacuum (PostgreSQL 18 vacuum_is_permitted_for_relation:
// MAINTAIN on it, or the database's ownership for a relation that is not shared).
const FreezePopulation = `c.relkind in ('r', 'm') and c.relpersistence <> 't' and not c.relisshared and (
	pg_catalog.has_table_privilege(c.oid, 'MAINTAIN') or pg_catalog.pg_has_role(
		(select d.datdba from pg_catalog.pg_database d where d.datname = pg_catalog.current_database()), 'USAGE'))`

// HNSWIndexed is the condition, over pg_class c, that c holds an HNSW index (R1 and R3's tables).
const HNSWIndexed = `exists (select 1 from pg_catalog.pg_index i
	join pg_catalog.pg_class idx on idx.oid = i.indexrelid
	join pg_catalog.pg_am am on am.oid = idx.relam
	where i.indrelid = c.oid and am.amname = 'hnsw')`

// Age is a relation's transaction-ID age, the older of its own and its TOAST table's, over
// pg_class c left-joined to its TOAST table as t (t.oid = c.reltoastrelid).
const Age = `greatest(pg_catalog.age(c.relfrozenxid), coalesce(pg_catalog.age(t.relfrozenxid), 0))::bigint`

// Querier is what Oldest, Threshold and FreezeMaxAge read through: a pool, a connection or a
// transaction.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Relation is one relation of FreezePopulation with its Age, read at ReadAt (clock_timestamp()).
type Relation struct {
	Name   string // format('%I.%I', nspname, relname)
	Age    int64
	ReadAt time.Time
}

// oldest reads the relation of FreezePopulation whose Age is the greatest, the first by name among
// equals.
const oldest = `select pg_catalog.format('%I.%I', n.nspname, c.relname), ` + Age + `, pg_catalog.clock_timestamp()
	from pg_catalog.pg_class c
	join pg_catalog.pg_namespace n on n.oid = c.relnamespace
	left join pg_catalog.pg_class t on t.oid = c.reltoastrelid
	where ` + FreezePopulation + `
	order by 2 desc, 1
	limit 1`

// Oldest reads the relation of FreezePopulation whose Age is the greatest: the relation the next
// wraparound vacuum would be for.
func Oldest(ctx context.Context, q Querier) (Relation, error) {
	var r Relation
	if err := q.QueryRow(ctx, oldest).Scan(&r.Name, &r.Age, &r.ReadAt); err != nil {
		return Relation{}, fmt.Errorf("read the oldest relation the freeze may vacuum: %w", err)
	}
	return r, nil
}

// Threshold is current_setting('autovacuum_freeze_max_age') − Margin, or override when override > 0.
func Threshold(ctx context.Context, q Querier, override int64) (int64, error) {
	if override > 0 {
		return override, nil
	}
	limit, err := FreezeMaxAge(ctx, q)
	if err != nil {
		return 0, err
	}
	return limit - Margin, nil
}

// FreezeMaxAge is the server's autovacuum_freeze_max_age, the age at which PostgreSQL starts a
// wraparound vacuum.
func FreezeMaxAge(ctx context.Context, q Querier) (int64, error) {
	var limit int64
	if err := q.QueryRow(ctx, `select pg_catalog.current_setting('autovacuum_freeze_max_age')::bigint`).Scan(&limit); err != nil {
		return 0, fmt.Errorf("read autovacuum_freeze_max_age: %w", err)
	}
	return limit, nil
}
