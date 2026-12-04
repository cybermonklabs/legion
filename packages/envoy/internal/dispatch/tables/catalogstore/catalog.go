// Package catalogstore reads Dispatch's installed schema from PostgreSQL.
package catalogstore

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
)

// DB is the part of a pool or transaction the catalog reads use.
type DB interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

type Table struct {
	Name   string
	Parent string // Empty for a table that is not a partition.
}

type Trigger struct {
	Table       string
	Name        string
	Function    string
	Timing      string
	Events      []string
	Constraint  bool
	Deferrable  bool
	FunctionOID uint32
}

type Function struct {
	Name     string
	Language string
	OID      uint32
}

// ReadTables lists ordinary and partitioned tables in public.
func ReadTables(ctx context.Context, db DB) ([]Table, error) {
	rows, err := db.Query(ctx, `
		select c.relname, coalesce(parent.relname, '')
		from pg_catalog.pg_class c
		join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		left join pg_catalog.pg_inherits i on i.inhrelid = c.oid and c.relispartition
		left join pg_catalog.pg_class parent on parent.oid = i.inhparent
		where n.nspname = 'public' and c.relkind in ('r', 'p')
		order by c.relname`)
	return collect[Table](rows, err, "tables")
}

// ReadTriggers lists non-internal triggers of public tables. tgtype's bits are PostgreSQL's
// TRIGGER_TYPE_* flags (src/include/catalog/pg_trigger.h).
func ReadTriggers(ctx context.Context, db DB) ([]Trigger, error) {
	rows, err := db.Query(ctx, `
		select c.relname, t.tgname, p.proname,
		       case when t.tgtype & 2 <> 0 then 'before'
		            when t.tgtype & 64 <> 0 then 'instead of'
		            else 'after' end,
		       array_remove(array[
		           case when t.tgtype & 4 <> 0 then 'insert' end,
		           case when t.tgtype & 8 <> 0 then 'delete' end,
		           case when t.tgtype & 16 <> 0 then 'update' end,
		           case when t.tgtype & 32 <> 0 then 'truncate' end
		       ], null),
		       t.tgconstraint <> 0, t.tgdeferrable, p.oid
		from pg_catalog.pg_trigger t
		join pg_catalog.pg_class c on c.oid = t.tgrelid
		join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		join pg_catalog.pg_proc p on p.oid = t.tgfoid
		where n.nspname = 'public' and not t.tgisinternal
		order by c.relname, t.tgname`)
	return collect[Trigger](rows, err, "triggers")
}

// ReadFunctions lists functions (not aggregates, window functions or procedures) in public.
func ReadFunctions(ctx context.Context, db DB) ([]Function, error) {
	rows, err := db.Query(ctx, `
		select p.proname, l.lanname, p.oid
		from pg_catalog.pg_proc p
		join pg_catalog.pg_namespace n on n.oid = p.pronamespace
		join pg_catalog.pg_language l on l.oid = p.prolang
		where n.nspname = 'public' and p.prokind = 'f'
		order by p.proname, l.lanname, p.oid`)
	return collect[Function](rows, err, "functions")
}

// BuiltinFunction identifies a catalog or extension function, without its
// signature. One entry represents all overloads in that schema.
type BuiltinFunction struct {
	Schema     string
	Name       string
	Volatility string
}

func (fn BuiltinFunction) NameKey() sqltree.FunctionName {
	return sqltree.FunctionName{Schema: fn.Schema, Name: fn.Name}
}

// ReadBuiltinFunctions lists the functions owned by PostgreSQL or an installed
// extension, in schema and name order.
func ReadBuiltinFunctions(ctx context.Context, db DB) ([]BuiltinFunction, error) {
	rows, err := db.Query(ctx, `
		select n.nspname::text collate "C" as schema, p.proname::text collate "C" as name,
		       max(p.provolatile::text collate "C") as volatility
		from pg_catalog.pg_proc p
		join pg_catalog.pg_namespace n on n.oid = p.pronamespace
		where n.nspname = 'pg_catalog'
		   or exists (
		        select 1 from pg_catalog.pg_depend d
		        where d.classid = 'pg_catalog.pg_proc'::regclass and d.objid = p.oid
		          and d.objsubid = 0 and d.refclassid = 'pg_catalog.pg_extension'::regclass
		          and d.deptype = 'e'
		   )
		group by schema, name
		order by schema, name`)
	return collect[BuiltinFunction](rows, err, "built-in and extension functions")
}

// FormatBuiltinFunctions writes the catalog inventory and preserves the supplied reasons.
func FormatBuiltinFunctions(functions []BuiltinFunction, reasons ...map[sqltree.FunctionName]string) string {
	var out strings.Builder
	out.WriteString(sqltree.BuiltinHeader)
	for _, fn := range functions {
		out.WriteString(fn.Schema)
		out.WriteByte('\t')
		out.WriteString(fn.Name)
		out.WriteByte('\t')
		out.WriteString(fn.Volatility)
		if len(reasons) > 0 && reasons[0][fn.NameKey()] != "" {
			out.WriteByte('\t')
			out.WriteString(reasons[0][fn.NameKey()])
		}
		out.WriteByte('\n')
	}
	return out.String()
}

// ReadFunctionDefinitions returns each SQL or PL/pgSQL function's CREATE FUNCTION
// statement, keyed by OID to distinguish overloads.
func ReadFunctionDefinitions(ctx context.Context, db DB) (map[uint32]string, error) {
	rows, err := db.Query(ctx, `
		select p.oid, pg_catalog.pg_get_functiondef(p.oid)
		from pg_catalog.pg_proc p
		join pg_catalog.pg_namespace n on n.oid = p.pronamespace
		join pg_catalog.pg_language l on l.oid = p.prolang
		where n.nspname = 'public' and p.prokind = 'f' and l.lanname in ('sql', 'plpgsql')`)
	if err != nil {
		return nil, fmt.Errorf("read catalog function definitions: %w", err)
	}
	var oid uint32
	var definition string
	definitions := make(map[uint32]string)
	_, err = pgx.ForEachRow(rows, []any{&oid, &definition}, func() error {
		definitions[oid] = definition
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read catalog function definitions: %w", err)
	}
	return definitions, nil
}

func collect[T any](rows pgx.Rows, err error, subject string) ([]T, error) {
	if err == nil {
		var result []T
		result, err = pgx.CollectRows(rows, pgx.RowToStructByPos[T])
		if err == nil {
			return result, nil
		}
	}
	return nil, fmt.Errorf("read catalog %s: %w", subject, err)
}
