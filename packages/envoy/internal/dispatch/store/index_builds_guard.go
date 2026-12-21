package store

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The guard reads every pending migration of a run before the run applies any, so a refused run
// leaves the database wholly on the earlier schema, and refuses a statement that would build or
// rebuild an index of a table above the store's bound, or rewrite such a table, in the release
// path. It is an allow-list (largeTableRule): every statement the reader reads is a kind, and on a
// table above the bound, or one the guard cannot resolve, only the kinds the allow-list admits
// pass, under their conditions, so a form that rebuilds and that no list here names is refused by
// construction (store/README.md, "Migration guardrails").

// LargeTableRefusal is a statement of a pending migration the guard refuses: it would build or
// rebuild an index of a table above the store's bound, or rewrite one, in the release path, or it
// is a form the guard refuses at any size because it cannot judge it.
type LargeTableRefusal struct {
	Migration string
	Statement string // the statement's form, as the reader gives it
	Table     string
	Index     string // where the statement names one
	Bytes     int64
	Limit     int64
	Fix       string
	// why is what the guard read that refuses the statement.
	why string
}

func (r *LargeTableRefusal) Error() string {
	var b strings.Builder
	b.WriteString("migration " + r.Migration + ": " + r.Statement)
	if r.Index != "" {
		b.WriteString(" (index " + r.Index + ")")
	}
	if r.Table != "" {
		b.WriteString(" on " + r.Table)
	}
	if r.Bytes > r.Limit {
		fmt.Fprintf(&b, ", %d bytes, above the store's large-table bound of %d bytes", r.Bytes, r.Limit)
	}
	if r.why != "" {
		b.WriteString(": " + r.why)
	}
	b.WriteString("; the fix: " + r.Fix)
	b.WriteString("; since the migration has merged already, a release carries the recovery: an entry of store.SupersededMigrations for its version, beside the later migration that carries its effect where one does, naming each object that may differ (store/README.md, \"Migration guardrails\")")
	return b.String()
}

// The fix a refusal names for each form (store/README.md, "Migration guardrails").
const (
	fixMarkedBuild       = "a marked build in a migration of its own, whose first line is `-- pgmigrate:non-transactional`, building the index with create index concurrently if not exists"
	fixUniqueBuild       = "a migration that drops the constraint if it exists, then a marked unique build (create unique index concurrently if not exists, in a migration of its own whose first line is `-- pgmigrate:non-transactional`) whose index holds the key, with no constraint"
	fixReindex           = "a marked build of the same definition under a new name, and the retirement of the old index (store.RetiredIndexes), which a release before lists as no longer owed where a marked build declares it"
	fixAttach            = "a marked build of each of the parent's indexes on the partition, in an earlier release, so that the attach finds a valid index of each definition and builds none"
	fixKeyConstraint     = "no route builds a primary-key or exclusion constraint off the release path: the superseded entry names the constraint as a difference, and store/README.md, \"Rolling releases\", says how a person plans such a change"
	fixNewColumn         = "a new column, a backfill, writes to both columns, and a later drop of the old column (store/README.md, \"Rolling releases\"), after a release that lists as no longer owed each index of a marked build that names that column"
	fixAddedColumn       = "a nullable column with no volatile default, filled by a trigger and a batched backfill, as the landed search-column migrations do; a change of its type, of a domain of its type or of a function its default calls goes in an earlier release"
	fixPersonPlans       = "no migration runs it on a table above the bound: the superseded entry names what differs, and store/README.md, \"Rolling releases\", says how a person plans such a change"
	fixUnclassifiedAlter = "the guard's classification (pgmigrate's statement reader) gains the subcommand first, with its test"
	fixUnclassified      = "pgmigrate's statement reader classifies the statement first, with its test; until then it is refused at any size"
	fixPartitioned       = "PostgreSQL builds no index of a partitioned table concurrently, so a background task of the store that builds the index on each partition, as api.RunMeaningVectorIndexBuild builds each partition's HNSW index; no task builds any other index of a partitioned table today, so such a task is new work"
	fixRename            = "define the function under its new name with create function, so every call names a body the guard and CI read"
	fixDynamic           = "write the SQL an execute runs as a string literal, or as format's literal template whose %I or %L stands only for a table's or an index's name and whose %s stands only for a variable the enclosing block declares as an integer type, so the guard can read it"
	fixPlaceholder       = "name the table or the index in the text rather than through the execute template's placeholder, so the guard can read its size"
	fixUnresolved        = "name a table that exists, or that an earlier statement of the run creates or renames to, so the guard can read its size"
	fixTypeAttribute     = "a new type, and a column of it by the new-column route (store/README.md, \"Rolling releases\")"
)

// guardRun reads every pending migration of migrations that selected admits, those recorded and
// those of the superseded list left out, and refuses the run before it applies any where a
// statement of them, or of a body they define or call, would build or rebuild an index of a table
// above the store's bound or rewrite one, or is a form the guard cannot judge. It reads the catalog
// on conn, whose session it pins under the run's Locking, a lock timeout tried again within the
// run's retry budget.
func (s *Store) guardRun(ctx context.Context, conn *pgx.Conn, run pgmigrate.Locking, migrations []pgmigrate.Migration, recorded map[int]bool, selected func(int) bool) error {
	superseded := s.supersededByVersion()
	var pending []pgmigrate.Migration
	for _, migration := range migrations {
		if !selected(migration.Version) {
			continue
		}
		if _, skip := superseded[migration.Version]; !skip && !recorded[migration.Version] {
			pending = append(pending, migration)
		}
	}
	if len(pending) == 0 {
		return nil
	}
	if err := run.PinSession(ctx, conn); err != nil {
		return fmt.Errorf("pin the large-table guard's settings: %w", err)
	}
	name := pending[0].Name
	overloads, err := catalogOverloads(ctx, conn, run, name, recordedDefinitions(migrations, recorded))
	if err != nil {
		return err
	}
	bound := s.LargeTableBytes()
	reads, refusals := readPending(pending, overloads, bound)
	var statements []pgmigrate.Statement
	for _, read := range reads {
		for _, piece := range read.pieces {
			statements = append(statements, piece.own...)
			for _, followed := range piece.followed {
				statements = append(statements, followed.Statement)
			}
		}
	}
	facts, err := readGuardFacts(ctx, conn, run, name, statements)
	if err != nil {
		return err
	}
	g := newRunGuard(bound, facts)
	for _, read := range reads {
		refusals = append(refusals, g.judgeMigration(read)...)
	}
	if len(refusals) > 0 {
		return fmt.Errorf("migrations refused, none applied: %w", errors.Join(refusals...))
	}
	return nil
}

// guardRead runs read, one statement of the guard's read of what, under run, tried again within
// the run's retry budget where it waits for a lock past the run's lock_timeout (SQLSTATE 55P03):
// each size it reads takes ACCESS SHARE on its table, so behind a holder of ACCESS EXCLUSIVE it
// waits only lock_timeout. name is the run's first pending migration, which the retry's lines name.
func guardRead(ctx context.Context, run pgmigrate.Locking, name, what string, read func(context.Context) error) error {
	err := run.RetryLockTimeouts(ctx, name, func(ctx context.Context) error {
		err := read(ctx)
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == pgerrcode.LockNotAvailable {
			return &pgmigrate.LockTimeoutError{Migration: name, Timeout: cmp.Or(run.Timeout, pgmigrate.LockTimeout),
				Err: fmt.Errorf("the large-table guard's read of %s: %w", what, err)}
		}
		return err
	})
	if err != nil {
		return fmt.Errorf("the large-table guard's read of %s: %w", what, err)
	}
	return nil
}

// functionName is the name of a function or procedure a recorded migration defines, as its text
// writes it: Schema is empty for public or for none written, either of which matches every schema.
type functionName struct {
	Schema string `json:"schema"`
	Name   string `json:"name"`
}

// recordedDefinitions is the name of each function or procedure a recorded migration of
// migrations defines, whose definitions the catalog holds: the set's text says which names are
// migrations', so no extension's function is followed. A text the reader refuses defines nothing,
// as PostgreSQL refuses it too.
func recordedDefinitions(migrations []pgmigrate.Migration, recorded map[int]bool) []functionName {
	seen := map[functionName]bool{}
	var names []functionName
	for _, migration := range migrations {
		if !recorded[migration.Version] {
			continue
		}
		statements, err := pgmigrate.ReadStatements(migration.SQL)
		if err != nil {
			continue
		}
		for _, statement := range statements {
			f, ok := statement.(pgmigrate.CreateFunction)
			name := functionName{Schema: f.Name.Schema, Name: f.Name.Name}
			if ok && f.Name.Known() && !seen[name] {
				seen[name] = true
				names = append(names, name)
			}
		}
	}
	return names
}

// catalogDefinitionsQuery is PostgreSQL's writing (pg_get_functiondef) of every overload of each
// function and procedure ($1, functionNames) the catalog holds outside its own schemas and outside
// every extension, in any schema for a name written with none: an aggregate has no definition to
// write, and prosrc is empty for a begin atomic body, which pg_get_functiondef writes out.
const catalogDefinitionsQuery = `select n.nspname::text, p.proname::text, p.oid::text, pg_get_functiondef(p.oid)
	from pg_proc p join pg_namespace n on n.oid = p.pronamespace
	where p.prokind in ('f', 'p') and n.nspname <> 'information_schema' and n.nspname !~ '^pg_'
		and exists (select from jsonb_to_recordset($1::jsonb) as q(schema text, name text)
			where q.name = p.proname and (q.schema = '' or q.schema = n.nspname))
		and not exists (select from pg_depend d where d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')
	order by n.nspname, p.proname, p.oid`

// overloadKey is one overload of a function: its schema as the reader keeps it, its name and its
// arguments' types (CreateFunction.Args).
type overloadKey struct{ schema, name, args string }

// overloads is each function the guard follows a call to, by overload: the catalog's definition of
// each function a recorded migration defines, replaced or joined, migration by migration of the
// run, by each pending migration's definitions.
type overloads struct {
	order []overloadKey
	defs  map[overloadKey]pgmigrate.CreateFunction
}

func (o *overloads) add(f pgmigrate.CreateFunction) {
	key := overloadKey{f.Name.Schema, f.Name.Name, f.Args}
	if _, ok := o.defs[key]; !ok {
		o.order = append(o.order, key)
	}
	o.defs[key] = f
}

// define is pgmigrate.FollowCalls' lookup: every overload of call's name, in any schema for an
// unqualified call, since search_path can reach any, and in its own schema for a qualified one, or
// written unqualified, whose schema search_path decides.
func (o *overloads) define(call pgmigrate.RelationName) []pgmigrate.CreateFunction {
	var found []pgmigrate.CreateFunction
	for _, key := range o.order {
		if key.name == call.Name && (call.Schema == "" || key.schema == "" || key.schema == call.Schema) {
			found = append(found, o.defs[key])
		}
	}
	return found
}

// catalogOverloads reads, in one statement, the catalog's definition of every overload of each of
// names into the overloads the guard follows. A definition the reader cannot read is followed as a
// body of a language it does not read, which it refuses as dynamic SQL wherever a migration of the
// run calls it.
func catalogOverloads(ctx context.Context, q pgmigrate.Querier, run pgmigrate.Locking, name string, names []functionName) (*overloads, error) {
	o := &overloads{defs: map[overloadKey]pgmigrate.CreateFunction{}}
	if len(names) == 0 {
		return o, nil
	}
	request, err := json.Marshal(names)
	if err != nil {
		return nil, err
	}
	type definition struct{ schema, name, oid, text string }
	var definitions []definition
	if err := guardRead(ctx, run, name, "the functions the recorded migrations define", func(ctx context.Context) error {
		definitions = nil
		rows, err := q.Query(ctx, catalogDefinitionsQuery, string(request))
		if err != nil {
			return err
		}
		var d definition
		_, err = pgx.ForEachRow(rows, []any{&d.schema, &d.name, &d.oid, &d.text}, func() error {
			definitions = append(definitions, d)
			return nil
		})
		return err
	}); err != nil {
		return nil, err
	}
	for _, d := range definitions {
		o.add(catalogFunction(d.schema, d.name, d.oid, d.text))
	}
	return o, nil
}

// catalogFunction is the CreateFunction the reader reads from text, PostgreSQL's writing of the
// function schema.name of oid; where it reads none, one of that name in a language it does not
// read, under an Args of its own, so a call of it is refused rather than passed.
func catalogFunction(schema, name, oid, text string) pgmigrate.CreateFunction {
	if statements, err := pgmigrate.ReadStatements(text); err == nil {
		for _, statement := range statements {
			if f, ok := statement.(pgmigrate.CreateFunction); ok {
				return f
			}
		}
	}
	if schema == "public" {
		schema = ""
	}
	return pgmigrate.CreateFunction{Name: pgmigrate.RelationName{Schema: schema, Name: name}, Args: "the catalog's oid " + oid, Language: "unread"}
}

// migrationRead is a pending migration as the guard reads it: each piece of its text with the
// statements it runs and those of each body it calls.
type migrationRead struct {
	migration pgmigrate.Migration
	pieces    []pieceRead
}

// pieceRead is one piece of a migration's text (guardPieces): the text, its own statements, those
// of each do body and of each function body it defines among them, and the statements of each body
// its calls reach (pgmigrate.FollowCalls).
type pieceRead struct {
	text     string
	own      []pgmigrate.Statement
	followed []pgmigrate.FollowedStatement
}

// guardPieces splits a migration's text into the pieces the guard reads one at a time, so a
// called body's statements are judged after the statement that calls it and before the next:
// each statement pgmigrate.Statements splits, or the whole text where it holds a begin atomic body,
// which Statements would split inside.
func guardPieces(sql string) []string {
	pieces := pgmigrate.Statements(sql)
	for _, piece := range pieces {
		// Each piece is comment-blanked and split only at a semicolon, so a word of the text
		// outside its comments lies whole inside one piece.
		if strings.Contains(strings.ToLower(piece), "atomic") {
			return []string{sql}
		}
	}
	return pieces
}

// pieceText is a piece of a migration's text (guardPieces) as the reader reads it alone: the text,
// its own statements and the names it calls, or why the reader cannot read it.
type pieceText struct {
	text  string
	own   []pgmigrate.Statement
	calls []pgmigrate.RelationName
	err   error
}

// readPieces reads the pieces of each of pending (onProcessors): on a cold migration this read of
// every migration's text is almost all of the guard's time.
func readPieces(pending []pgmigrate.Migration) [][]pieceText {
	texts := make([][]pieceText, len(pending))
	onProcessors(len(pending), func(i int) {
		for _, piece := range guardPieces(pending[i].SQL) {
			own, calls, err := pgmigrate.ReadStatementsAndCalls(piece)
			texts[i] = append(texts[i], pieceText{text: piece, own: own, calls: calls, err: err})
		}
	})
	return texts
}

// onProcessors runs read(i) once for each i below count, on as many processors as the process may
// use, and returns once every call has: the guard's and the step's reads of a run's migration
// texts, one after another, leave the other processors idle while the database waits. Each read is
// of one text alone, so it reads what it would read in order. A single text, and a process that
// may use one processor, are read where they stand.
func onProcessors(count int, read func(i int)) {
	workers := min(runtime.GOMAXPROCS(0), count)
	if workers < 2 {
		for i := range count {
			read(i)
		}
		return
	}
	var wait sync.WaitGroup
	next := make(chan int)
	for range workers {
		wait.Go(func() {
			for i := range next {
				read(i)
			}
		})
	}
	for i := range count {
		next <- i
	}
	close(next)
	wait.Wait()
}

// readPending reads each pending migration (readPieces), then follows each call of its pieces in
// order to the definitions of overloads, which each migration's own definitions then join for the
// migrations after it. A piece the reader cannot read, or a call it cannot follow, is refused here.
func readPending(pending []pgmigrate.Migration, overloads *overloads, bound int64) ([]migrationRead, []error) {
	var reads []migrationRead
	var refusals []error
	var bodies pgmigrate.FunctionBodies
	for i, pieces := range readPieces(pending) {
		migration := pending[i]
		read := migrationRead{migration: migration}
		var defined []pgmigrate.CreateFunction
		for _, piece := range pieces {
			if piece.err != nil {
				refusals = append(refusals, &LargeTableRefusal{Migration: migration.Name, Statement: "a statement the guard's reader cannot read", Limit: bound, Fix: fixUnclassified, why: piece.err.Error()})
				continue
			}
			followed, err := bodies.FollowCalls(piece.calls, overloads.define)
			if err != nil {
				refusals = append(refusals, &LargeTableRefusal{Migration: migration.Name, Statement: "a call the guard cannot follow", Limit: bound, Fix: fixDynamic, why: err.Error()})
			}
			read.pieces = append(read.pieces, pieceRead{text: piece.text, own: piece.own, followed: followed})
			for _, statement := range piece.own {
				if f, ok := statement.(pgmigrate.CreateFunction); ok && f.Name.Known() {
					defined = append(defined, f)
				}
			}
		}
		for _, f := range defined {
			overloads.add(f)
		}
		reads = append(reads, read)
	}
	return reads, refusals
}

// guardFactsQuery reads, in one statement, every size and catalog fact the guard judges with, for
// what $1 (factsRequest) names: each relation of those names and the table of each index among
// them, with its kind, its size (pg_total_relation_size, summed over pg_partition_tree for a
// partitioned table), an index's table, its partitions and inheritance children at any depth, and
// its indexes with each definition (pg_get_indexdef with its name, its table and the ONLY it writes
// for a partitioned index left out), validity, attachment and the kind of the constraint it backs;
// each column a type change names, with its type, its collation, whether an index of its table,
// of a partition or of an inheritance child names it (pg_index.indkey, or a pg_depend row from the
// index to it for an expression or a predicate), and its target's facts: whether every pg_type row
// of that name is pg_catalog's, whether pg_cast casts the column's type to it binary-coercibly, and
// its collation; each type name an added column has, with whether pg_type holds it, the domains of
// each chain of each row of that name and whether one holds a constraint, and the functions a
// default of a chain calls (the funcid and opfuncid of typdefaultbin, since PostgreSQL records no
// pg_depend row for a built-in function) and whether one is volatile; each function a default
// calls, with whether pg_proc holds it and whether an overload of it is volatile. A name of an
// empty schema is public's.
const guardFactsQuery = `with req as (select $1::jsonb as r),
wanted as (
	select c.oid
	from req
	cross join jsonb_to_recordset(req.r->'relations') as q(schema text, name text)
	join pg_namespace n on n.nspname = coalesce(nullif(q.schema, ''), 'public')
	join pg_class c on c.relnamespace = n.oid and c.relname = q.name
),
rels as (
	select oid from wanted
	union
	select i.indrelid from wanted w join pg_index i on i.indexrelid = w.oid
)
select jsonb_build_object(
	'relations', coalesce((select jsonb_agg(jsonb_build_object(
		'oid', c.oid::bigint,
		'schema', case n.nspname when 'public' then '' else n.nspname::text end,
		'name', c.relname::text,
		'kind', c.relkind::text,
		'bytes', case c.relkind
			when 'p' then (select coalesce(sum(pg_total_relation_size(t.relid)), 0) from pg_partition_tree(c.oid) t)
			when 'r' then pg_total_relation_size(c.oid)
			when 'm' then pg_total_relation_size(c.oid)
			else 0 end,
		'table', (select i.indrelid::bigint from pg_index i where i.indexrelid = c.oid),
		'children', (with recursive tree(oid) as (
				select h.inhrelid from pg_inherits h where h.inhparent = c.oid
				union
				select h.inhrelid from tree join pg_inherits h on h.inhparent = tree.oid)
			select coalesce(jsonb_agg(tree.oid::bigint), '[]') from tree),
		'indexes', (select coalesce(jsonb_agg(jsonb_build_object(
				'name', ic.relname::text,
				'definition', regexp_replace(pg_get_indexdef(i.indexrelid), '^(CREATE (UNIQUE )?INDEX) \S+ ON (ONLY )?\S+ ', '\1 '),
				'valid', i.indisvalid,
				'attached', ic.relispartition,
				'constraint', coalesce((select k.contype::text from pg_constraint k
					where k.conindid = i.indexrelid and k.conrelid = c.oid and k.contype in ('p', 'u', 'x') limit 1), ''))
				order by ic.relname), '[]')
			from pg_index i join pg_class ic on ic.oid = i.indexrelid where i.indrelid = c.oid)))
		from rels join pg_class c on c.oid = rels.oid join pg_namespace n on n.oid = c.relnamespace), '[]'),
	'columns', coalesce((select jsonb_agg(jsonb_build_object(
		'schema', q.schema, 'table', q.tbl, 'column', q.col, 'target', q.target,
		'found', a.attnum is not null,
		'type', coalesce(ct.typname::text, ''),
		'collation', coalesce(cc.collname::text, ''),
		'indexed', coalesce((with recursive tree(oid) as (
				select c.oid
				union
				select h.inhrelid from tree join pg_inherits h on h.inhparent = tree.oid)
			select bool_or(pa.attnum = any(i.indkey::int2[]) or exists (select from pg_depend d
				where d.classid = 'pg_class'::regclass and d.objid = i.indexrelid
					and d.refclassid = 'pg_class'::regclass and d.refobjid = tree.oid and d.refobjsubid = pa.attnum))
			from tree
			join pg_attribute pa on pa.attrelid = tree.oid and pa.attname = q.col and pa.attnum > 0 and not pa.attisdropped
			join pg_index i on i.indrelid = tree.oid), false),
		'target_builtin', exists (select from pg_type t where t.typname = q.target)
			and not exists (select from pg_type t join pg_namespace tn on tn.oid = t.typnamespace
				where t.typname = q.target and tn.nspname <> 'pg_catalog'),
		'binary_cast', exists (select from pg_cast k join pg_type t on t.oid = k.casttarget
			join pg_namespace tn on tn.oid = t.typnamespace
			where k.castsource = a.atttypid and t.typname = q.target and tn.nspname = 'pg_catalog' and k.castmethod = 'b'),
		'target_collation', coalesce((select tc.collname::text from pg_type t
			join pg_namespace tn on tn.oid = t.typnamespace join pg_collation tc on tc.oid = t.typcollation
			where t.typname = q.target and tn.nspname = 'pg_catalog'), '')))
		from req
		cross join jsonb_to_recordset(req.r->'columns') as q(schema text, tbl text, col text, target text)
		left join pg_namespace n on n.nspname = coalesce(nullif(q.schema, ''), 'public')
		left join pg_class c on c.relnamespace = n.oid and c.relname = q.tbl
		left join pg_attribute a on a.attrelid = c.oid and a.attname = q.col and a.attnum > 0 and not a.attisdropped
		left join pg_type ct on ct.oid = a.atttypid
		left join pg_collation cc on cc.oid = a.attcollation), '[]'),
	'types', coalesce((select jsonb_agg(jsonb_build_object(
		'name', q.name,
		'found', exists (select from pg_type t where t.typname = q.name),
		'domains', dom.domains, 'constrained', dom.constrained,
		'default_calls', def.calls, 'volatile_default', def.volatile))
		from req
		cross join jsonb_array_elements_text(req.r->'types') as q(name)
		cross join lateral (with recursive chain(oid) as (
				select t.oid from pg_type t where t.typname = q.name and t.typtype = 'd'
				union
				select b.oid from chain join pg_type d on d.oid = chain.oid join pg_type b on b.oid = d.typbasetype
				where b.typtype = 'd')
			select coalesce(jsonb_agg(distinct d.typname::text), '[]') as domains,
				coalesce(bool_or(d.typnotnull or exists (select from pg_constraint k where k.contypid = d.oid)), false) as constrained
			from chain join pg_type d on d.oid = chain.oid) dom
		cross join lateral (with recursive chain(oid) as (
				select t.oid from pg_type t where t.typname = q.name and t.typtype = 'd'
				union
				select b.oid from chain join pg_type d on d.oid = chain.oid join pg_type b on b.oid = d.typbasetype
				where b.typtype = 'd')
			select coalesce(jsonb_agg(distinct p.proname::text), '[]') as calls,
				coalesce(bool_or(p.provolatile = 'v'), false) as volatile
			from chain join pg_type d on d.oid = chain.oid
			cross join lateral regexp_matches(coalesce(d.typdefaultbin::text, ''), ':(funcid|opfuncid) ([0-9]+)', 'g') as m(match)
			join pg_proc p on p.oid = (m.match)[2]::oid) def), '[]'),
	'functions', coalesce((select jsonb_agg(jsonb_build_object(
		'name', q.name,
		'found', exists (select from pg_proc p where p.proname = q.name),
		'volatile', exists (select from pg_proc p where p.proname = q.name and p.provolatile = 'v')))
		from req cross join jsonb_array_elements_text(req.r->'functions') as q(name)), '[]'))`

// factsRequest is what the guard asks guardFactsQuery about: each relation the run's statements
// name, each column a type change names with its target, each type an added column has and each
// function a default calls.
type factsRequest struct {
	Relations []relationRequest `json:"relations"`
	Columns   []columnRequest   `json:"columns"`
	Types     []string          `json:"types"`
	Functions []string          `json:"functions"`
}

type relationRequest struct {
	Schema string `json:"schema"`
	Name   string `json:"name"`
}

type columnRequest struct {
	Schema string `json:"schema"`
	Table  string `json:"tbl"`
	Column string `json:"col"`
	Target string `json:"target"`
}

// guardFacts is what guardFactsQuery read.
type guardFacts struct {
	Relations []catalogRelation      `json:"relations"`
	Columns   []catalogColumn        `json:"columns"`
	Types     []catalogType          `json:"types"`
	Functions []catalogFunctionFacts `json:"functions"`
}

type catalogRelation struct {
	OID      int64          `json:"oid"`
	Schema   string         `json:"schema"`
	Name     string         `json:"name"`
	Kind     string         `json:"kind"`
	Bytes    int64          `json:"bytes"`
	Table    int64          `json:"table"`
	Children []int64        `json:"children"`
	Indexes  []catalogIndex `json:"indexes"`
}

type catalogIndex struct {
	Name       string `json:"name"`
	Definition string `json:"definition"`
	Valid      bool   `json:"valid"`
	Attached   bool   `json:"attached"`
	Constraint string `json:"constraint"`
}

type catalogColumn struct {
	Schema          string `json:"schema"`
	Table           string `json:"table"`
	Column          string `json:"column"`
	Target          string `json:"target"`
	Found           bool   `json:"found"`
	Type            string `json:"type"`
	Collation       string `json:"collation"`
	Indexed         bool   `json:"indexed"`
	TargetBuiltIn   bool   `json:"target_builtin"`
	BinaryCast      bool   `json:"binary_cast"`
	TargetCollation string `json:"target_collation"`
}

type catalogType struct {
	Name            string   `json:"name"`
	Found           bool     `json:"found"`
	Domains         []string `json:"domains"`
	Constrained     bool     `json:"constrained"`
	DefaultCalls    []string `json:"default_calls"`
	VolatileDefault bool     `json:"volatile_default"`
}

type catalogFunctionFacts struct {
	Name     string `json:"name"`
	Found    bool   `json:"found"`
	Volatile bool   `json:"volatile"`
}

// typeName is the name pg_type knows a type by as a statement writes it (AddedColumn.Type,
// AlterColumnType.Type): without its modifier or the [] of an array, and whether it was an array.
func typeName(written string) (name string, array bool) {
	name, array = strings.CutSuffix(written, "[]")
	if i := strings.IndexByte(name, '('); i >= 0 {
		name = name[:i]
	}
	return name, array
}

// serialTypes are the type names whose column's default calls nextval, a volatile function.
var serialTypes = map[string]bool{"serial": true, "bigserial": true, "smallserial": true, "serial2": true, "serial4": true, "serial8": true}

// readGuardFacts reads, in one statement under run (guardRead), every catalog fact the guard
// judges statements with.
func readGuardFacts(ctx context.Context, q pgmigrate.Querier, run pgmigrate.Locking, name string, statements []pgmigrate.Statement) (guardFacts, error) {
	request := factsRequest{Relations: []relationRequest{}, Columns: []columnRequest{}, Types: []string{}, Functions: []string{}}
	seen := map[any]bool{}
	relation := func(n pgmigrate.RelationName) {
		if r := (relationRequest{Schema: n.Schema, Name: n.Name}); n.Known() && !seen[r] {
			seen[r] = true
			request.Relations = append(request.Relations, r)
		}
	}
	for _, statement := range statements {
		switch s := statement.(type) {
		case pgmigrate.TableStatement:
			relation(s.Table)
		case pgmigrate.NoTable:
			for _, dropped := range s.Dropped {
				relation(dropped)
			}
		case pgmigrate.RenameColumn:
			relation(s.Table)
		case pgmigrate.DropConstraint:
			relation(s.Table)
		case pgmigrate.Truncate:
			relation(s.Table)
		case pgmigrate.CreateTable:
			relation(s.Table)
		case pgmigrate.RenameRelation:
			relation(s.Relation)
			relation(s.To)
		case pgmigrate.IndexBuildStatement:
			relation(s.Table)
			relation(pgmigrate.RelationName{Schema: s.Table.Schema, Name: s.Index.Name})
		case pgmigrate.IndexDropStatement:
			for _, index := range s.Indexes {
				relation(index)
			}
		case pgmigrate.ReindexTable:
			relation(s.Table)
		case pgmigrate.ReindexIndex:
			relation(s.Index)
		case pgmigrate.ClusterTable:
			relation(s.Table)
		case pgmigrate.AddIndexConstraint:
			relation(s.Table)
		case pgmigrate.AddColumn:
			relation(s.Table)
			if typ, _ := typeName(s.Column.Type); !seen["type "+typ] {
				seen["type "+typ] = true
				request.Types = append(request.Types, typ)
			}
			for _, call := range s.Column.DefaultCalls {
				if !seen["function "+call] {
					seen["function "+call] = true
					request.Functions = append(request.Functions, call)
				}
			}
		case pgmigrate.AlterColumnType:
			relation(s.Table)
			target, _ := typeName(s.Type)
			if c := (columnRequest{Schema: s.Table.Schema, Table: s.Table.Name, Column: s.Column, Target: target}); s.Table.Known() && !seen[c] {
				seen[c] = true
				request.Columns = append(request.Columns, c)
			}
		case pgmigrate.TableRewrite:
			relation(s.Table)
		case pgmigrate.AttachPartition:
			relation(s.Table)
			relation(s.Partition)
		case pgmigrate.UnclassifiedAlter:
			relation(s.Table)
		case pgmigrate.AlterIndexOther:
			relation(s.Index)
		}
	}
	text, err := json.Marshal(request)
	if err != nil {
		return guardFacts{}, err
	}
	var facts guardFacts
	err = guardRead(ctx, run, name, "the catalog's facts of what the pending migrations name", func(ctx context.Context) error {
		facts = guardFacts{}
		return q.QueryRow(ctx, guardFactsQuery, string(text)).Scan(&facts)
	})
	return facts, err
}

// relKey is a relation's name as the guard keys it: its schema, empty for public, and its name, as
// the reader keeps a RelationName.
type relKey struct{ schema, name string }

func keyOf(n pgmigrate.RelationName) relKey { return relKey{n.Schema, n.Name} }

func (k relKey) String() string {
	if k.schema == "" {
		return k.name
	}
	return k.schema + "." + k.name
}

// runRelation is a relation of the run's map: one the catalog holds, moved by each rename of the
// run with its identity, or a table or an index the run creates.
type runRelation struct {
	name         relKey
	kind         string // pg_class.relkind; r, or p for partitioned, for a table the run creates, i for an index it builds
	created      bool
	bytes        int64
	table        *runRelation   // an index's table
	children     []*runRelation // a table's partitions and inheritance children the run's map holds
	indexes      []catalogIndex
	indexesBuilt bool // an earlier statement of the run builds an index on it
	// definitions is, for a partitioned table the run creates, each index the run gives it, and
	// unread why the guard cannot read one, empty where it reads each (apply).
	definitions []runIndex
	unread      string
}

func (r *runRelation) isTable() bool     { return r.kind == "r" || r.kind == "p" }
func (r *runRelation) isIndex() bool     { return r.kind == "i" || r.kind == "I" }
func (r *runRelation) partitioned() bool { return r.kind == "p" }

// runTouch is a pgmigrate.Touch as the guard places it: on the relation of the run's map it
// touches, or by the last name of a type or a function. any matches every object of its kind: a
// placeholder stood for the name, or the guard cannot place an index the touch names. tracked says
// the run's map follows what it changes (apply): the creation of a table, a rename, or a build on a
// partitioned table the run creates. keepsIndexes says it is a constraint subcommand that builds and
// drops no index (add check, add foreign key, validate constraint, rename constraint, add unique or
// primary key using index).
type runTouch struct {
	kind         pgmigrate.TouchKind
	rel          *runRelation
	object       string
	last         string
	any          bool
	tracked      bool
	keepsIndexes bool
}

// columnKey is a column a type change names, by its table as written, and the change's target.
type columnKey struct {
	table          relKey
	column, target string
}

// runGuard is the guard's state as it reads the run in order: the bound, the catalog's facts, the
// map of the run's names, the types the run creates and the touches of each statement it has read.
// provisional holds, while the guard judges a piece's own statements, the touches of each body the
// piece calls, whose statements it judges after them: a call's statements run at the call's place,
// which a piece's statements may come after, so its own statements are judged as if each had.
type runGuard struct {
	bound        int64
	names        map[relKey]*runRelation
	columns      map[columnKey]catalogColumn
	types        map[string]catalogType
	functions    map[string]catalogFunctionFacts
	createdTypes map[string]bool
	touches      []runTouch
	provisional  []runTouch
}

// newRunGuard is the guard of a run under bound, its map started from facts.
func newRunGuard(bound int64, facts guardFacts) *runGuard {
	g := &runGuard{
		bound: bound, names: map[relKey]*runRelation{}, columns: map[columnKey]catalogColumn{},
		types: map[string]catalogType{}, functions: map[string]catalogFunctionFacts{}, createdTypes: map[string]bool{},
	}
	byOID := map[int64]*runRelation{}
	for _, r := range facts.Relations {
		rel := &runRelation{name: relKey{r.Schema, r.Name}, kind: r.Kind, bytes: r.Bytes, indexes: r.Indexes}
		g.names[rel.name] = rel
		byOID[r.OID] = rel
	}
	for _, r := range facts.Relations {
		rel := byOID[r.OID]
		rel.table = byOID[r.Table]
		for _, child := range r.Children {
			if c := byOID[child]; c != nil {
				rel.children = append(rel.children, c)
			}
		}
	}
	for _, c := range facts.Columns {
		g.columns[columnKey{relKey{c.Schema, c.Table}, c.Column, c.Target}] = c
	}
	for _, t := range facts.Types {
		g.types[t.Name] = t
	}
	for _, f := range facts.Functions {
		g.functions[f.Name] = f
	}
	return g
}

// judgeMigration judges each statement of read in run order, a piece's own statements and then
// those of each body it calls, as the calling migration's, and returns each refusal.
func (g *runGuard) judgeMigration(read migrationRead) []error {
	var refusals []error
	for _, piece := range read.pieces {
		for _, followed := range piece.followed {
			g.provisional = append(g.provisional, g.touchesOf(followed.Statement)...)
		}
		text := ""
		if len(piece.own) == 1 {
			text = piece.text
		}
		for _, statement := range piece.own {
			if refusal := g.judge(read.migration, statement, nil); refusal != nil {
				refusals = append(refusals, refusal)
			}
			g.apply(statement, text)
		}
		g.provisional = nil
		for _, followed := range piece.followed {
			function := followed.Function
			if refusal := g.judge(read.migration, followed.Statement, &function); refusal != nil {
				refusals = append(refusals, refusal)
			}
			g.apply(followed.Statement, "")
		}
	}
	return refusals
}

// tableRef is the table a statement names, as written, and the relation the run's map holds under
// that name, nil where the guard cannot resolve it; index is the index the statement names.
type tableRef struct {
	name  pgmigrate.RelationName
	rel   *runRelation
	index pgmigrate.RelationName
}

// ref is the table named n.
func (g *runGuard) ref(n pgmigrate.RelationName) tableRef {
	ref := tableRef{name: n}
	if n.Known() {
		ref.rel = g.names[keyOf(n)]
	}
	return ref
}

// indexRef is the table of the index named index: pg_index's, or that of the run's build of it,
// as the map holds it. A placeholder, or an index found in neither, gives no table.
func (g *runGuard) indexRef(index pgmigrate.RelationName) tableRef {
	ref := tableRef{index: index}
	if !index.Known() {
		ref.name = index
		return ref
	}
	if found := g.names[keyOf(index)]; found != nil && found.isIndex() && found.table != nil {
		ref.rel = found.table
		ref.name = pgmigrate.RelationName{Schema: found.table.name.schema, Name: found.table.name.name}
	}
	return ref
}

// tablesOf is the table extraction: the tables whose size decides st, false for a kind it has no
// case for, which it reads as naming a table it cannot resolve, so a kind the reader adds is
// refused on a large table until an entry of largeTableRule admits it.
func (g *runGuard) tablesOf(st pgmigrate.Statement) ([]tableRef, bool) {
	table := func(n pgmigrate.RelationName) []tableRef { return []tableRef{g.ref(n)} }
	switch s := st.(type) {
	case pgmigrate.DML, pgmigrate.NoTable, pgmigrate.RenameType, pgmigrate.CreateType, pgmigrate.CreateTable,
		pgmigrate.IndexDropStatement, pgmigrate.CreateFunction, pgmigrate.AlterDomain, pgmigrate.AlterFunction:
		return nil, true
	case pgmigrate.TableStatement:
		if s.Table == (pgmigrate.RelationName{}) {
			return nil, true
		}
		return table(s.Table), true
	case pgmigrate.RenameColumn:
		return table(s.Table), true
	case pgmigrate.DropConstraint:
		return table(s.Table), true
	case pgmigrate.Truncate:
		return table(s.Table), true
	case pgmigrate.RenameRelation:
		return table(s.Relation), true
	case pgmigrate.IndexBuildStatement:
		ref := g.ref(s.Table)
		ref.index = s.Index
		return []tableRef{ref}, true
	case pgmigrate.ReindexTable:
		return table(s.Table), true
	case pgmigrate.ClusterTable:
		return table(s.Table), true
	case pgmigrate.AddIndexConstraint:
		return table(s.Table), true
	case pgmigrate.AddColumn:
		return table(s.Table), true
	case pgmigrate.AlterColumnType:
		return table(s.Table), true
	case pgmigrate.TableRewrite:
		return table(s.Table), true
	case pgmigrate.UnclassifiedAlter:
		return table(s.Table), true
	case pgmigrate.AttachPartition:
		return table(s.Partition), true
	case pgmigrate.ReindexIndex:
		return []tableRef{g.indexRef(s.Index)}, true
	case pgmigrate.AlterIndexOther:
		return []tableRef{g.indexRef(s.Index)}, true
	}
	return nil, false
}

// judge is the guard's whole decision on st, a statement of migration m, or of the body of
// function, which m calls: nil where it is admitted. A kind refused at any size, and a statement
// whose tables include a table above the bound or one the guard cannot resolve, are decided by
// largeTableRule; every other statement is admitted, but for a marked build of a partitioned
// table, which PostgreSQL refuses (0A000) and no runner can build.
func (g *runGuard) judge(m pgmigrate.Migration, st pgmigrate.Statement, function *pgmigrate.RelationName) *LargeTableRefusal {
	refs, ok := g.tablesOf(st)
	ref := tableRef{}
	if len(refs) > 0 {
		ref = refs[0]
	}
	if _, build := st.(pgmigrate.IndexBuildStatement); build && m.NonTransactional && ref.rel != nil && ref.rel.partitioned() {
		return g.refusal(m, st, function, ref, "PostgreSQL refuses a concurrent build of a partitioned table (SQLSTATE 0A000), so no runner can build it, at any size", fixPartitioned)
	}
	large := pgmigrate.RefusedAtAnySize(st) || !ok
	for _, r := range refs {
		large = large || r.rel == nil || r.rel.bytes > g.bound
	}
	if !large {
		return nil
	}
	return g.largeTableRule(m, st, function, ref)
}

// largeTableRule is the large-table allow-list (store/README.md, "Migration guardrails"): the
// decision on st where its table is above the bound or one the guard cannot resolve, nil where
// the list admits its kind, under that entry's condition. Its default refuses, and it refuses
// first every kind pgmigrate.RefusedAtAnySize names, at any size.
func (g *runGuard) largeTableRule(m pgmigrate.Migration, st pgmigrate.Statement, function *pgmigrate.RelationName, ref tableRef) *LargeTableRefusal {
	if pgmigrate.RefusedAtAnySize(st) {
		return g.refusal(m, st, function, tableRef{}, "the guard refuses it at any size, since no check can judge what it runs", fixFor(st, ref))
	}
	switch s := st.(type) {
	case pgmigrate.DML, pgmigrate.TableStatement, pgmigrate.NoTable, pgmigrate.RenameColumn, pgmigrate.RenameType,
		pgmigrate.DropConstraint, pgmigrate.Truncate, pgmigrate.CreateType, pgmigrate.CreateTable, pgmigrate.RenameRelation,
		pgmigrate.IndexDropStatement, pgmigrate.CreateFunction, pgmigrate.AlterDomain, pgmigrate.AlterFunction:
		return nil
	case pgmigrate.IndexBuildStatement:
		if s.Concurrent && m.NonTransactional || s.Only && ref.rel != nil && ref.rel.partitioned() {
			return nil
		}
	case pgmigrate.AddColumn:
		return g.addColumnRefusal(m, s, function, ref)
	case pgmigrate.AlterColumnType:
		return g.alterColumnTypeRefusal(m, s, function, ref)
	case pgmigrate.AttachPartition:
		return g.attachRefusal(m, s, function, ref)
	}
	return g.refusal(m, st, function, ref, unjudgedWhy(ref, "it builds or rebuilds an index of the table, or rewrites the table, in the release path"), fixFor(st, ref))
}

// unjudgedWhy is why a statement on ref is refused: its table is a placeholder or one the guard
// cannot resolve, at any size, or else otherwise.
func unjudgedWhy(ref tableRef, otherwise string) string {
	switch {
	case ref.name.Placeholder != "":
		return "an execute template's " + ref.name.Placeholder + " stands for the part the guard judges, which it cannot read, so it refuses the statement at any size"
	case ref.rel == nil && ref.index.Known() && !ref.name.Known():
		return "the guard finds the index neither in the catalog nor among the run's builds, so it cannot read its table's size and refuses the statement at any size"
	case ref.rel == nil:
		return "the guard finds the table neither in the catalog nor among the run's tables, so it cannot read its size and refuses the statement at any size"
	}
	return otherwise
}

// fixFor is the fix of st's form on ref.
func fixFor(st pgmigrate.Statement, ref tableRef) string {
	switch {
	case ref.name.Placeholder != "":
		return fixPlaceholder
	case ref.rel == nil && !pgmigrate.RefusedAtAnySize(st):
		return fixUnresolved
	}
	switch s := st.(type) {
	case pgmigrate.IndexBuildStatement:
		if ref.rel != nil && ref.rel.partitioned() {
			return fixPartitioned
		}
		return fixMarkedBuild
	case pgmigrate.ReindexTable, pgmigrate.ReindexIndex, pgmigrate.AlterIndexOther:
		return fixReindex
	case pgmigrate.ClusterTable:
		return fixPersonPlans
	case pgmigrate.AddIndexConstraint:
		if s.Kind == pgmigrate.ConstraintUnique {
			return fixUniqueBuild
		}
		return fixKeyConstraint
	case pgmigrate.TableRewrite:
		if s.Kind == pgmigrate.RewriteSetExpression {
			return fixNewColumn
		}
		return fixPersonPlans
	case pgmigrate.UnclassifiedAlter:
		return fixUnclassifiedAlter
	case pgmigrate.DynamicSQL:
		return fixDynamic
	case pgmigrate.AlterTypeAttribute:
		return fixTypeAttribute
	case pgmigrate.RenameFunction, pgmigrate.RenameSchema:
		return fixRename
	}
	return fixUnclassified
}

// refusal is the refusal of st, of migration m or of the body of function, on ref.
func (g *runGuard) refusal(m pgmigrate.Migration, st pgmigrate.Statement, function *pgmigrate.RelationName, ref tableRef, why, fix string) *LargeTableRefusal {
	r := &LargeTableRefusal{Migration: m.Name, Statement: statementForm(st), Limit: g.bound, Fix: fix, why: why}
	if function != nil {
		r.Statement += ", in the body of " + keyOf(*function).String() + ", which the migration calls"
	}
	switch {
	case ref.rel != nil:
		r.Table, r.Bytes = ref.rel.name.String(), ref.rel.bytes
	case ref.name.Placeholder != "":
		r.Table = ref.name.Placeholder
	case ref.name.Known():
		r.Table = keyOf(ref.name).String()
	}
	switch {
	case ref.index.Placeholder != "":
		r.Index = ref.index.Placeholder
	case ref.index.Known():
		r.Index = keyOf(ref.index).String()
	}
	return r
}

// statementForm is st's form, as a refusal names it.
func statementForm(st pgmigrate.Statement) string {
	name := func(n pgmigrate.RelationName) string {
		if n.Placeholder != "" {
			return n.Placeholder
		}
		return keyOf(n).String()
	}
	switch s := st.(type) {
	case pgmigrate.IndexBuildStatement:
		form := "create index"
		if s.Unique {
			form = "create unique index"
		}
		if s.Concurrent {
			form += " concurrently"
		}
		if s.Only {
			form += " on only"
		}
		return form
	case pgmigrate.ReindexTable:
		return "reindex table"
	case pgmigrate.ReindexIndex:
		return "reindex index"
	case pgmigrate.ClusterTable:
		return "cluster"
	case pgmigrate.AddIndexConstraint:
		return "alter table … add " + s.Kind.String() + " constraint"
	case pgmigrate.AddColumn:
		return "alter table … add column " + s.Column.Name + " " + s.Column.Type
	case pgmigrate.AlterColumnType:
		return "alter table … alter column " + s.Column + " type " + s.Type
	case pgmigrate.TableRewrite:
		return "alter table … " + s.Kind.String()
	case pgmigrate.AttachPartition:
		return "alter table " + name(s.Table) + " attach partition " + name(s.Partition)
	case pgmigrate.UnclassifiedAlter:
		return "alter table … " + s.Words
	case pgmigrate.AlterIndexOther:
		return "alter index"
	case pgmigrate.Unclassified:
		if s.Head != "" {
			return s.Head
		}
		return "a statement the reader does not know"
	case pgmigrate.AlterTypeAttribute:
		return "alter type " + name(s.Type) + " … attribute"
	case pgmigrate.DynamicSQL:
		return "an execute of SQL the guard cannot read"
	case pgmigrate.RenameFunction:
		return "a rename or schema move of the function " + name(s.Function)
	case pgmigrate.RenameSchema:
		return "alter schema " + s.Schema + " rename to " + s.To
	}
	return strings.TrimPrefix(fmt.Sprintf("%T", st), "pgmigrate.")
}

// addColumnRefusal is AddColumn's condition on a large table: nil where the column builds no
// index and rewrites nothing, as the catalog's facts and the run's earlier touches say.
func (g *runGuard) addColumnRefusal(m pgmigrate.Migration, s pgmigrate.AddColumn, function *pgmigrate.RelationName, ref tableRef) *LargeTableRefusal {
	refuse := func(why, fix string) *LargeTableRefusal { return g.refusal(m, s, function, ref, why, fix) }
	if ref.rel == nil {
		return refuse(unjudgedWhy(ref, ""), fixFor(s, ref))
	}
	column, rel := s.Column, ref.rel
	switch {
	case column.Unique:
		return refuse("its inline unique builds an index of the table", fixUniqueBuild)
	case column.PrimaryKey:
		return refuse("its inline primary key builds an index of the table", fixKeyConstraint)
	case column.StoredGenerated:
		return refuse("a stored generated column rewrites the table", fixAddedColumn)
	case column.Identity:
		return refuse("an identity column rewrites the table", fixAddedColumn)
	}
	typ, array := typeName(column.Type)
	if serialTypes[typ] {
		return refuse("a serial column's default calls nextval, which is volatile, so it rewrites the table", fixAddedColumn)
	}
	facts := g.types[typ]
	calls := slices.Concat(column.DefaultCalls, facts.DefaultCalls)
	switch {
	case g.touched(pgmigrate.TouchRelation, rel, ""):
		return refuse("an earlier statement of the run created, dropped or renamed the table, so the catalog's facts the guard read before the run are stale", fixAddedColumn)
	case g.touched(pgmigrate.TouchColumn, rel, column.Name):
		return refuse("an earlier statement of the run changed, dropped or renamed a column of its name", fixAddedColumn)
	}
	if name, ok := g.touchedName(pgmigrate.TouchType, append([]string{typ}, facts.Domains...)...); ok {
		return refuse("an earlier statement of the run created, altered, dropped or renamed "+name+", its type or a domain of its type's chain, so the guard cannot read the constraints and defaults the step meets", fixAddedColumn)
	}
	if name, ok := g.touchedName(pgmigrate.TouchFunction, calls...); ok {
		return refuse("an earlier statement of the run defines, alters or drops "+name+", a function its default calls, its own or its domain's, so that function's volatility at the step is not the catalog's", fixAddedColumn)
	}
	for _, call := range column.DefaultCalls {
		switch f := g.functions[call]; {
		case !f.Found:
			return refuse("its default calls "+call+", which pg_proc does not hold, so the guard counts it as volatile and the column as rewriting the table", fixAddedColumn)
		case f.Volatile:
			return refuse("its default calls "+call+", of which pg_proc holds a volatile overload, so it rewrites the table", fixAddedColumn)
		}
	}
	switch {
	case !facts.Found && !g.createdTypes[typ]:
		return refuse("its type "+typ+" is one pg_type does not hold and no earlier statement of the run creates as an enum, composite or range type, so the guard cannot tell it from a constrained domain", fixAddedColumn)
	case array:
		return nil
	case facts.Constrained:
		return refuse("its type "+typ+" is a domain whose chain holds a constraint, so it rewrites the table", fixAddedColumn)
	case facts.VolatileDefault:
		return refuse("its type "+typ+" is a domain whose default calls a volatile function, so it rewrites the table", fixAddedColumn)
	}
	return nil
}

// alterColumnTypeRefusal is AlterColumnType's condition on a large table: nil only for a change
// with no using to another type written with no modifier, every pg_type row of whose name is
// pg_catalog's, to which the column's type casts binary-coercibly, of the column's collation, of
// a column no index of the table, of a partition or of an inheritance child names, where no
// earlier statement of the run touched the table, its partitions or children, the column or the
// target type.
func (g *runGuard) alterColumnTypeRefusal(m pgmigrate.Migration, s pgmigrate.AlterColumnType, function *pgmigrate.RelationName, ref tableRef) *LargeTableRefusal {
	refuse := func(why string) *LargeTableRefusal { return g.refusal(m, s, function, ref, why, fixNewColumn) }
	if ref.rel == nil {
		return g.refusal(m, s, function, ref, unjudgedWhy(ref, ""), fixFor(s, ref))
	}
	for _, rel := range append([]*runRelation{ref.rel}, ref.rel.children...) {
		switch {
		case g.touched(pgmigrate.TouchRelation, rel, ""):
			return refuse("an earlier statement of the run created, dropped or renamed the table or one of its partitions or inheritance children, so the catalog's facts the guard read before the run are stale")
		case g.touched(pgmigrate.TouchColumn, rel, s.Column):
			return refuse("an earlier statement of the run changed, dropped or renamed a column of its name")
		case g.touched(pgmigrate.TouchIndexes, rel, ""):
			return refuse("an earlier statement of the run built, dropped or renamed an index of the table, of a partition or of an inheritance child, or one the guard cannot place")
		case g.touched(pgmigrate.TouchPartitions, rel, ""):
			return refuse("an earlier statement of the run attached a partition to the table")
		}
	}
	target, _ := typeName(s.Type)
	if name, ok := g.touchedName(pgmigrate.TouchType, target); ok {
		return refuse("an earlier statement of the run created, altered, dropped or renamed " + name + ", a type of the target's name")
	}
	if s.Using {
		return refuse("its using clause rewrites the table")
	}
	if target != s.Type || target == "bpchar" || target == "bit" {
		return refuse("its target is written with a modifier, or is one the grammar reads with one (bpchar(1), bit(1)), so PostgreSQL coerces each value")
	}
	column, ok := g.columns[columnKey{keyOf(s.Table), s.Column, target}]
	collation := cmp.Or(s.Collate, column.TargetCollation)
	switch {
	case !ok || !column.Found:
		return refuse("the catalog holds no column " + s.Column + " of the table")
	case collation != column.Collation:
		return refuse("its collation " + collation + " is not the column's " + column.Collation + ", so PostgreSQL rebuilds each index of the column")
	case column.Type == target:
		return refuse("the column is of the target type already, so the change is one of its modifier, which coerces each value")
	case !column.TargetBuiltIn:
		return refuse("a type of the target's name " + target + " stands outside pg_catalog, so the guard cannot tell which the step resolves")
	case !column.BinaryCast:
		return refuse("the column's type " + column.Type + " casts to " + target + " through a function or its text, not binary-coercibly, so PostgreSQL rewrites the table")
	case column.Indexed:
		return refuse("an index of the table, of a partition or of an inheritance child names the column, so PostgreSQL rebuilds it")
	}
	return nil
}

// attachRefusal is AttachPartition's condition on a partition above the bound: nil only where the
// partition holds, for each index of the parent (parentIndexes), a different valid index of its
// definition that is not attached already and, where the parent's index backs a constraint, backs
// one of the same kind, so PostgreSQL attaches each and builds none, and where no earlier statement
// of the run changed the partition (changed) but by a rename of it or of one of its indexes, which
// changes no definition, or by a constraint subcommand that keeps every index, which at most adds a
// constraint to an index the catalog read as backing none, so the catalog's facts can only make the
// guard refuse more, since PostgreSQL asks a partition's index for a constraint only where the
// parent's index backs one.
func (g *runGuard) attachRefusal(m pgmigrate.Migration, s pgmigrate.AttachPartition, function *pgmigrate.RelationName, ref tableRef) *LargeTableRefusal {
	refuse := func(why string) *LargeTableRefusal { return g.refusal(m, s, function, ref, why, fixAttach) }
	if ref.rel == nil {
		return g.refusal(m, s, function, ref, unjudgedWhy(ref, ""), fixFor(s, ref))
	}
	partition := ref.rel
	parent := g.ref(s.Table).rel
	switch {
	case parent == nil:
		return refuse("the guard finds the parent " + keyOf(s.Table).String() + " neither in the catalog nor among the run's tables, so it cannot read its indexes")
	case g.changed(partition, true):
		return refuse("an earlier statement of the run changed the partition (a column, an index or a constraint of it) otherwise than by a rename of it or of one of its indexes or a constraint subcommand that keeps every index, or changed an index or a constraint the guard cannot place")
	}
	indexes, why := g.parentIndexes(parent)
	if why != "" {
		return refuse(why)
	}
	for i, index := range indexes {
		for _, other := range indexes[i+1:] {
			if other.definition == index.definition {
				return refuse("the parent's indexes " + index.name + " and " + other.name + " have one definition, so the guard cannot tell which a partition's index attaches to")
			}
		}
	}
	used := map[string]bool{}
	for _, index := range indexes {
		match := slices.IndexFunc(partition.indexes, func(candidate catalogIndex) bool {
			return !used[candidate.Name] && candidate.Valid && !candidate.Attached && index.heldBy(candidate) &&
				(index.constraint == "" || candidate.Constraint == index.constraint)
		})
		if match < 0 {
			return refuse("the partition holds no valid index of the definition of the parent's " + index.name + " that is not attached already and backs a constraint of the kind it backs, so PostgreSQL would build one")
		}
		used[partition.indexes[match].Name] = true
	}
	return nil
}

// parentIndex is an index of an attach's parent as the guard compares it with the partition's: its
// name, for a refusal, the kind of constraint it backs (pg_constraint.contype), empty for none, its
// definition as two indexes of one definition share it, and whether a partition's index is of it.
type parentIndex struct {
	name, constraint, definition string
	heldBy                       func(catalogIndex) bool
}

// parentIndexes is each index of parent, or why the guard cannot read them. A parent the catalog
// holds gives the catalog's, where no earlier statement of the run created, dropped or renamed it,
// built, dropped or renamed an index of it or attached a partition to it. A partitioned parent the
// run creates gives those the run gives it (runRelation.definitions), where the guard read each and
// no earlier statement changed the parent but by its creation, a build the guard read or a rename of
// it or of one of its indexes.
func (g *runGuard) parentIndexes(parent *runRelation) ([]parentIndex, string) {
	var indexes []parentIndex
	if parent.created {
		switch {
		case parent.unread != "":
			return nil, "the guard cannot read an index the run gives the parent: " + parent.unread
		case g.changed(parent, false):
			return nil, "an earlier statement of the run changed the parent, which it creates, otherwise than by a build whose definition the guard reads or a rename of it or of one of its indexes, or changed an index or a constraint the guard cannot place"
		}
		for _, index := range parent.definitions {
			definition := index.definition
			indexes = append(indexes, parentIndex{name: index.String(), constraint: definition.constraint, definition: definition.key(),
				heldBy: func(candidate catalogIndex) bool { return definition.heldBy(candidate.Definition) }})
		}
		return indexes, ""
	}
	switch {
	case g.touched(pgmigrate.TouchRelation, parent, ""):
		return nil, "an earlier statement of the run created, dropped or renamed the parent"
	case g.touched(pgmigrate.TouchIndexes, parent, "") || g.touched(pgmigrate.TouchPartitions, parent, "") || parent.indexesBuilt:
		return nil, "an earlier statement of the run built, dropped or renamed an index of the parent, which the partition lacks, or attached a partition to it"
	}
	for _, index := range parent.indexes {
		indexes = append(indexes, parentIndex{name: index.Name, constraint: index.Constraint, definition: index.Definition,
			heldBy: func(candidate catalogIndex) bool { return candidate.Definition == index.Definition }})
	}
	return indexes, ""
}

// touchesOf is what st touches, placed on the run's map as it stands before st (pgmigrate.Touches):
// a RenameRelation is re-typed by what it renames, a table's staying a touch of the table, an
// index's becoming a touch of its table's indexes, another relation's giving none, and one the
// guard cannot resolve giving a touch of indexes it cannot place; a touch of indexes by an index's
// name is placed on that index's table, or nowhere it cannot place. A TableStatement's touch of a
// constraint keeps every index (runTouch.keepsIndexes).
func (g *runGuard) touchesOf(st pgmigrate.Statement) []runTouch {
	if s, ok := st.(pgmigrate.RenameRelation); ok {
		rel := g.ref(s.Relation).rel
		switch {
		case rel == nil:
			return []runTouch{{kind: pgmigrate.TouchIndexes, any: true}}
		case rel.isTable():
			return []runTouch{{kind: pgmigrate.TouchRelation, rel: rel}}
		case rel.isIndex() && rel.table == nil:
			return []runTouch{{kind: pgmigrate.TouchIndexes, any: true}}
		case rel.isIndex():
			return []runTouch{{kind: pgmigrate.TouchIndexes, rel: rel.table}}
		}
		return nil
	}
	_, constraintSubcommand := st.(pgmigrate.TableStatement)
	var touches []runTouch
	for _, t := range pgmigrate.Touches(st) {
		touch := runTouch{kind: t.Kind, object: t.Object, any: t.Any, keepsIndexes: constraintSubcommand && t.Kind == pgmigrate.TouchConstraint}
		switch {
		case t.Kind == pgmigrate.TouchType || t.Kind == pgmigrate.TouchFunction:
			touch.last = t.Relation.Name
		case t.Kind == pgmigrate.TouchIndexes && t.Index != (pgmigrate.RelationName{}):
			if index := g.ref(t.Index).rel; index != nil && index.isIndex() && index.table != nil {
				touch.rel = index.table
			} else {
				touch.any = true
			}
		default:
			touch.rel = g.ref(t.Relation).rel
		}
		touches = append(touches, touch)
	}
	return touches
}

// apply moves the run's map past st and keeps its touches: a table st creates joins the map, but
// for an if not exists over any relation the map holds, which changes nothing; a drop of a
// relation leaves it; a rename moves the relation with its identity; a build joins the map as an
// index of its table, which counts as holding an index the run builds, as an index constraint or a
// column's inline unique or primary key makes it; an attach adds the partition's size and tree to
// its parent's; a type the run creates is noted. A partitioned table st creates, and a build on
// one, gives it the indexes the guard reads from text (runRelation.definitions): st's piece where st
// is the whole of it, else empty, as for a statement of a body. The touches of a table's creation,
// of a rename and of a build on a partitioned table the run creates are tracked.
func (g *runGuard) apply(st pgmigrate.Statement, text string) {
	touches := g.touchesOf(st)
	switch s := st.(type) {
	case pgmigrate.CreateTable:
		key := keyOf(s.Table)
		if _, exists := g.names[key]; s.Table.Known() && !(s.IfNotExists && exists) {
			kind := "r"
			if s.Partitioned {
				kind = "p"
			}
			rel := &runRelation{name: key, kind: kind, created: true}
			g.names[key] = rel
			touches = []runTouch{{kind: pgmigrate.TouchRelation, rel: rel, tracked: true}}
			if s.Partitioned {
				g.defineCreated(rel, s.Table, text)
			}
		}
	case pgmigrate.NoTable:
		switch s.DropKind {
		case pgmigrate.DropTable, pgmigrate.DropView, pgmigrate.DropMaterializedView, pgmigrate.DropForeignTable, pgmigrate.DropSequence:
			for _, dropped := range s.Dropped {
				delete(g.names, keyOf(dropped))
			}
		}
	case pgmigrate.RenameRelation:
		if rel := g.ref(s.Relation).rel; rel != nil && s.To.Known() {
			delete(g.names, rel.name)
			rel.name = keyOf(s.To)
			g.names[rel.name] = rel
		}
		for i := range touches {
			touches[i].tracked = touches[i].rel != nil && !touches[i].any
		}
	case pgmigrate.IndexBuildStatement:
		table := g.ref(s.Table).rel
		if table != nil {
			table.indexesBuilt = true
		}
		var index *runRelation
		if s.Index.Known() {
			key := relKey{s.Table.Schema, s.Index.Name}
			index = &runRelation{name: key, kind: "i", created: true, table: table}
			g.names[key] = index
		}
		if table != nil && table.created && table.partitioned() {
			definition, why := buildDefinition(text, s)
			switch {
			case why == "":
				table.definitions = append(table.definitions, runIndex{rel: index, definition: definition})
			case table.unread == "":
				table.unread = why
			}
			for i := range touches {
				touches[i].tracked = touches[i].rel == table && !touches[i].any
			}
		}
	case pgmigrate.AddIndexConstraint:
		if table := g.ref(s.Table).rel; table != nil {
			table.indexesBuilt = true
		}
	case pgmigrate.AddColumn:
		if table := g.ref(s.Table).rel; table != nil && (s.Column.Unique || s.Column.PrimaryKey) {
			table.indexesBuilt = true
		}
	case pgmigrate.IndexDropStatement:
		for _, index := range s.Indexes {
			if index.Known() {
				delete(g.names, keyOf(index))
			}
		}
	case pgmigrate.AttachPartition:
		if parent, partition := g.ref(s.Table).rel, g.ref(s.Partition).rel; parent != nil && partition != nil {
			parent.bytes += partition.bytes
			parent.children = append(append(parent.children, partition), partition.children...)
		}
	case pgmigrate.CreateType:
		g.createdTypes[s.Type.Name] = true
	}
	g.touches = append(g.touches, touches...)
}

// touched reports whether an earlier statement of the run gave a touch of kind on rel, for
// TouchColumn of column, or one whose name it could not read or place, which matches every
// relation.
func (g *runGuard) touched(kind pgmigrate.TouchKind, rel *runRelation, column string) bool {
	for _, t := range slices.Concat(g.touches, g.provisional) {
		if t.kind == kind && (t.any || rel != nil && t.rel == rel && (kind != pgmigrate.TouchColumn || t.object == column)) {
			return true
		}
	}
	return false
}

// changed reports whether an earlier statement of the run gave a touch of rel, or of a relation's
// part whose name it could not read or place, that the run's map does not track (runTouch.tracked)
// and, for partition, the partition of an attach, that is no constraint subcommand keeping every
// index (runTouch.keepsIndexes).
func (g *runGuard) changed(rel *runRelation, partition bool) bool {
	for _, t := range slices.Concat(g.touches, g.provisional) {
		if !t.tracked && !(partition && t.keepsIndexes) &&
			(t.rel == rel || t.any && t.kind != pgmigrate.TouchType && t.kind != pgmigrate.TouchFunction) {
			return true
		}
	}
	return false
}

// defineCreated gives table, a partitioned table the run creates under the name written, the index
// of each primary-key and unique constraint its create table, of text, writes (tableIndexes), each
// in the map under the name its constraint writes, or else under the one PostgreSQL gives it where
// the map holds no relation of that name, which would make PostgreSQL choose another.
func (g *runGuard) defineCreated(table *runRelation, written pgmigrate.RelationName, text string) {
	indexes, why := tableIndexes(text, written)
	table.unread = why
	for _, index := range indexes {
		key := relKey{table.name.schema, cmp.Or(index.name, implicitIndexName(table.name.name, index.definition))}
		var rel *runRelation
		if _, taken := g.names[key]; key.name != "" && (index.name != "" || !taken) {
			rel = &runRelation{name: key, kind: "i", created: true, table: table}
			g.names[key] = rel
		}
		table.definitions = append(table.definitions, runIndex{rel: rel, definition: index.definition})
	}
}

// touchedName is the name of a touch of kind, a type's or a function's, that an earlier statement
// of the run gave of one of names, matched by last name, or of a name a placeholder left open,
// which matches every name; false where none did.
func (g *runGuard) touchedName(kind pgmigrate.TouchKind, names ...string) (string, bool) {
	for _, t := range slices.Concat(g.touches, g.provisional) {
		switch {
		case t.kind != kind:
		case t.any:
			return "a name an execute template's placeholder stands for", true
		case slices.Contains(names, t.last):
			return t.last, true
		}
	}
	return "", false
}

// indexDefinition is an index the run gives a partitioned table it creates, as the guard reads it
// from the statement that defines it (tableIndexes, buildDefinition): a btree index of columns alone,
// unique or not, and the kind of constraint it backs (pg_constraint.contype, p or u), empty for none.
type indexDefinition struct {
	unique     bool
	constraint string
	columns    []string
}

// String names the definition as a refusal does.
func (d indexDefinition) String() string {
	kind := "index"
	switch {
	case d.constraint == "p":
		kind = "primary key"
	case d.constraint == "u":
		kind = "unique constraint"
	case d.unique:
		kind = "unique index"
	}
	return kind + " (" + strings.Join(d.columns, ", ") + ")"
}

// key is the definition as two indexes of it share it, whatever constraint each backs.
func (d indexDefinition) key() string {
	return fmt.Sprintf("%t %q", d.unique, d.columns)
}

// heldBy says whether written, a catalog definition (catalogIndex.Definition), is d's: a btree index
// of d's columns alone, in d's order, unique where d is (plainDefinition).
func (d indexDefinition) heldBy(written string) bool {
	other, ok := plainDefinition(written)
	return ok && other.unique == d.unique && slices.Equal(other.columns, d.columns)
}

// runIndex is an index the run gives a partitioned table it creates: its relation in the run's map,
// which follows its renames, nil where the guard cannot tell the name PostgreSQL gives it, and its
// definition.
type runIndex struct {
	rel        *runRelation
	definition indexDefinition
}

// String names the index as a refusal does: by its name in the run's map, or else by its definition.
func (i runIndex) String() string {
	if i.rel != nil {
		return i.rel.name.String()
	}
	return "unnamed " + i.definition.String()
}

// writtenIndex is an index a create table gives the table it creates: the name its constraint
// writes, empty for none, and its definition.
type writtenIndex struct {
	name       string
	definition indexDefinition
}

// implicitIndexName is the name PostgreSQL gives the index of d, an unnamed primary-key or unique
// constraint of table (ChooseIndexName): table_pkey, or table, d's columns and key joined by _; empty
// where that name passes the 63 bytes PostgreSQL keeps of a name, since it would cut it.
func implicitIndexName(table string, d indexDefinition) string {
	name := table + "_pkey"
	if d.constraint == "u" {
		name = table + "_" + strings.Join(d.columns, "_") + "_key"
	}
	if len(name) > 63 {
		return ""
	}
	return name
}

// Why the guard cannot read an index the run gives a partitioned table it creates
// (runRelation.unread), where more than one reading gives it.
const (
	unreadBody    = "the run creates it or builds an index of it inside a do block, a function body or an execute, whose statement the guard does not read for an index's definition"
	unreadForm    = "the statement that defines one has a form the guard does not read for an index's definition"
	unreadKey     = "the key of one is not columns alone: it holds an expression, or a column with an operator class, a collation, a sort order or a nulls order"
	unreadOptions = "an index option comes with one of its constraints (include, nulls distinct or not distinct, with, using index tablespace, deferrable or initially)"
)

// tableIndexes reads text, the statement of a create table of table (apply), for the index of each
// primary-key and unique constraint it gives the table, table-level and column-level, the primary
// key first and then each unique constraint as written, the order in which PostgreSQL builds and
// names them; why says why it cannot read them where it cannot.
func tableIndexes(text string, table pgmigrate.RelationName) (indexes []writtenIndex, why string) {
	t, why := statementTokens(text)
	if why != "" {
		return nil, why
	}
	i := 1
	if t.word(i, "global") || t.word(i, "local") {
		i++
	}
	if t.word(i, "temp") || t.word(i, "temporary") || t.word(i, "unlogged") {
		i++
	}
	if !t.word(i, "table") {
		return nil, unreadForm
	}
	if i++; t.word(i, "if") && t.word(i+1, "not") && t.word(i+2, "exists") {
		i += 3
	}
	name, i, ok := t.relation(i)
	switch {
	case !ok || name != table:
		return nil, unreadForm
	case t.word(i, "as"):
		return nil, ""
	case !t.mark(i, "("):
		return nil, "its create table makes a typed table or a partition, whose indexes it does not write"
	}
	end := t.closing(i)
	if end == len(t) {
		return nil, unreadForm
	}
	var primary, unique []writtenIndex
	for _, element := range t.items(i+1, end) {
		written, why := element.elementIndexes()
		if why != "" {
			return nil, why
		}
		for _, index := range written {
			if index.definition.constraint == "p" {
				primary = append(primary, index)
			} else {
				unique = append(unique, index)
			}
		}
	}
	return append(primary, unique...), ""
}

// elementIndexes reads t, one element of a create table's list, for the index of each primary-key
// and unique constraint it writes: a table constraint's, or a column's own.
func (t defTokens) elementIndexes() ([]writtenIndex, string) {
	if len(t) == 0 {
		return nil, ""
	}
	i, name := 0, ""
	if t.word(0, "constraint") {
		constraint, ok := t.name(1)
		if !ok {
			return nil, unreadForm
		}
		i, name = 2, constraint
	}
	var definition indexDefinition
	switch {
	case t.word(i, "primary") && t.word(i+1, "key"):
		definition, i = indexDefinition{unique: true, constraint: "p"}, i+2
	case t.word(i, "unique"):
		definition, i = indexDefinition{unique: true, constraint: "u"}, i+1
	case t.word(i, "like"):
		return nil, "its create table holds a like clause, which can copy another table's indexes"
	case t.word(i, "exclude"):
		return nil, "its create table holds an element that begins with exclude, an exclusion constraint's word"
	case t.word(i, "check") || t.word(i, "foreign") || t.word(i, "not"):
		return nil, ""
	case i > 0:
		return nil, unreadForm
	default:
		column, ok := t.name(0)
		if !ok {
			return nil, unreadForm
		}
		return t.columnIndexes(column)
	}
	if t.word(i, "nulls") {
		return nil, unreadOptions
	}
	columns, next, ok := t.columns(i)
	switch {
	case !ok:
		return nil, unreadKey
	case next != len(t):
		return nil, unreadOptions
	}
	definition.columns = columns
	return []writtenIndex{{name, definition}}, ""
}

// columnConstraintWords are the words that begin a column's constraint, so end the one before it.
var columnConstraintWords = map[string]bool{"constraint": true, "not": true, "null": true, "unique": true, "primary": true,
	"check": true, "default": true, "generated": true, "references": true, "collate": true}

// columnIndexes reads t, the definition of the column named column, for the index of its own
// primary key and unique, each of that column alone. PostgreSQL reserves primary and unique, so
// neither stands outside parentheses in a type or a default.
func (t defTokens) columnIndexes(column string) ([]writtenIndex, string) {
	var written []writtenIndex
	deferral, depth := false, 0
	for k := 1; k < len(t); k++ {
		constraint, next := "", k+1
		switch {
		case t.mark(k, "(") || t.mark(k, "["):
			depth++
			continue
		case t.mark(k, ")") || t.mark(k, "]"):
			depth--
			continue
		case depth > 0:
			continue
		case t.word(k, "deferrable") || t.word(k, "initially"):
			deferral = true
			continue
		case t.word(k, "primary") && t.word(k+1, "key"):
			constraint, next = "p", k+2
		case t.word(k, "unique"):
			constraint = "u"
		default:
			continue
		}
		if next < len(t) && !(t[next].Kind == pgmigrate.TokenWord && columnConstraintWords[t[next].Value]) {
			return nil, unreadOptions
		}
		name := ""
		if t.word(k-2, "constraint") {
			name, _ = t.name(k - 1)
		}
		written = append(written, writtenIndex{name, indexDefinition{unique: true, constraint: constraint, columns: []string{column}}})
	}
	if deferral && len(written) > 0 {
		return nil, unreadOptions
	}
	return written, ""
}

// buildDefinition reads text, the statement of s, a build on a partitioned table the run creates
// (apply), for the definition of the index it builds; why says why it cannot read it where it
// cannot.
func buildDefinition(text string, s pgmigrate.IndexBuildStatement) (indexDefinition, string) {
	t, why := statementTokens(text)
	if why != "" {
		return indexDefinition{}, why
	}
	i := 1
	unique := t.word(i, "unique")
	if unique {
		i++
	}
	if !t.word(i, "index") {
		return indexDefinition{}, unreadForm
	}
	if i++; t.word(i, "concurrently") {
		i++
	}
	if t.word(i, "if") && t.word(i+1, "not") && t.word(i+2, "exists") {
		i += 3
	}
	if _, named := t.name(i); named && !t.word(i, "on") {
		i++
	}
	if !t.word(i, "on") {
		return indexDefinition{}, unreadForm
	}
	if i++; t.word(i, "only") {
		i++
	}
	table, i, ok := t.relation(i)
	if !ok || table != s.Table {
		return indexDefinition{}, unreadForm
	}
	if t.word(i, "using") {
		method, ok := t.name(i + 1)
		switch {
		case !ok:
			return indexDefinition{}, unreadForm
		case method != "btree":
			return indexDefinition{}, "a build on it uses the method " + method + ", and the guard compares btree indexes alone"
		}
		i += 2
	}
	columns, next, ok := t.columns(i)
	switch {
	case !ok:
		return indexDefinition{}, unreadKey
	case next != len(t):
		return indexDefinition{}, "a clause follows the key of a build on it (include, nulls, with, tablespace or where)"
	}
	return indexDefinition{unique: unique, columns: columns}, ""
}

// plainDefinition reads written, a catalog definition (catalogIndex.Definition), as an index the run
// gives a table: false for any but a btree index of columns alone with no clause after them.
// PostgreSQL writes an operator class, a collation, a sort order and a nulls order only where it is
// not the column's default, so a column written alone has the defaults a run's key reads.
func plainDefinition(written string) (indexDefinition, bool) {
	tokens, err := pgmigrate.SignificantTokens(written)
	t := defTokens(tokens)
	i := 1
	unique := t.word(i, "unique")
	if unique {
		i++
	}
	if err != nil || !t.word(0, "create") || !t.word(i, "index") || !t.word(i+1, "using") || !t.word(i+2, "btree") {
		return indexDefinition{}, false
	}
	columns, next, ok := t.columns(i + 3)
	return indexDefinition{unique: unique, columns: columns}, ok && next == len(t)
}

// statementTokens is text's tokens (pgmigrate.SignificantTokens) less the semicolons that end it,
// or why the guard cannot read an index's definition from them: PostgreSQL's lexer refuses text, or
// it does not begin with create, as a do block does and as the empty text of a statement in a body
// does.
func statementTokens(text string) (defTokens, string) {
	tokens, err := pgmigrate.SignificantTokens(text)
	if err != nil {
		return nil, "the statement that defines one does not lex: " + err.Error()
	}
	t := defTokens(tokens)
	for len(t) > 0 && t.mark(len(t)-1, ";") {
		t = t[:len(t)-1]
	}
	if !t.word(0, "create") {
		return nil, unreadBody
	}
	return t, ""
}

// defTokens is a statement's tokens as the guard reads an index's definition from them.
type defTokens []pgmigrate.Token

// word says whether t[i] is the word w, unquoted.
func (t defTokens) word(i int, w string) bool {
	return i >= 0 && i < len(t) && t[i].Kind == pgmigrate.TokenWord && t[i].Value == w
}

// mark says whether t[i] is the punctuation m.
func (t defTokens) mark(i int, m string) bool {
	return i >= 0 && i < len(t) && t[i].Kind == pgmigrate.TokenOther && t[i].Text == m
}

// name is t[i] as a name, a word or a quoted name, and whether it is one.
func (t defTokens) name(i int) (string, bool) {
	if i >= 0 && i < len(t) && (t[i].Kind == pgmigrate.TokenWord || t[i].Kind == pgmigrate.TokenQuotedIdentifier) {
		return t[i].Value, true
	}
	return "", false
}

// relation reads the qualified name at t[i] as the reader keeps one (pgmigrate.RelationName): its
// last two parts, a schema written public read as empty; next is the index past it.
func (t defTokens) relation(i int) (n pgmigrate.RelationName, next int, ok bool) {
	var parts []string
	for {
		part, ok := t.name(i)
		if !ok {
			return n, i, false
		}
		parts = append(parts, part)
		if i++; !t.mark(i, ".") {
			break
		}
		i++
	}
	if len(parts) > 3 {
		return n, i, false
	}
	n.Name = parts[len(parts)-1]
	if len(parts) > 1 && parts[len(parts)-2] != "public" {
		n.Schema = parts[len(parts)-2]
	}
	return n, i, true
}

// closing is the index of the ) or ] that closes the ( or [ at t[i], or len(t).
func (t defTokens) closing(i int) int {
	depth := 0
	for k := i; k < len(t); k++ {
		switch {
		case t.mark(k, "(") || t.mark(k, "["):
			depth++
		case t.mark(k, ")") || t.mark(k, "]"):
			if depth--; depth == 0 {
				return k
			}
		}
	}
	return len(t)
}

// items splits t[from:to] at each comma outside parentheses and brackets.
func (t defTokens) items(from, to int) []defTokens {
	var items []defTokens
	depth, start := 0, from
	for k := from; k < to; k++ {
		switch {
		case t.mark(k, "(") || t.mark(k, "["):
			depth++
		case t.mark(k, ")") || t.mark(k, "]"):
			depth--
		case depth == 0 && t.mark(k, ","):
			items = append(items, t[start:k])
			start = k + 1
		}
	}
	return append(items, t[start:to])
}

// columns reads the column names in the parentheses that open at t[i], each a name alone; next is
// the index past the closing one.
func (t defTokens) columns(i int) (columns []string, next int, ok bool) {
	end := t.closing(i)
	if !t.mark(i, "(") || end == len(t) {
		return nil, i, false
	}
	for _, item := range t.items(i+1, end) {
		column, ok := item.name(0)
		if !ok || len(item) != 1 {
			return nil, i, false
		}
		columns = append(columns, column)
	}
	return columns, end + 1, true
}
