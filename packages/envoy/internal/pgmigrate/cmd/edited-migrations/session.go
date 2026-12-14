package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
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
	// login is the owner ID whose role the session logged in as, or "" for the server's superuser.
	login string
	// depth counts the reads under another search_path that are open (under).
	depth int
	// outsideDepth counts the reads of a body that runs after the file that are open (outside):
	// their relation names resolve as outside the file's session, with no temporary object.
	outsideDepth int
	// persistentDepth counts the reads in the file's session of a body that also runs after the file
	// that are open (persistent): each of their names must resolve there as it does after the file,
	// under afterPath, and no relation name to a temporary relation.
	persistentDepth int
	afterPath       string
	// pinned are the session's settings as the runner's pin left them, before the file's first
	// statement: a body that runs after the file runs under them there (persistent).
	pinned map[string]string
}

type querier interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

// openSession connects to the run's database and readies it as Dispatch's runner readies a
// migration's session (pgmigrate.Pin, pgmigrate.PinSession): inside a transaction unless
// nonTransactional, and, where owner is not empty, logged in as that owner's role (scratchRun), so
// what the file creates is that role's from the start and PostgreSQL refuses what the role may not
// do. An empty owner logs in as the server's superuser.
func (r *scratchRun) openSession(ctx context.Context, nonTransactional bool, owner string) (*session, error) {
	config, err := pgx.ParseConfig(r.url)
	if err != nil {
		return nil, errors.New("the Postgres URL does not parse")
	}
	if owner != "" {
		if config, err = r.login(owner); err != nil {
			return nil, err
		}
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("connect to the scratch database: %w", err)
	}
	s := &session{ctx: ctx, run: r, conn: conn, login: owner}
	err = s.ready(nonTransactional)
	if err == nil {
		s.pinned, err = s.settings()
	}
	if err != nil {
		_ = conn.Close(context.Background())
		return nil, err
	}
	return s, nil
}

// settings reads each setting of the session by its name.
func (s *session) settings() (map[string]string, error) {
	rows, err := s.q().Query(s.ctx, "select name, setting from pg_catalog.pg_settings")
	if err != nil {
		return nil, fmt.Errorf("read the settings: %w", err)
	}
	settings := map[string]string{}
	var name, setting string
	_, err = pgx.ForEachRow(rows, []any{&name, &setting}, func() error {
		settings[name] = setting
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the settings: %w", err)
	}
	return settings, nil
}

// changesNoResult reports whether the setting name changes no row a statement reads or writes, so
// a file may change it before it runs a body that runs after the file too: a timeout, which can
// only refuse; a planner, cost or memory setting; a message or log setting; and search_path, whose
// effect on names the session's reads compare with after the file (relation, functions).
func changesNoResult(name string) bool {
	for _, prefix := range []string{"enable_", "log_", "geqo", "jit", "max_parallel_", "parallel_"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	switch name {
	case "search_path", "lock_timeout", "statement_timeout", "idle_in_transaction_session_timeout", "idle_session_timeout",
		"transaction_timeout", "application_name", "client_min_messages", "work_mem", "maintenance_work_mem", "temp_buffers",
		"hash_mem_multiplier", "effective_cache_size", "random_page_cost", "seq_page_cost", "cpu_tuple_cost",
		"cpu_index_tuple_cost", "cpu_operator_cost", "from_collapse_limit", "join_collapse_limit", "cursor_tuple_fraction":
		return true
	}
	return false
}

// unchangedSettings refuses a setting that the file changed from the runner's pin and that can
// change what a body computes: the body runs under the pinned value after the file.
func (s *session) unchangedSettings() error {
	current, err := s.settings()
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(current)) {
		if pinned, ok := s.pinned[name]; ok && current[name] != pinned && !changesNoResult(name) {
			return fmt.Errorf("a function that runs after the file cannot run here: the file changed setting %s from %q to %q, and the function runs under %q after the file", name, pinned, current[name], pinned)
		}
	}
	return nil
}

func (s *session) ready(nonTransactional bool) error {
	if nonTransactional {
		return pgmigrate.PinSession(s.ctx, s.conn)
	}
	tx, err := s.conn.Begin(s.ctx)
	if err != nil {
		return err
	}
	s.tx = tx
	return pgmigrate.Pin(s.ctx, tx)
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

// inSavepoint runs run in a savepoint of the file's transaction, where it has one, and rolls back to
// it where run fails, so that the session reads the catalog as the earlier statements left it after
// PostgreSQL refused a statement (postgresRefusal).
func (s *session) inSavepoint(run func() error) error {
	if s.tx == nil {
		return run()
	}
	if err := s.exec("savepoint edited_migrations_statement"); err != nil {
		return err
	}
	if err := run(); err != nil {
		if rollbackErr := s.exec("rollback to savepoint edited_migrations_statement"); rollbackErr != nil {
			return errors.Join(err, rollbackErr)
		}
		return err
	}
	return s.exec("release savepoint edited_migrations_statement")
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
	if s.outsideDepth > 0 {
		if temporarySchema(name.schema) {
			return object{}, fmt.Errorf("a body that runs after the file cannot name relation %s: its schema exists only in the file's session", name)
		}
		if name.schema == "" {
			return s.one(`c.oid = (select k.oid from pg_catalog.unnest(pg_catalog.current_schemas(true)) with ordinality p(nspname, place)
				join pg_catalog.pg_namespace n on n.nspname = p.nspname
				join pg_catalog.pg_class k on k.relnamespace = n.oid and k.relname = $1
				where n.oid <> pg_catalog.pg_my_temp_schema() order by p.place limit 1)`, name.name)
		}
	}
	o, err := s.one("c.oid = pg_catalog.to_regclass($1)", name.quoted())
	if err != nil || s.persistentDepth == 0 {
		return o, err
	}
	if temporarySchema(o.name.schema) {
		return object{}, fmt.Errorf("a function that runs after the file cannot name relation %q: in the file's session the name resolves to its temporary relation %s", name.String(), o.name)
	}
	if name.schema == "" {
		var after object
		if err := s.afterTheFile(func() (err error) { after, err = s.relation(name, 0); return err }); err != nil {
			return object{}, err
		}
		if after.oid != o.oid {
			return object{}, fmt.Errorf("a function that runs after the file cannot name relation %q: in the file's session it resolves to %s, and after the file to %s", name.String(), describedRelation(o), describedRelation(after))
		}
	}
	return o, nil
}

// describedRelation names o for a refusal, or says that no relation holds the name.
func describedRelation(o object) string {
	if !o.found() {
		return "no relation"
	}
	return o.name.schema + "." + o.name.name
}

// temporarySchema reports whether schema names the session's temporary schema: pg_temp, or its own
// name, pg_temp_<n>.
func temporarySchema(schema string) bool {
	return schema == "pg_temp" || strings.HasPrefix(schema, "pg_temp_")
}

// outside runs read with each relation name resolved as outside the file's session (relation): the
// temporary schema is left out, also where search_path names pg_temp first, and a name qualified
// with it is refused.
func (s *session) outside(read func() error) error {
	s.outsideDepth++
	defer func() { s.outsideDepth-- }()
	return read()
}

// persistent runs read, a read of a body that runs after the file too, under afterPath there, with
// each name resolved in the file's session (relation, functions). It refuses a relation name that
// resolves to a temporary relation, a name that resolves otherwise than it does after the file, and
// a setting the file changed that can change what the body computes (unchangedSettings): the body
// would act on one object, or compute another result, here than after the file, and another
// owner's body could take from the file which of its own rows to change.
func (s *session) persistent(afterPath string, read func() error) error {
	if s.persistentDepth == 0 {
		if err := s.unchangedSettings(); err != nil {
			return err
		}
	}
	outerPath := s.afterPath
	s.persistentDepth++
	s.afterPath = afterPath
	defer func() { s.persistentDepth--; s.afterPath = outerPath }()
	return read()
}

// afterTheFile runs read with each name resolved as it is after the file: under afterPath, with no
// temporary object (outside).
func (s *session) afterTheFile(read func() error) error {
	depth := s.persistentDepth
	s.persistentDepth = 0
	defer func() { s.persistentDepth = depth }()
	return s.outside(func() error { return s.under(s.afterPath, read) })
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

func (s *session) foreignKeyed(table object) ([]object, error) {
	return s.relations(`c.oid in (
		select k.confrelid from pg_catalog.pg_constraint k where k.contype = 'f' and k.conrelid = $1
		union
		select k.conrelid from pg_catalog.pg_constraint k where k.contype = 'f' and k.confrelid = $1)`, table.oid)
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

// domainQuery reads the first domain that a type reaches (typeRef): the type that $1 names
// (to_regtype), or, where $2 names a relation (to_regclass), the type of its column $3 (%TYPE), or,
// for no column, its row type (%ROWTYPE). The type reaches itself, and each type that a type it
// reaches, other than a domain, is built on: its element type, the type of each field of its
// relation, the subtype of a range and the range of a multirange. The first domain is the one fewest
// steps away, then the first by the fields' order; the type is named where it is not that domain.
var domainQuery = `with recursive
	ref(name, relation, attname) as (select $1::pg_catalog.text, $2::pg_catalog.text, $3::pg_catalog.text),
	root(oid) as (
		select pg_catalog.to_regtype(r.name)::pg_catalog.oid from ref r where r.relation = ''
		union all
		select c.reltype from ref r join pg_catalog.pg_class c on c.oid = pg_catalog.to_regclass(r.relation)
		where r.relation <> '' and r.attname = ''
		union all
		select a.atttypid from ref r join pg_catalog.pg_attribute a on a.attrelid = pg_catalog.to_regclass(r.relation)
		where r.relation <> '' and a.attname = r.attname and a.attnum > 0 and not a.attisdropped),
	reach(oid, depth, rank) as (
		select oid, 0, '{}'::pg_catalog.int4[] from root where oid is not null
		union all
		select s.oid, r.depth + 1, pg_catalog.array_append(r.rank, s.rank)
		from reach r join pg_catalog.pg_type t on t.oid = r.oid and t.typtype <> 'd'
		cross join lateral (
			select t.typelem, 0 where t.typelem <> 0
			union all
			select a.atttypid, a.attnum::pg_catalog.int4 from pg_catalog.pg_attribute a
			where a.attrelid = t.typrelid and a.attnum > 0 and not a.attisdropped
			union all
			select g.rngsubtype, 0 from pg_catalog.pg_range g where g.rngtypid = t.oid
			union all
			select g.rngtypid, 0 from pg_catalog.pg_range g where g.rngmultitypid = t.oid) s(oid, rank))
	select n.nspname::text, d.typname::text,
		case when r.depth > 0 then pg_catalog.format_type((select oid from root), null) else '' end
	from reach r join pg_catalog.pg_type d on d.oid = r.oid and d.typtype = 'd'
	join pg_catalog.pg_namespace n on n.oid = d.typnamespace
	order by r.depth, r.rank
	limit 1`

func (s *session) domain(ref typeRef) (domainUse, error) {
	var use domainUse
	err := s.q().QueryRow(s.ctx, domainQuery, ref.name, ref.relation, ref.column).Scan(&use.domain.schema, &use.domain.name, &use.through)
	if errors.Is(err, pgx.ErrNoRows) {
		return domainUse{}, nil
	}
	if err != nil {
		return domainUse{}, fmt.Errorf("read the catalog: %w", err)
	}
	return use, nil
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

func (s *session) function(name relation, args []string) (routine, error) {
	routines, err := s.routines("p.oid = pg_catalog.to_regprocedure($1)", name.quoted()+"("+strings.Join(args, ", ")+")")
	if err != nil || len(routines) == 0 {
		return routine{}, err
	}
	return routines[0], nil
}

// functions reads the functions outside pg_catalog and every extension that a call of name can
// reach: each of that name in the schema the call names, the session's temporary schema for
// pg_temp, or, for an unqualified call, in each schema of the session's search_path but the
// temporary one, which PostgreSQL never searches for a function (FuncnameGetCandidates). Of an
// unqualified call's functions with the same argument types, PostgreSQL considers only the one of
// the earliest schema of the path, pg_catalog's where the path does not name pg_catalog, so a
// function behind another of its argument types is no candidate.
func (s *session) functions(name sqltree.FunctionName) ([]routine, error) {
	routines, err := s.routines(`p.proname = $1 and n.nspname <> 'pg_catalog' and case
		when $2 = '' then n.nspname = any (pg_catalog.current_schemas(true)) and n.oid <> pg_catalog.pg_my_temp_schema()
			and not exists (select from pg_catalog.pg_proc q join pg_catalog.pg_namespace m on m.oid = q.pronamespace
				where q.proname = p.proname and q.proargtypes = p.proargtypes and m.oid <> pg_catalog.pg_my_temp_schema()
					and pg_catalog.array_position(pg_catalog.current_schemas(true), m.nspname)
						< pg_catalog.array_position(pg_catalog.current_schemas(true), n.nspname))
		when $2 = 'pg_temp' then n.oid = pg_catalog.pg_my_temp_schema()
		else n.nspname = $2 end`, name.Name, name.Schema)
	var schemaRoutines []routine
	for _, r := range routines {
		if !r.builtin {
			schemaRoutines = append(schemaRoutines, r)
		}
	}
	if err != nil || s.persistentDepth == 0 || name.Schema != "" {
		return schemaRoutines, err
	}
	var after []routine
	if err := s.afterTheFile(func() (err error) { after, err = s.functions(name); return err }); err != nil {
		return nil, err
	}
	oids := func(routines []routine) []uint32 {
		var oids []uint32
		for _, r := range routines {
			oids = append(oids, r.oid)
		}
		return oids
	}
	if !slices.Equal(oids(schemaRoutines), oids(after)) {
		return nil, fmt.Errorf("a function that runs after the file cannot call %s: in the file's session the call reaches other functions than after the file", name.Name)
	}
	return schemaRoutines, nil
}

func (s *session) definition(r routine) (string, error) {
	var definition string
	if err := s.q().QueryRow(s.ctx, "select pg_catalog.pg_get_functiondef($1)", r.oid).Scan(&definition); err != nil {
		return "", fmt.Errorf("read the body of function %s: %w", r.name, err)
	}
	return definition, nil
}

func (s *session) holdsBody(text string) (bool, error) {
	var held bool
	if err := s.q().QueryRow(s.ctx, "select exists (select from pg_catalog.pg_proc where prosrc = $1)", text).Scan(&held); err != nil {
		return false, fmt.Errorf("read the catalog: %w", err)
	}
	return held, nil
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

func (s *session) writtenTables() ([]object, error) {
	return s.relations(`c.oid in (select relid from pg_catalog.pg_stat_xact_user_tables where n_tup_ins + n_tup_upd + n_tup_del > 0)`)
}

func (s *session) deferrableTriggers(table object) ([]routine, error) {
	return s.routines(`p.oid in (select tgfoid from pg_catalog.pg_trigger
		where tgrelid = $1 and not tgisinternal and tgenabled <> 'D' and tgdeferrable)`, table.oid)
}

// storedTexts read what PostgreSQL may run for a statement that reads the relation $1 or, where $2
// is set, writes it, outside pg_catalog, information_schema and every extension: each row is what
// the text is (storedSources, and a label), and the text, as PostgreSQL deparses it under the
// session's search_path. A read runs a view's or a materialized view's query and a table's row-level
// security policies, and folds the partition-key expressions of the relation and its ancestors, its
// check constraints, its index expressions and predicates and the expressions of its extended
// statistics (storedSource.folded). A write also runs each column default and generated column
// (pg_attrdef), each check constraint and default of the domain of a column and of the domains and
// element types it is built on, the condition and actions of each rule but a view's own (_RETURN),
// and the WHEN condition of each enabled trigger that PostgreSQL did not make for a constraint.
var storedTexts = `with recursive
	r as (select c.oid, c.relkind from pg_catalog.pg_class c
		where c.oid = $1 and c.relnamespace in (` + userNamespacesSQL + `)
			and not ` + isExtensionMemberSQL("pg_class", "c.oid") + `),
	ancestors(oid) as (
		select r.oid from r
		union
		select i.inhparent from pg_catalog.pg_inherits i join ancestors a on a.oid = i.inhrelid),
	types(oid) as (
		select a.atttypid from pg_catalog.pg_attribute a join r on r.oid = a.attrelid
		where $2 and a.attnum > 0 and not a.attisdropped
		union
		select case when t.typtype = 'd' then t.typbasetype else t.typelem end
		from pg_catalog.pg_type t join types y on y.oid = t.oid
		where t.typtype = 'd' or t.typelem <> 0)
	select 'query', 0::oid, 'the query', pg_catalog.pg_get_viewdef(r.oid) from r where r.relkind in ('v', 'm')
	union all
	select 'policy', 0::oid, 'policy ' || pg_catalog.quote_ident(p.polname), pg_catalog.pg_get_expr(e.expr, p.polrelid)
	from pg_catalog.pg_policy p join r on r.oid = p.polrelid
	cross join lateral (values (p.polqual), (p.polwithcheck)) e(expr) where e.expr is not null
	union all
	select 'partition', pt.partrelid,
		case when pt.partrelid = $1 then 'the partition key' else 'the partition key of ' || pg_catalog.quote_ident(pc.relname) end,
		pg_catalog.pg_get_expr(pt.partexprs, pt.partrelid)
	from pg_catalog.pg_partitioned_table pt join pg_catalog.pg_class pc on pc.oid = pt.partrelid
	where pt.partrelid in (select oid from ancestors) and pt.partexprs is not null
		and pc.relnamespace in (` + userNamespacesSQL + `)
		and not ` + isExtensionMemberSQL("pg_class", "pc.oid") + `
	union all
	select 'column', 0::oid, case when a.attgenerated <> '' then 'generated column ' else 'the default of column ' end || pg_catalog.quote_ident(a.attname),
		pg_catalog.pg_get_expr(d.adbin, d.adrelid)
	from pg_catalog.pg_attrdef d join r on r.oid = d.adrelid
	join pg_catalog.pg_attribute a on a.attrelid = d.adrelid and a.attnum = d.adnum
	where $2
	union all
	select 'check', 0::oid, 'check constraint ' || pg_catalog.quote_ident(k.conname), pg_catalog.pg_get_expr(k.conbin, k.conrelid)
	from pg_catalog.pg_constraint k join r on r.oid = k.conrelid where k.contype = 'c'
	union all
	select 'column', 0::oid, 'check constraint ' || pg_catalog.quote_ident(k.conname) || ' of domain ' || pg_catalog.format_type(k.contypid, null),
		pg_catalog.pg_get_expr(k.conbin, 0)
	from pg_catalog.pg_constraint k join types y on y.oid = k.contypid where k.contype = 'c'
	union all
	select 'column', 0::oid, 'the default of domain ' || pg_catalog.format_type(t.oid, null), pg_catalog.pg_get_expr(t.typdefaultbin, 0)
	from pg_catalog.pg_type t join types y on y.oid = t.oid where t.typtype = 'd' and t.typdefaultbin is not null
	union all
	select 'index', 0::oid, 'index ' || pg_catalog.quote_ident(x.relname), pg_catalog.pg_get_expr(e.expr, i.indrelid)
	from pg_catalog.pg_index i join r on r.oid = i.indrelid join pg_catalog.pg_class x on x.oid = i.indexrelid
	cross join lateral (values (i.indexprs), (i.indpred)) e(expr) where e.expr is not null
	union all
	select 'statistics', 0::oid, 'statistics ' || pg_catalog.quote_ident(x.stxname), e.expr
	from pg_catalog.pg_statistic_ext x join r on r.oid = x.stxrelid
	cross join lateral pg_catalog.unnest(pg_catalog.pg_get_statisticsobjdef_expressions(x.oid)) e(expr)
	union all
	select 'rule', 0::oid, 'rule ' || pg_catalog.quote_ident(w.rulename), pg_catalog.pg_get_ruledef(w.oid)
	from pg_catalog.pg_rewrite w join r on r.oid = w.ev_class where $2 and w.rulename <> '_RETURN'
	union all
	select 'trigger', 0::oid, 'the WHEN condition of trigger ' || pg_catalog.quote_ident(t.tgname), pg_catalog.pg_get_triggerdef(t.oid)
	from pg_catalog.pg_trigger t join r on r.oid = t.tgrelid
	where $2 and not t.tgisinternal and t.tgenabled <> 'D' and t.tgqual is not null`

// stored reads what PostgreSQL may run for a statement that reads o or, where written is set,
// writes it (storedTexts), and for a write the functions of the table's enabled triggers that
// PostgreSQL did not make for a constraint, and the tables, partitions among them, whose foreign key
// to o has a referential action that deletes or updates their rows (CASCADE, SET NULL or SET
// DEFAULT) on a delete or an update of o's.
func (s *session) stored(o object, written bool) (storedRelation, error) {
	rows, err := s.q().Query(s.ctx, storedTexts, o.oid, written)
	if err != nil {
		return storedRelation{}, fmt.Errorf("read what %s %q runs: %w", objectKind(o.kind), o.name, err)
	}
	var stored storedRelation
	var source, label, text string
	var origin uint32
	_, err = pgx.ForEachRow(rows, []any{&source, &origin, &label, &text}, func() error {
		stored.sql = append(stored.sql, storedSQL{source: storedSources[source], origin: origin, label: label, text: text})
		return nil
	})
	if err != nil {
		return storedRelation{}, fmt.Errorf("read what %s %q runs: %w", objectKind(o.kind), o.name, err)
	}
	if !written {
		return stored, nil
	}
	if stored.triggers, err = s.routines(`p.oid in (select tgfoid from pg_catalog.pg_trigger
		where tgrelid = $1 and not tgisinternal and tgenabled <> 'D')`, o.oid); err != nil {
		return storedRelation{}, err
	}
	stored.cascades, err = s.relations(`c.oid in (select k.conrelid from pg_catalog.pg_constraint k
		where k.contype = 'f' and k.confrelid = $1 and (k.confdeltype in ('c', 'n', 'd') or k.confupdtype in ('c', 'n', 'd')))`, o.oid)
	return stored, err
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
