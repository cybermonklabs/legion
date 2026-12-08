package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// session is the connection one added file runs on, in the transaction mode of its first line:
// inside one transaction, or, for a marked file, outside any. Every read a rule makes of the
// database runs here, before the statement runs, so it sees what the file's earlier statements made,
// its temporary schema and its settings.
type session struct {
	ctx  context.Context
	run  *scratchRun
	conn *pgx.Conn
	tx   pgx.Tx
	// depth counts the reads under another search_path that are open (under).
	depth int
}

type querier interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

// openSession connects to the run's database and readies it as Dispatch's runner readies a
// migration's session (pgmigrate.Pin, pgmigrate.PinSession): inside a transaction unless
// nonTransactional, and, where role is not empty, as that role, so what the file creates is that
// role's from the start.
func (r *scratchRun) openSession(ctx context.Context, nonTransactional bool, role string) (*session, error) {
	conn, err := pgx.Connect(ctx, r.url)
	if err != nil {
		return nil, fmt.Errorf("connect to the scratch database: %w", err)
	}
	s := &session{ctx: ctx, run: r, conn: conn}
	if err := s.ready(nonTransactional, role); err != nil {
		_ = conn.Close(context.Background())
		return nil, err
	}
	return s, nil
}

func (s *session) ready(nonTransactional bool, role string) error {
	setRole := "set local role "
	if nonTransactional {
		if err := pgmigrate.PinSession(s.ctx, s.conn); err != nil {
			return err
		}
		setRole = "set role "
	} else {
		tx, err := s.conn.Begin(s.ctx)
		if err != nil {
			return err
		}
		s.tx = tx
		if err := pgmigrate.Pin(s.ctx, tx); err != nil {
			return err
		}
	}
	if role != "" {
		if _, err := s.q().Exec(s.ctx, setRole+pgx.Identifier{role}.Sanitize()); err != nil {
			return fmt.Errorf("take the owner's role: %w", err)
		}
	}
	return nil
}

func (s *session) q() querier {
	if s.tx != nil {
		return s.tx
	}
	return s.conn
}

// exec runs one statement of the file, as the simple protocol sends a migration's text.
func (s *session) exec(sql string) error {
	_, err := s.q().Exec(s.ctx, sql, pgx.QueryExecModeSimpleProtocol)
	return err
}

// finish commits the file's transaction where commit is set and it has one, else rolls it back,
// and closes the connection.
func (s *session) finish(commit bool) error {
	var err error
	if s.tx != nil {
		if commit {
			err = s.tx.Commit(s.ctx)
		} else {
			err = s.tx.Rollback(context.Background())
		}
	}
	return errors.Join(err, s.conn.Close(context.Background()))
}

// postgresRefusal is the refusal of a statement PostgreSQL raised an error for, carrying its message.
func postgresRefusal(statement int, err error) error {
	var pgError *pgconn.PgError
	if errors.As(err, &pgError) {
		return fmt.Errorf("PostgreSQL refused statement %d: %s (SQLSTATE %s)", statement, pgError.Message, pgError.Code)
	}
	return fmt.Errorf("PostgreSQL refused statement %d: %w", statement, err)
}

// relationColumns read a relation for a rule: its kind and name, its owner's role and whether an
// extension owns it, and, for an index or a sequence a column owns, the table it belongs to.
var relationColumns = `
	select c.oid, c.relkind::text, n.nspname::text, c.relname::text, c.relowner,
		` + isExtensionMemberSQL("pg_class", "c.oid") + `,
		coalesce(t.oid, 0), coalesce(t.relkind::text, ''), coalesce(tn.nspname::text, ''), coalesce(t.relname::text, ''), coalesce(t.relowner, 0)
	from pg_catalog.pg_class c
	join pg_catalog.pg_namespace n on n.oid = c.relnamespace
	left join pg_catalog.pg_index i on i.indexrelid = c.oid
	left join (` + columnOwnedSequencesSQL + `) o on o.seq = c.oid
	left join pg_catalog.pg_class t on t.oid = coalesce(i.indrelid, o.tab)
	left join pg_catalog.pg_namespace tn on tn.oid = t.relnamespace`

func (s *session) relations(where string, args ...any) ([]object, error) {
	rows, err := s.q().Query(s.ctx, relationColumns+" where "+where+" order by n.nspname, c.relname", args...)
	if err != nil {
		return nil, fmt.Errorf("read the catalog: %w", err)
	}
	var objects []object
	var oid, owner, tableOID, tableOwner uint32
	var relkind, schema, name, tableKind, tableSchema, tableName string
	var member bool
	_, err = pgx.ForEachRow(rows, []any{&oid, &relkind, &schema, &name, &owner, &member, &tableOID, &tableKind, &tableSchema, &tableName, &tableOwner}, func() error {
		o := object{oid: oid, kind: relationKind(relkind), name: relation{schema: schema, name: name}, owner: s.run.owner(owner)}
		if tableOID != 0 {
			o.table = &object{oid: tableOID, kind: relationKind(tableKind), name: relation{schema: tableSchema, name: tableName}, owner: s.run.owner(tableOwner)}
			o.owner = o.table.owner
		}
		if member {
			o.owner = ""
		}
		objects = append(objects, o)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the catalog: %w", err)
	}
	return objects, nil
}

func (s *session) one(where string, args ...any) (object, error) {
	objects, err := s.relations(where, args...)
	if err != nil || len(objects) == 0 {
		return object{}, err
	}
	return objects[0], nil
}

// relationKind is the object kind of a pg_class relkind.
func relationKind(relkind string) pg.ObjectType {
	switch relkind {
	case "r", "p", "f":
		return pg.ObjectType_OBJECT_TABLE
	case "v":
		return pg.ObjectType_OBJECT_VIEW
	case "m":
		return pg.ObjectType_OBJECT_MATVIEW
	case "S":
		return sequenceObject
	case "i", "I":
		return indexObject
	case "c":
		return pg.ObjectType_OBJECT_TYPE
	}
	return 0
}

func (s *session) relation(name relation, _ pg.ObjectType) (object, error) {
	return s.one("c.oid = pg_catalog.to_regclass($1)", name.quoted())
}

func (s *session) createTarget(name relation, temporary bool) (string, object, error) {
	schema := name.schema
	if schema == "" || schema == "pg_temp" {
		query := "select coalesce(pg_catalog.current_schema(), '')"
		if temporary || schema == "pg_temp" {
			query = "select coalesce((select nspname::text from pg_catalog.pg_namespace where oid = pg_catalog.pg_my_temp_schema()), 'pg_temp')"
		}
		if err := s.q().QueryRow(s.ctx, query).Scan(&schema); err != nil {
			return "", object{}, fmt.Errorf("read the creation schema: %w", err)
		}
	}
	held, err := s.inSchema(schema, name.name)
	return schema, held, err
}

func (s *session) inSchema(schema, name string) (object, error) {
	return s.one("n.nspname = $1 and c.relname = $2", schema, name)
}

func (s *session) children(table object, partitionsOnly bool) ([]object, error) {
	return s.relations(`c.oid in (
		with recursive tree(oid) as (
			select i.inhrelid from pg_catalog.pg_inherits i join pg_catalog.pg_class k on k.oid = i.inhrelid
			where i.inhparent = $1 and (not $2 or k.relispartition)
			union
			select i.inhrelid from pg_catalog.pg_inherits i join tree on i.inhparent = tree.oid
			join pg_catalog.pg_class k on k.oid = i.inhrelid where not $2 or k.relispartition
		) select oid from tree)`, table.oid, partitionsOnly)
}

var typeQuery = `
	select t.oid, n.nspname::text, t.typname::text, t.typowner, t.typtype::text, coalesce(c.relowner, 0),
		` + isExtensionMemberSQL("pg_type", "t.oid") + `
	from pg_catalog.pg_type t join pg_catalog.pg_namespace n on n.oid = t.typnamespace
	left join pg_catalog.pg_class c on c.oid = t.typrelid and c.relkind <> 'c'
	where t.oid = pg_catalog.to_regtype($1)`

func (s *session) typ(name relation) (object, error) {
	var o object
	var owner, relationOwner uint32
	var member bool
	var typtype string
	err := s.q().QueryRow(s.ctx, typeQuery, name.quoted()).Scan(&o.oid, &o.name.schema, &o.name.name, &owner, &typtype, &relationOwner, &member)
	if errors.Is(err, pgx.ErrNoRows) {
		return object{}, nil
	}
	if err != nil {
		return object{}, fmt.Errorf("read the catalog: %w", err)
	}
	o.kind = pg.ObjectType_OBJECT_TYPE
	if typtype == "d" {
		o.kind = pg.ObjectType_OBJECT_DOMAIN
	}
	if relationOwner != 0 {
		owner = relationOwner // A table's row type is the table's.
	}
	if !member {
		o.owner = s.run.owner(owner)
	}
	return o, nil
}

// routineColumns read a function for a rule: its name, its owner's role, whether an extension owns
// it, its language and the search_path its own settings give it.
var routineColumns = `
	select p.oid, n.nspname::text, p.proname::text, p.proowner,
		` + isExtensionMemberSQL("pg_proc", "p.oid") + `,
		l.lanname::text,
		coalesce((select pg_catalog.substr(setting, pg_catalog.length('search_path=') + 1) from pg_catalog.unnest(p.proconfig) setting where pg_catalog.starts_with(setting, 'search_path=') limit 1), '')
	from pg_catalog.pg_proc p
	join pg_catalog.pg_namespace n on n.oid = p.pronamespace
	join pg_catalog.pg_language l on l.oid = p.prolang`

func (s *session) routines(where string, args ...any) ([]routine, error) {
	rows, err := s.q().Query(s.ctx, routineColumns+" where "+where+" order by p.oid", args...)
	if err != nil {
		return nil, fmt.Errorf("read the catalog: %w", err)
	}
	var routines []routine
	var r routine
	var owner uint32
	var member bool
	_, err = pgx.ForEachRow(rows, []any{&r.oid, &r.name.schema, &r.name.name, &owner, &member, &r.language, &r.searchPath}, func() error {
		r.kind = pg.ObjectType_OBJECT_FUNCTION
		r.owner = ""
		if !member {
			r.owner = s.run.owner(owner)
		}
		r.builtin = member || r.name.schema == "pg_catalog"
		routines = append(routines, r)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the catalog: %w", err)
	}
	return routines, nil
}

func (s *session) function(name relation, args []string) (object, error) {
	routines, err := s.routines("p.oid = pg_catalog.to_regprocedure($1)", name.quoted()+"("+strings.Join(args, ", ")+")")
	if err != nil || len(routines) == 0 {
		return object{}, err
	}
	return routines[0].object, nil
}

// functions reads the functions outside pg_catalog and every extension that a call of name can
// reach: each of that name in the schema the call names, or, for an unqualified call, in each schema
// of the session's search_path.
func (s *session) functions(name sqltree.FunctionName) ([]routine, error) {
	routines, err := s.routines(`p.proname = $1 and n.nspname <> 'pg_catalog' and
		case when $2 = '' then n.nspname = any (pg_catalog.current_schemas(true)) else n.nspname = $2 end`, name.Name, name.Schema)
	var schemaRoutines []routine
	for _, r := range routines {
		if !r.builtin {
			schemaRoutines = append(schemaRoutines, r)
		}
	}
	return schemaRoutines, err
}

func (s *session) definition(r routine) (string, error) {
	var definition string
	if err := s.q().QueryRow(s.ctx, "select pg_catalog.pg_get_functiondef($1)", r.oid).Scan(&definition); err != nil {
		return "", fmt.Errorf("read the body of function %s: %w", r.name, err)
	}
	return definition, nil
}

func (s *session) trigger(table object, name string) (object, bool, error) {
	routines, err := s.routines("p.oid = (select tgfoid from pg_catalog.pg_trigger where tgrelid = $1 and tgname = $2)", table.oid, name)
	if err != nil || len(routines) == 0 {
		return object{}, false, err
	}
	return routines[0].object, true, nil
}

// triggerFunctions reads the functions that owner owns, outside pg_catalog and every extension, of
// each trigger that is enabled and that PostgreSQL did not make for a constraint, on any table:
// each function that a write to some table of the database can run as the owner's.
func (s *session) triggerFunctions(owner string) ([]routine, error) {
	routines, err := s.routines(`p.proowner = (select oid from pg_catalog.pg_roles where rolname = $1) and p.oid in (
		select tgfoid from pg_catalog.pg_trigger where not tgisinternal and tgenabled <> 'D')`, s.run.roles[owner])
	var functions []routine
	for _, r := range routines {
		if r.owner == owner && !r.builtin {
			functions = append(functions, r)
		}
	}
	return functions, err
}

// under runs read with the session's search_path set to searchPath, which it then sets back: in a
// savepoint of the file's transaction, or, outside one, in a transaction of its own that it rolls
// back.
func (s *session) under(searchPath string, read func() error) error {
	savepoint := fmt.Sprintf("em_path_%d", s.depth)
	begin, end := []string{"savepoint " + savepoint}, []string{"rollback to savepoint " + savepoint, "release savepoint " + savepoint}
	if s.tx == nil && s.depth == 0 {
		begin, end = []string{"begin"}, []string{"rollback"}
	}
	for _, statement := range begin {
		if _, err := s.conn.Exec(s.ctx, statement); err != nil {
			return fmt.Errorf("read under search_path %s: %w", searchPath, err)
		}
	}
	s.depth++
	defer func() { s.depth-- }()
	_, err := s.conn.Exec(s.ctx, "select pg_catalog.set_config('search_path', $1, true)", searchPath)
	if err == nil {
		err = read()
	}
	for _, statement := range end {
		if _, endErr := s.conn.Exec(s.ctx, statement); endErr != nil {
			return errors.Join(err, fmt.Errorf("read under search_path %s: %w", searchPath, endErr))
		}
	}
	return err
}
