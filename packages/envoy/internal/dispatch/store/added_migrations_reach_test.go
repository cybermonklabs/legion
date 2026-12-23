package store

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// This file holds what addedRule reads of what a statement runs: the tables it fills (fill), the
// statements it reaches through the bodies it calls (readReach), and the tables PostgreSQL empties
// in it (emptiedTables), each read from the catalog at the statement.

// fill marks as the base's each table that check's piece writes, where the piece read a relation
// that counted as the base's right before it (its count of scans grew, every partition and child
// being scanned with pruning off), so a fill whose filter the seeded row does not meet counts too,
// or where a pinned setting moved (moved), since its counts then need not move. A written target
// counts by the name PostgreSQL resolves it to, a view's tables for an updatable view, at top
// level, in a do body the piece runs or in the body of a function it calls as the catalog holds
// that function at the statement (reachOf). Where the piece holds a write or a call the rule cannot
// resolve, every table the change created counts, since any of them may be the one it filled.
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

// pieceReach is what a piece runs as the reader and the catalog read it at its statement: each
// statement it runs, at top level, in a do body or in the body of a function it calls, as the
// catalog then holds that function (catalogDefine), and why it holds a write or a call the rule
// cannot resolve, "" where it holds none: a write into a table an execute template leaves to its
// arguments, an execute of SQL the reader does not read, a call of a pg_catalog function that runs
// a query it is given, or a call pgmigrate.FollowCalls cannot follow.
type pieceReach struct {
	statements []pgmigrate.Statement
	unresolved string
}

// reachOf reads piece's reach on q the first time the func it returns is called, and answers that
// reading at each call.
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

// readReach reads piece's reach (pieceReach) on q.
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

// catalogDefine is pgmigrate.FollowCalls' lookup over the catalog q reads now: every overload of a
// called name of public that no extension owns, as PostgreSQL writes it (catalogDefinitionsQuery,
// catalogFunction), read once for each name. A read that fails is kept in failed, and every later
// lookup then finds nothing.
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

// emptiedTables is each table PostgreSQL empties in check's piece, as the catalog holds the tables
// at the statement: each table a truncate names that the piece runs, at top level, in a body, in a
// function it calls (its reach), in a function a view of public calls in its query, or in a trigger
// function the catalog holds on a table the piece wrote or emptied, with each function those call;
// and, below each, every table of its partition or inheritance tree and every table that
// references one of them by a foreign key, at any depth (emptiedClosure). The written tables are
// those whose count of rows written in the transaction (pg_stat_xact_user_tables) the piece moved.
// A truncate's only needs no reading: a child it leaves keeps its file, and nothing else a data
// statement runs gives a table a new file. A body the rule cannot follow empties nothing.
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

// emptiedClosure is each table a truncate of tables empties, as the catalog holds them now: the
// tables, each table of their partition or inheritance trees below them (pg_inherits), and each
// table that references one of those by a foreign key, which PostgreSQL truncates with them or
// refuses the truncate, at any depth.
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
