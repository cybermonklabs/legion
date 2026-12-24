package store

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func (r *addedRule) fill(ctx context.Context, q pgmigrate.Querier, check *pieceCheck, now activity, snapshot ruleSnapshot, moved bool, reach func() (pieceReach, error)) error {
	read := moved
	for oid, count := range now.scans {
		read = read || count > check.activity.scans[oid] && r.counts(check.before, oid)
	}
	if !read {
		return nil
	}
	reached, err := reach()
	if err != nil {
		return err
	}
	if reached.unresolved != "" {
		for oid, rel := range snapshot.rels {
			if (rel.kind == "r" || rel.kind == "p") && !r.base[oid] {
				r.marked[oid] = true
			}
		}
		return nil
	}
	for _, statement := range reached.statements {
		var written []pgmigrate.RelationName
		switch s := statement.(type) {
		case pgmigrate.DML:
			written = s.Writes
		case pgmigrate.CreateTable:
			written = []pgmigrate.RelationName{s.Table}
		}
		for _, name := range written {
			oid, err := resolve(ctx, q, name)
			if err != nil {
				return err
			}
			tables, err := viewTables(ctx, q, oid)
			if err != nil {
				return err
			}
			for _, table := range tables {
				r.marked[table] = true
			}
		}
	}
	return nil
}

type pieceReach struct {
	statements []pgmigrate.Statement
	unresolved string
}

func reachOf(ctx context.Context, q pgmigrate.Querier, piece pgmigrate.Piece) func() (pieceReach, error) {
	var reached pieceReach
	var err error
	read := false
	return func() (pieceReach, error) {
		if !read {
			read = true
			reached, err = readReach(ctx, q, piece)
		}
		return reached, err
	}
}

func readReach(ctx context.Context, q pgmigrate.Querier, piece pgmigrate.Piece) (pieceReach, error) {
	var reached pieceReach
	unresolved := func(why string) {
		if reached.unresolved == "" {
			reached.unresolved = why
		}
	}
	for _, placed := range piece.Placed {
		reached.statements = append(reached.statements, placed.Statement)
	}
	queries := pgmigrate.QueryFunctions()
	for _, call := range piece.Calls {
		if (call.Schema == "" || call.Schema == "pg_catalog") && slices.Contains(queries, call.Name) {
			unresolved("a call of " + call.String() + ", which runs a query it is given")
		}
	}
	var failed error
	followed, err := pgmigrate.FollowCalls(piece.Calls, catalogDefine(ctx, q, &failed))
	if failed != nil {
		return reached, failed
	}
	if err != nil {
		unresolved(err.Error())
	}
	for _, f := range followed {
		reached.statements = append(reached.statements, f.Statement)
	}
	for _, statement := range reached.statements {
		switch s := statement.(type) {
		case pgmigrate.DML:
			for _, name := range s.Writes {
				if name.Placeholder != "" {
					unresolved("a write into a table an execute template leaves to its argument (" + name.Placeholder + ")")
				}
			}
		case pgmigrate.DynamicSQL:
			unresolved("an execute of SQL the reader does not read")
		}
	}
	return reached, nil
}

func catalogDefine(ctx context.Context, q pgmigrate.Querier, failed *error) func(pgmigrate.RelationName) []pgmigrate.CreateFunction {
	read := map[string][]pgmigrate.CreateFunction{}
	return func(call pgmigrate.RelationName) []pgmigrate.CreateFunction {
		if !inPublic(call) || *failed != nil {
			return nil
		}
		if found, ok := read[call.Name]; ok {
			return found
		}
		rows, err := q.Query(ctx, catalogDefinitionsQuery, []string{call.Name})
		if err != nil {
			*failed = fmt.Errorf("read the definitions of %s: %w", call.Name, err)
			return nil
		}
		var found []pgmigrate.CreateFunction
		var name, oid, text string
		if _, err := pgx.ForEachRow(rows, []any{&name, &oid, &text}, func() error {
			found = append(found, catalogFunction(name, oid, text))
			return nil
		}); err != nil {
			*failed = fmt.Errorf("read the definitions of %s: %w", call.Name, err)
			return nil
		}
		read[call.Name] = found
		return found
	}
}

func emptiedTables(ctx context.Context, q pgmigrate.Querier, check *pieceCheck, now activity, reach func() (pieceReach, error)) (map[int64]bool, error) {
	reached, err := reach()
	if err != nil {
		return nil, err
	}
	var tables []int64
	for oid, count := range now.writes {
		if count != check.activity.writes[oid] {
			tables = append(tables, oid)
		}
	}
	var names []string
	if err := q.QueryRow(ctx, `select array(select distinct p.proname::text
		from pg_class v
		join pg_rewrite w on w.ev_class = v.oid
		join pg_depend d on d.classid = 'pg_rewrite'::regclass and d.objid = w.oid and d.refclassid = 'pg_proc'::regclass
		join pg_proc p on p.oid = d.refobjid
		where v.relkind in ('v', 'm') and v.relnamespace = 'public'::regnamespace and p.pronamespace = 'public'::regnamespace)`).Scan(&names); err != nil {
		return nil, fmt.Errorf("read the functions the views of public call: %w", err)
	}
	var failed error
	define := catalogDefine(ctx, q, &failed)
	emptied, followed := map[int64]bool{}, map[string]bool{}
	for statements := reached.statements; ; {
		var named []int64
		for _, statement := range statements {
			if s, ok := statement.(pgmigrate.Truncate); ok {
				oid, err := resolve(ctx, q, s.Table)
				if err != nil {
					return nil, err
				}
				named = append(named, oid)
			}
		}
		below, err := emptiedClosure(ctx, q, named)
		if err != nil {
			return nil, err
		}
		for _, oid := range below {
			if !emptied[oid] {
				emptied[oid] = true
				tables = append(tables, oid)
			}
		}
		if len(tables) > 0 {
			var triggers []string
			if err := q.QueryRow(ctx, `select array(select distinct p.proname::text
				from pg_trigger g join pg_proc p on p.oid = g.tgfoid
				where not g.tgisinternal and g.tgrelid::int8 = any($1::int8[]) and p.pronamespace = 'public'::regnamespace)`, tables).Scan(&triggers); err != nil {
				return nil, fmt.Errorf("read the trigger functions of the tables %s wrote or emptied: %w", check.migration.Name, err)
			}
			names = append(names, triggers...)
		}
		var calls []pgmigrate.RelationName
		for _, name := range names {
			if !followed[name] {
				followed[name] = true
				calls = append(calls, pgmigrate.RelationName{Name: name})
			}
		}
		if len(calls) == 0 {
			return emptied, nil
		}
		bodies, err := pgmigrate.FollowCalls(calls, define)
		if failed != nil {
			return nil, failed
		}
		statements, tables, names = nil, nil, nil
		if err == nil {
			for _, f := range bodies {
				statements = append(statements, f.Statement)
			}
		}
	}
}

func emptiedClosure(ctx context.Context, q pgmigrate.Querier, tables []int64) ([]int64, error) {
	if len(tables) == 0 {
		return nil, nil
	}
	var closure []int64
	if err := q.QueryRow(ctx, `with recursive emptied(oid) as (
			select t::oid from unnest($1::int8[]) as t
			union
			select below.oid from emptied cross join lateral (
				select h.inhrelid as oid from pg_inherits h where h.inhparent = emptied.oid
				union all
				select c.conrelid from pg_constraint c where c.confrelid = emptied.oid and c.contype = 'f') below
		)
		select array(select oid::int8 from emptied)`, tables).Scan(&closure); err != nil {
		return nil, fmt.Errorf("read the tables a truncate of %v empties: %w", tables, err)
	}
	return closure, nil
}
