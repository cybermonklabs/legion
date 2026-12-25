// Package contractstore compares installed schemas and the operational SQL of earlier builds.
package contractstore

import (
	"cmp"
	"context"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/tables/catalogstore"
)

type Column struct {
	Number int16
	Type   string
}

type Table struct {
	OID       uint32
	ParentOID uint32
	Columns   map[string]Column
}

type Snapshot struct {
	Tables    map[string]Table
	Functions map[string]string
	Views     map[string]string
}

type Change struct {
	Table  string `json:"table"`
	Column string `json:"column,omitempty"`
	Kind   string `json:"kind"`
}

type MigrationChanges struct {
	Migration string   `json:"migration"`
	Changes   []Change `json:"changes"`
}

func Read(ctx context.Context, db catalogstore.DB) (Snapshot, error) {
	result := Snapshot{Tables: map[string]Table{}, Functions: map[string]string{}, Views: map[string]string{}}
	rows, err := db.Query(ctx, `select c.relname, c.oid,
		coalesce((select i.inhparent from pg_inherits i where i.inhrelid = c.oid and c.relispartition), 0)::oid,
		a.attname, a.attnum, case when a.attnum is null then null else format_type(a.atttypid, a.atttypmod) end
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		left join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
		where n.nspname = 'public' and c.relkind in ('r', 'p')
		and not exists (select from pg_depend d where d.classid = c.tableoid and d.objid = c.oid and d.deptype = 'e')
		order by c.relname, a.attnum`)
	if err != nil {
		return result, err
	}
	type field struct {
		Table       string
		OID, Parent uint32
		Name        *string
		Number      *int16
		Type        *string
	}
	fields, err := pgx.CollectRows(rows, pgx.RowToStructByPos[field])
	if err != nil {
		return result, err
	}
	for _, field := range fields {
		table, ok := result.Tables[field.Table]
		if !ok {
			table = Table{OID: field.OID, ParentOID: field.Parent, Columns: map[string]Column{}}
		}
		if field.Name != nil {
			table.Columns[*field.Name] = Column{Number: *field.Number, Type: *field.Type}
		}
		result.Tables[field.Table] = table
	}
	rows, err = db.Query(ctx, `select p.oid::regprocedure::text, pg_get_functiondef(p.oid)
		from pg_proc p join pg_namespace n on n.oid = p.pronamespace
		join pg_language l on l.oid = p.prolang
		where n.nspname = 'public' and p.prokind = 'f' and l.lanname in ('sql', 'plpgsql')
		and not exists (select from pg_depend d where d.classid = p.tableoid and d.objid = p.oid and d.deptype = 'e')`)
	if err != nil {
		return result, err
	}
	type definition struct{ Name, SQL string }
	functions, err := pgx.CollectRows(rows, pgx.RowToStructByPos[definition])
	if err != nil {
		return result, err
	}
	for _, function := range functions {
		result.Functions[function.Name] = function.SQL
	}
	rows, err = db.Query(ctx, `select c.relname, pg_get_viewdef(c.oid, true)
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relkind in ('v', 'm')
		and not exists (select from pg_depend d where d.classid = c.tableoid and d.objid = c.oid and d.deptype = 'e')`)
	if err != nil {
		return result, err
	}
	views, err := pgx.CollectRows(rows, pgx.RowToStructByPos[definition])
	if err != nil {
		return result, err
	}
	for _, view := range views {
		result.Views[view.Name] = view.SQL
	}
	return result, nil
}

func Compare(before, after Snapshot) []Change {
	var changes []Change
	for name, old := range before.Tables {
		if old.ParentOID != 0 {
			continue
		}
		next, exists := after.Tables[name]
		if !exists {
			changes = append(changes, Change{Table: name, Kind: "dropped"})
			continue
		}
		swapped := false
		if old.OID != next.OID {
			for _, candidate := range after.Tables {
				if candidate.OID == old.OID && candidate.ParentOID == next.OID {
					swapped = true
					break
				}
			}
			if !swapped {
				changes = append(changes, Change{Table: name, Kind: "replaced"})
				continue
			}
		}
		for column, prior := range old.Columns {
			current, exists := next.Columns[column]
			kind := ""
			switch {
			case !exists:
				kind = "dropped"
			case prior.Number != current.Number && !swapped:
				kind = "replaced"
			case prior.Type != current.Type:
				kind = "retyped"
			}
			if kind != "" {
				changes = append(changes, Change{Table: name, Column: column, Kind: kind})
			}
		}
	}
	slices.SortFunc(changes, func(a, b Change) int {
		if order := cmp.Compare(a.Table, b.Table); order != 0 {
			return order
		}
		return cmp.Compare(a.Column, b.Column)
	})
	return changes
}
