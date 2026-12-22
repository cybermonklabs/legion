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
// leaves the database wholly on the earlier schema. Unless the store's list of landed texts
// (Store.admittedTexts, AdmittedAnySize outside a test) admits a migration as
// written, it refuses at any size each statement pgmigrate.AnySizeRefusal names, a call of a
// function whose body runs a statement other than a data statement, and an attach or a partition
// of that makes a partition tree deeper than one level: each can change a fact at a point the
// guard cannot place in the run's order, or hide which relation a later statement reaches, so CI
// and every test database meet it before the merge. On a table above the store's bound at the
// step, or one it cannot resolve, it is an allow-list (largeTableRule): a statement passes only
// where the reader consumed it whole and the allow-list admits its kind, under that entry's
// condition, so a form that rebuilds and that no list here names is refused by construction
// (store/README.md, "Migration guardrails"). It follows no row write: each statement it admitted
// only by its table's size at the step, the runner measures again right before it (guardPlan). The
// reader refuses every other schema, so the guard resolves a relation's name to public's relation,
// and a type's, a domain's or a function's name to public's or pg_catalog's, a function by every
// overload of its name.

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
	// atAnySize says the guard refuses the statement's form whatever its table's size, on CI's small
	// test databases too, and an alter table subcommand the reader does not classify fails the
	// store's classification test. No migration holding it merges, so its fix
	// goes in before the merge, and no superseded entry is its recovery.
	atAnySize bool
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
	if r.atAnySize {
		b.WriteString("; the fix, before the merge, since the guard refuses the form on every database, CI's test databases included: " + r.Fix)
		return b.String()
	}
	b.WriteString("; the fix: " + r.Fix)
	b.WriteString("; since the migration has merged already, a release carries the recovery: an entry of store.SupersededMigrations for its version, beside the later migration that carries its effect where one does, naming each object that may differ (store/README.md, \"Migration guardrails\")")
	return b.String()
}

// The fix a refusal names for each form (store/README.md, "Migration guardrails").
const (
	fixMarkedBuild           = "a marked build in a migration of its own, whose first line is `-- pgmigrate:non-transactional`, building the index with create index concurrently if not exists"
	fixUniqueBuild           = "a migration that drops the constraint if it exists, then a marked unique build (create unique index concurrently if not exists, in a migration of its own whose first line is `-- pgmigrate:non-transactional`) whose index holds the key, with no constraint"
	fixReindex               = "a marked build of the same definition under a new name, and the retirement of the old index (store.RetiredIndexes), which a release before lists as no longer owed where a marked build declares it"
	fixAttach                = "a marked build of each of the parent's indexes on the partition, in an earlier release, so that the attach finds a valid index of each definition and builds none; where the parent's index backs a constraint (a primary key or a unique constraint), that release also adds the constraint to the partition using index the marked build's index, so the attach finds the constraint too"
	fixKeyConstraint         = "no route builds a primary-key or exclusion constraint off the release path: the superseded entry names the constraint as a difference, and store/README.md, \"Rolling releases\", says how a person plans such a change"
	fixNewColumn             = "a new column, a backfill, writes to both columns, and a later drop of the old column (store/README.md, \"Rolling releases\"), after a release that lists as no longer owed each index of a marked build that names that column"
	fixAddedColumn           = "a nullable column with no volatile default, filled by a trigger and a batched backfill, as the landed search-column migrations do; a change of its type, of a domain of its type or of a function its default calls goes in an earlier release"
	fixPersonPlans           = "no migration runs it on a table above the bound: the superseded entry names what differs, and store/README.md, \"Rolling releases\", says how a person plans such a change"
	fixUnclassifiedAlter     = "the guard's classification (pgmigrate's statement reader) gains the subcommand first, with its test"
	fixUnclassified          = "pgmigrate's statement reader classifies the statement first, with its test; until then it is refused at any size"
	fixPartitioned           = "PostgreSQL builds no index of a partitioned table concurrently, so a background task of the store that builds the index on each partition, as api.RunMeaningVectorIndexBuild builds each partition's HNSW index; no task builds any other index of a partitioned table today, so such a task is new work"
	fixRename                = "define the function under its new name with create function, and drop the old one in a later migration, so every call names a body the guard and CI read"
	fixSchemaRename          = "no migration route renames a schema, since a call qualified by its new name would run a body neither the guard nor CI reads: a person plans such a change outside the migrations"
	fixDynamic               = "write the SQL an execute runs as format's literal template in the plain shape, which holds no quote of either kind, no backslash, no comment and no dollar quote, whose %I or %L stands only for a table's or an index's name and whose %s stands only for a variable the enclosing block declares with the keyword type smallint, integer, int or bigint, each standing between a space, (, , or . and a space, ), ,, . or the template's end, and which holds a data statement, and move every other statement to the top level of a migration; and write a string of a do body, a function body or an execute string that holds a backslash right before a ' as an E'…' literal with the backslash doubled, which reads alike whatever standard_conforming_strings says, so the guard can read it"
	fixPlaceholder           = "name the table or the index in the text rather than through the execute template's placeholder, so the guard can read its size"
	fixPlaceholderConstraint = "write the constraint out in the execute template's text, its kind and its columns (check, foreign key, unique, primary key or exclude), so the guard can read whether it builds an index: a placeholder never stands for a whole constraint"
	fixUnresolved            = "name a table of public that exists, or that an earlier statement of the run creates or renames to, so the guard can read its size"
	fixTypeAttribute         = "a new type, and a column of it by the new-column route (store/README.md, \"Rolling releases\")"
	fixInBody                = "move the statement out of the body or the execute to the top level of a migration, outside any do block, function or procedure, where the guard judges it in the run's order and where its own fix applies (a marked build for an index); a body and an execute run data statements alone: row writes, reads, truncate and lock, with PL/pgSQL's control and messages, and the statements that name no relation, such as create role"
	fixDoBody                = fixInBody + "; DDL a do body runs because it depends on the data or on the server, such as a bound counted from rows, takes instead an entry of store.AdmittedAnySize in its pull request, with its version, the checksum of its text and a reason, in a body written in a dollar quote, outside any block with an exception clause, where each such statement is written out or an execute with no using of a format template in the plain shape whose relation and object names are literal and whose format call passes only variables and literals"
	fixCalledBody            = "define the called function again, before the call, with a body of data statements alone (row writes, reads, truncate and lock, with PL/pgSQL's control and messages), and run its other statement at the top level of a migration, where the guard judges it in the run's order"
	fixPublicNames           = "make each relation, function, procedure, type, domain and schema the migration creates or changes an object of public, reached by names that need no search_path, leave search_path and standard_conforming_strings as they are, and define no function, procedure, type or domain under a pg_catalog function's or type's name"
	fixNestedPartition       = "make the partition of a partition a partition of the tree's root, so every partition tree is one level deep"
	fixReadWhole             = "write the statement in a form pgmigrate's statement reader consumes whole, or have the reader read this form whole first, with its test"
	fixCallUnread            = "call a function by a name written in the text, whose body is plpgsql or sql that the guard and CI read"
	fixLiteralBound          = "write the partition's bound as literals, minvalue, maxvalue or default, so PostgreSQL runs nothing in the statement between the guard's measure of the partition and the build of the parent's indexes on it"
	fixDomainCalls           = "check and default the domain with pg_catalog functions that run no query, and move what another function does to a statement of the migration, since PostgreSQL runs a domain's check and default wherever it converts a value to the domain, inside a statement and before its build"
)

// guardRun reads every pending migration of migrations that selected admits, those recorded and
// those of the superseded list left out, and refuses the run before it applies any where a
// statement of them is a form refused at any size, or would build or rebuild an index of a table
// above the store's bound at the step or rewrite one. Its plan is each statement it admitted only
// because its table was at or below the bound at the step, which the run measures again right
// before it (guardPlan). It reads the catalog on conn, whose session it pins under the run's
// Locking, a lock timeout tried again within the run's retry budget.
func (s *Store) guardRun(ctx context.Context, conn *pgx.Conn, run pgmigrate.Locking, migrations []pgmigrate.Migration, recorded map[int]bool, selected func(int) bool) (guardPlan, error) {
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
		return guardPlan{}, nil
	}
	if err := run.PinSession(ctx, conn); err != nil {
		return guardPlan{}, fmt.Errorf("pin the large-table guard's settings: %w", err)
	}
	name := pending[0].Name
	overloads, err := catalogOverloads(ctx, conn, run, name, recordedDefinitions(migrations, recorded))
	if err != nil {
		return guardPlan{}, err
	}
	reads := readPending(pending, overloads, s.admittedTexts())
	var statements []pgmigrate.Statement
	for _, read := range reads {
		for _, piece := range read.pieces {
			for _, placed := range piece.placed {
				statements = append(statements, placed.Statement)
			}
			for _, followed := range piece.followed {
				statements = append(statements, followed.Statement)
			}
		}
	}
	facts, err := readGuardFacts(ctx, conn, run, name, statements)
	if err != nil {
		return guardPlan{}, err
	}
	g := newRunGuard(s.LargeTableBytes(), facts)
	var refusals []error
	for _, read := range reads {
		refusals = append(refusals, g.judgeMigration(read)...)
	}
	if len(refusals) > 0 {
		return guardPlan{}, fmt.Errorf("migrations refused, none applied: %w", errors.Join(refusals...))
	}
	return g.plan, nil
}

// measureSQLState is the SQLSTATE a measure raises where its table is above the bound right before
// its statement (measureBlock, measureStatement): a class no PostgreSQL error uses.
const measureSQLState = "DG001"

// guardPlan is what the runner measures again as it applies a run (guardRun): by version, each
// statement the guard admitted only because its table was at or below the bound at the step. An
// earlier statement of the run, or of the statement's do body, may fill that table, through a
// view, a trigger, a join, a loop or a call, so the runner measures the table right before the
// statement, in its migration's transaction, and refuses the statement there where the table is
// above the bound by then (text, refusal); that migration applies nothing, and the run's earlier
// migrations stay applied.
type guardPlan struct {
	bound      int64
	migrations map[int]measuredMigration
}

// measuredMigration is a pending migration's top-level statements' texts
// (pgmigrate.StatementTexts) and the measures in them, in their order.
type measuredMigration struct {
	pieces   []string
	measures []measure
}

// measure is a table the runner measures right before a statement of piece: at -1, before the
// top-level statement; else at the byte offset at in the piece's text, inside its do body, right
// before the statement that runs a lifted statement (pgmigrate.Placed.At). It holds the table's
// name, as the statement reaches it, whether the statement reaches its inheritance tree
// (recurses), and the refusal of the statement where the table is above the bound by then, but for
// its size.
type measure struct {
	piece   int
	at      int
	table   string
	tree    bool
	refusal LargeTableRefusal
}

// guardPlanKey is the context key under which a run's guardPlan reaches applyMigrationOnce.
type guardPlanKey struct{}

// withGuardPlan is ctx carrying plan for the migrations the run applies.
func withGuardPlan(ctx context.Context, plan guardPlan) context.Context {
	return context.WithValue(ctx, guardPlanKey{}, plan)
}

// guardPlanOf is the plan ctx carries, or none, under which each migration runs its text as it
// stands.
func guardPlanOf(ctx context.Context) guardPlan {
	plan, _ := ctx.Value(guardPlanKey{}).(guardPlan)
	return plan
}

// text is m's text as the runner applies it in its transaction: where the plan measures a statement
// of m, m's top-level statements' texts in their order, with a do block that measures the table
// (measureBlock) right before each top-level statement the plan measures, and a PL/pgSQL statement
// that measures it (measureStatement) written into a do body right before each body statement the
// plan measures, all in the one text the runner applies, so the migration's set local and its other
// settings hold for each statement as in its own text; else m's text as it stands.
func (p guardPlan) text(m pgmigrate.Migration) string {
	planned, ok := p.migrations[m.Version]
	if !ok {
		return m.SQL
	}
	var b strings.Builder
	next := 0
	for i, piece := range planned.pieces {
		var inBody []int
		for ; next < len(planned.measures) && planned.measures[next].piece == i; next++ {
			if planned.measures[next].at < 0 {
				b.WriteString(measureBlock(next, planned.measures[next], p.bound))
			} else {
				inBody = append(inBody, next)
			}
		}
		slices.SortStableFunc(inBody, func(x, y int) int { return cmp.Compare(planned.measures[x].at, planned.measures[y].at) })
		from := 0
		for _, number := range inBody {
			at := planned.measures[number].at
			b.WriteString(piece[from:at])
			b.WriteString(measureStatement(number, planned.measures[number], p.bound))
			from = at
		}
		// The semicolon goes on a line of its own, so a line comment that ends a piece does not
		// hold it.
		b.WriteString(piece[from:] + "\n;\n")
	}
	return b.String()
}

// refusal is the refusal of the statement of m whose measure raised err, or nil where err is no
// measure's.
func (p guardPlan) refusal(m pgmigrate.Migration, err error) *LargeTableRefusal {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != measureSQLState {
		return nil
	}
	planned := p.migrations[m.Version]
	var number int
	var bytes int64
	if n, _ := fmt.Sscanf(pgErr.Message, "%d %d", &number, &bytes); n != 2 || number < 0 || number >= len(planned.measures) {
		return nil
	}
	refusal := planned.measures[number].refusal
	refusal.Bytes, refusal.Limit = bytes, p.bound
	return &refusal
}

// measureBlock is a do block that reads the size of m's table (measureSize) as it stands at that
// point of its migration's transaction, before a top-level statement, and raises measureSQLState
// with the measure's number and the size where it is above bound.
func measureBlock(number int, m measure, bound int64) string {
	return fmt.Sprintf(measureBlockTemplate, measureSize(m), bound, measureSQLState, number)
}

// measureBlockTemplate is measureBlock's text: the size, the bound, the SQLSTATE and the measure's
// number.
const measureBlockTemplate = `do $dispatch_measure$
declare
	bytes bigint := %[1]s;
begin
	if bytes > %[2]d then
		raise exception using errcode = '%[3]s', message = '%[4]d ' || bytes;
	end if;
end
$dispatch_measure$
;
`

// measureStatement is a PL/pgSQL statement that measures m's table as measureBlock does, which the
// runner writes into a do body right before the statement at m.at, at that statement's nesting, so
// a branch or a loop runs it each time it runs the statement. Its only quote is ' and it holds no
// $, so it reads alike inside any dollar quote.
func measureStatement(number int, m measure, bound int64) string {
	return fmt.Sprintf("if %[1]s > %[2]d then raise exception using errcode = '%[3]s', message = '%[4]d ' || %[1]s; end if;\n",
		measureSize(m), bound, measureSQLState, number)
}

// measureSize is the SQL expression of m's table's size: pg_total_relation_size of the table, or
// of the table that owns an index, summed over the partition tree for a partitioned table, and
// over the inheritance tree at any depth for a statement that reaches it. It names every object
// schema-qualified, so no search_path changes what it reads; it writes the relation's name with
// each $ as chr(36), so it holds no $; and each of its aliases bears the measure's prefix, so no
// variable of a PL/pgSQL body it stands in reads as one of its columns.
func measureSize(m measure) string {
	relation := strings.ReplaceAll(pgx.Identifier{"public", m.table}.Sanitize(), "'", "''")
	relation = "'" + strings.ReplaceAll(relation, "$", "' || pg_catalog.chr(36) || '") + "'"
	size := measureOwnSize
	if m.tree {
		size = measureTreeSize
	}
	return fmt.Sprintf(measureSizeTemplate, relation, size)
}

// measureSizeTemplate is measureSize's expression: the relation as a text the regclass is read
// from, and the size's query over its target and tree.
const measureSizeTemplate = `(with recursive dispatch_measure_target(oid) as (
			select coalesce((select dispatch_measure_i.indrelid from pg_catalog.pg_index dispatch_measure_i
				where dispatch_measure_i.indexrelid = dispatch_measure_r.oid), dispatch_measure_r.oid)
			from (select pg_catalog.to_regclass(%[1]s)::pg_catalog.oid as oid) dispatch_measure_r
			where dispatch_measure_r.oid is not null
		), dispatch_measure_tree(oid) as (
			select dispatch_measure_t.oid from dispatch_measure_target dispatch_measure_t
			union
			select dispatch_measure_h.inhrelid from dispatch_measure_tree
				join pg_catalog.pg_inherits dispatch_measure_h on dispatch_measure_h.inhparent = dispatch_measure_tree.oid
		)
		%[2]s)`

// measureOwnSize and measureTreeSize are measureSizeTemplate's size: the table's own, its
// partitions' for a partitioned table, and its inheritance tree's.
const (
	measureOwnSize = `select coalesce(pg_catalog.sum(case dispatch_measure_c.relkind
				when 'p' then (select pg_catalog.sum(pg_catalog.pg_total_relation_size(dispatch_measure_p.relid))
					from pg_catalog.pg_partition_tree(dispatch_measure_c.oid) dispatch_measure_p)
				else pg_catalog.pg_total_relation_size(dispatch_measure_c.oid) end), 0)
			from dispatch_measure_target dispatch_measure_t join pg_catalog.pg_class dispatch_measure_c on dispatch_measure_c.oid = dispatch_measure_t.oid`
	measureTreeSize = `select coalesce(pg_catalog.sum(pg_catalog.pg_total_relation_size(dispatch_measure_tree.oid)), 0) from dispatch_measure_tree`
)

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

// inPublic says whether n names an object of public: the reader reads a written public as empty.
func inPublic(n pgmigrate.RelationName) bool { return n.Known() && n.Schema == "" }

// written is n as a refusal names it: its placeholder, or its name with the schema it writes.
func written(n pgmigrate.RelationName) string {
	switch {
	case n.Placeholder != "":
		return n.Placeholder
	case n.Schema != "":
		return n.Schema + "." + n.Name
	}
	return n.Name
}

// recordedDefinitions is the name of each function or procedure of public a recorded migration of
// migrations defines, whose definitions the catalog holds: the set's text says which names are
// migrations', so no extension's function is followed. A text the reader refuses defines nothing,
// as PostgreSQL refuses it too.
func recordedDefinitions(migrations []pgmigrate.Migration, recorded map[int]bool) []string {
	seen := map[string]bool{}
	var names []string
	for _, migration := range migrations {
		if !recorded[migration.Version] {
			continue
		}
		statements, err := pgmigrate.ReadStatements(migration.SQL)
		if err != nil {
			continue
		}
		for _, statement := range statements {
			if f, ok := statement.(pgmigrate.CreateFunction); ok && inPublic(f.Name) && !seen[f.Name.Name] {
				seen[f.Name.Name] = true
				names = append(names, f.Name.Name)
			}
		}
	}
	return names
}

// catalogDefinitionsQuery is PostgreSQL's writing (pg_get_functiondef) of every overload of each
// function and procedure of public named in $1 that no extension owns: an aggregate has no
// definition to write, and prosrc is empty for a begin atomic body, which pg_get_functiondef
// writes out.
const catalogDefinitionsQuery = `select p.proname::text, p.oid::text, pg_get_functiondef(p.oid)
	from pg_proc p
	where p.prokind in ('f', 'p') and p.pronamespace = 'public'::regnamespace and p.proname = any($1::text[])
		and not exists (select from pg_depend d where d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')
	order by p.proname, p.oid`

// overloadKey is one overload of a function of public: its name and its arguments' types
// (CreateFunction.Args).
type overloadKey struct{ name, args string }

// overloads is each function of public the guard follows a call to, by overload: the catalog's
// definition of each function a recorded migration defines, replaced or joined, statement by
// statement of the run, by each pending migration's definitions.
type overloads struct {
	order []overloadKey
	defs  map[overloadKey]pgmigrate.CreateFunction
}

func (o *overloads) add(f pgmigrate.CreateFunction) {
	if !inPublic(f.Name) {
		return
	}
	key := overloadKey{f.Name.Name, f.Args}
	if _, ok := o.defs[key]; !ok {
		o.order = append(o.order, key)
	}
	o.defs[key] = f
}

// define is pgmigrate.FollowCalls' lookup: every overload of call's name in public. A call of
// another schema's function reaches no migration's, since the reader refuses a definition outside
// public at any size.
func (o *overloads) define(call pgmigrate.RelationName) []pgmigrate.CreateFunction {
	if !inPublic(call) {
		return nil
	}
	var found []pgmigrate.CreateFunction
	for _, key := range o.order {
		if key.name == call.Name {
			found = append(found, o.defs[key])
		}
	}
	return found
}

// catalogOverloads reads, in one statement, the catalog's definition of every overload of each of
// names into the overloads the guard follows. A definition the reader cannot read is followed as a
// body of a language it does not read, which it refuses wherever a migration of the run calls it.
func catalogOverloads(ctx context.Context, q pgmigrate.Querier, run pgmigrate.Locking, name string, names []string) (*overloads, error) {
	o := &overloads{defs: map[overloadKey]pgmigrate.CreateFunction{}}
	if len(names) == 0 {
		return o, nil
	}
	type definition struct{ name, oid, text string }
	var definitions []definition
	if err := guardRead(ctx, run, name, "the functions the recorded migrations define", func(ctx context.Context) error {
		definitions = nil
		rows, err := q.Query(ctx, catalogDefinitionsQuery, names)
		if err != nil {
			return err
		}
		var d definition
		_, err = pgx.ForEachRow(rows, []any{&d.name, &d.oid, &d.text}, func() error {
			definitions = append(definitions, d)
			return nil
		})
		return err
	}); err != nil {
		return nil, err
	}
	for _, d := range definitions {
		o.add(catalogFunction(d.name, d.oid, d.text))
	}
	return o, nil
}

// catalogFunction is the CreateFunction the reader reads from text, PostgreSQL's writing of the
// function name of public of oid; where it reads none, one of that name in a language it does not
// read, under an Args of its own, so a call of it is refused rather than passed.
func catalogFunction(name, oid, text string) pgmigrate.CreateFunction {
	if statements, err := pgmigrate.ReadStatements(text); err == nil {
		for _, statement := range statements {
			if f, ok := statement.(pgmigrate.CreateFunction); ok {
				return f
			}
		}
	}
	return pgmigrate.CreateFunction{Name: pgmigrate.RelationName{Name: name}, Args: "the catalog's oid " + oid, Language: "unread"}
}

// migrationRead is a pending migration as the guard reads it: whether the store's list admits it as
// a landed text, written as it is, or lists it as a new text, whose do bodies' DDL alone the entry
// lifts (pgmigrate.BodyDDL), and each piece of its text.
type migrationRead struct {
	migration pgmigrate.Migration
	admitted  bool
	listed    bool
	pieces    []pieceRead
}

// pieceRead is one piece of a migration's text, a top-level statement's text
// (pgmigrate.StatementTexts): the text, each statement it runs with its place, or why the reader
// cannot read it, and the statements of each body its calls reach (pgmigrate.FollowCalls), or why
// the guard cannot follow one.
type pieceRead struct {
	text       string
	placed     []pgmigrate.Placed
	err        error
	followed   []pgmigrate.FollowedStatement
	unfollowed error
}

// pieceText is a piece of a migration's text as the reader reads it alone: each statement it runs
// with its place and the names it calls, or why the reader cannot read it.
type pieceText struct {
	text   string
	placed []pgmigrate.Placed
	calls  []pgmigrate.RelationName
	err    error
}

// readPieces reads each top-level statement's text of each of pending (onProcessors), one at a
// time, so the text of each is at hand where the guard reads an index's definition from it
// (tableIndexes, buildDefinition) and where the runner measures a table right before it
// (guardPlan). On a cold migration this read of every migration's text is almost all of the
// guard's time.
func readPieces(pending []pgmigrate.Migration) [][]pieceText {
	texts := make([][]pieceText, len(pending))
	onProcessors(len(pending), func(i int) {
		pieces, err := pgmigrate.StatementTexts(pending[i].SQL)
		if err != nil {
			texts[i] = []pieceText{{text: pending[i].SQL, err: err}}
			return
		}
		for _, piece := range pieces {
			placed, calls, err := pgmigrate.ReadPlaced(piece)
			texts[i] = append(texts[i], pieceText{text: piece, placed: placed, calls: calls, err: err})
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

// readPending reads each pending migration (readPieces), with its entry of admitted, and, but for a
// landed text, follows each call of its pieces in order to the definitions of overloads, which each
// top-level definition of a piece joins for the pieces after it.
func readPending(pending []pgmigrate.Migration, overloads *overloads, admitted pgmigrate.AdmittedTexts) []migrationRead {
	var bodies pgmigrate.FunctionBodies
	reads := make([]migrationRead, len(pending))
	for i, pieces := range readPieces(pending) {
		entry, ok := admitted.Entry(pending[i])
		read := migrationRead{migration: pending[i], admitted: ok && entry.Landed, listed: ok && !entry.Landed}
		for _, piece := range pieces {
			p := pieceRead{text: piece.text, placed: piece.placed, err: piece.err}
			if piece.err == nil && !read.admitted {
				p.followed, p.unfollowed = bodies.FollowCalls(piece.calls, overloads.define)
			}
			read.pieces = append(read.pieces, p)
			for _, placed := range piece.placed {
				if f, ok := placed.Statement.(pgmigrate.CreateFunction); ok && !placed.InBody && !placed.Template {
					overloads.add(f)
				}
			}
		}
		reads[i] = read
	}
	return reads
}

// guardFactsQuery reads, in one statement, every size and catalog fact the guard judges with, for
// what $1 (factsRequest) names: each relation of public of those names, and the table of each
// index among them, with its kind, whether it is a partition, its size (pg_total_relation_size,
// summed over pg_partition_tree for a partitioned table; an index's is its table's, which the guard
// reads there), the size of its inheritance tree (the table and each inheritance child or partition
// at any depth), an index's table, the tables it is a partition or an inheritance child of, its
// partitions and inheritance children at any depth, and its indexes with each definition
// (pg_get_indexdef with its name, its table and the ONLY it writes for a partitioned index left
// out), validity, attachment and the kind of the constraint it backs; each column a type change
// names, of the table of public of that name, with its type, its collation, whether an index of its
// table, of a partition or of an inheritance child names it (pg_index.indkey, or a pg_depend row
// from the index to it for an expression or a predicate), and its target's facts: whether
// pg_catalog holds a type of that name and public none, whether pg_cast casts the column's type to
// pg_catalog's binary-coercibly, and its collation; each type name an added column has, with whether
// public or pg_catalog holds it, the domains of each chain of each of their types of that name and
// whether one holds a constraint, and the functions a default of a chain calls (the funcid and
// opfuncid of typdefaultbin, since PostgreSQL records no pg_depend row for a built-in function) and
// whether one is volatile or outside pg_catalog; and each function a default calls, with whether
// public or pg_catalog holds it, whether public does, and whether an overload of it there is
// volatile.
const guardFactsQuery = `with req as (select $1::jsonb as r),
wanted as (
	select c.oid
	from req
	cross join jsonb_array_elements_text(req.r->'relations') as q(name)
	join pg_class c on c.relname = q.name and c.relnamespace = 'public'::regnamespace
),
rels as (
	select oid from wanted
	union
	select i.indrelid from wanted w join pg_index i on i.indexrelid = w.oid
)
select jsonb_build_object(
	'relations', coalesce((select jsonb_agg(jsonb_build_object(
		'oid', c.oid::bigint,
		'name', c.relname::text,
		'kind', c.relkind::text,
		'partition', c.relispartition,
		'bytes', case c.relkind
			when 'p' then (select coalesce(sum(pg_total_relation_size(t.relid)), 0) from pg_partition_tree(c.oid) t)
			when 'r' then pg_total_relation_size(c.oid)
			when 'm' then pg_total_relation_size(c.oid)
			else 0 end,
		'tree_bytes', case when c.relkind in ('r', 'p') then (with recursive tree(oid) as (
				select c.oid
				union
				select h.inhrelid from tree join pg_inherits h on h.inhparent = tree.oid)
			select coalesce(sum(pg_total_relation_size(tree.oid)), 0) from tree) else 0 end,
		'table', (select i.indrelid::bigint from pg_index i where i.indexrelid = c.oid),
		'parents', (select coalesce(jsonb_agg(h.inhparent::bigint), '[]') from pg_inherits h where h.inhrelid = c.oid),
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
		from rels join pg_class c on c.oid = rels.oid), '[]'),
	'columns', coalesce((select jsonb_agg(jsonb_build_object(
		'oid', c.oid::bigint, 'column', q.col, 'target', q.target,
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
		'target_builtin', exists (select from pg_type t where t.typname = q.target and t.typnamespace = 'pg_catalog'::regnamespace)
			and not exists (select from pg_type t where t.typname = q.target and t.typnamespace = 'public'::regnamespace),
		'binary_cast', exists (select from pg_cast k join pg_type t on t.oid = k.casttarget
			where k.castsource = a.atttypid and t.typname = q.target and t.typnamespace = 'pg_catalog'::regnamespace and k.castmethod = 'b'),
		'target_collation', coalesce((select tc.collname::text from pg_type t
			join pg_collation tc on tc.oid = t.typcollation
			where t.typname = q.target and t.typnamespace = 'pg_catalog'::regnamespace), '')))
		from req
		cross join jsonb_to_recordset(req.r->'columns') as q(tbl text, col text, target text)
		join pg_class c on c.relname = q.tbl and c.relnamespace = 'public'::regnamespace
		left join pg_attribute a on a.attrelid = c.oid and a.attname = q.col and a.attnum > 0 and not a.attisdropped
		left join pg_type ct on ct.oid = a.atttypid
		left join pg_collation cc on cc.oid = a.attcollation), '[]'),
	'types', coalesce((select jsonb_agg(jsonb_build_object(
		'name', q.name,
		'found', exists (select from pg_type t where t.typname = q.name
			and t.typnamespace in ('pg_catalog'::regnamespace, 'public'::regnamespace)),
		'domains', dom.domains, 'constrained', dom.constrained,
		'default_calls', def.calls, 'volatile_default', def.volatile))
		from req
		cross join jsonb_array_elements_text(req.r->'types') as q(name)
		cross join lateral (with recursive chain(oid) as (
				select t.oid from pg_type t where t.typname = q.name and t.typtype = 'd'
					and t.typnamespace in ('pg_catalog'::regnamespace, 'public'::regnamespace)
				union
				select b.oid from chain join pg_type d on d.oid = chain.oid join pg_type b on b.oid = d.typbasetype
				where b.typtype = 'd')
			select coalesce(jsonb_agg(distinct d.typname::text), '[]') as domains,
				coalesce(bool_or(d.typnotnull or exists (select from pg_constraint k where k.contypid = d.oid)), false) as constrained
			from chain join pg_type d on d.oid = chain.oid) dom
		cross join lateral (with recursive chain(oid) as (
				select t.oid from pg_type t where t.typname = q.name and t.typtype = 'd'
					and t.typnamespace in ('pg_catalog'::regnamespace, 'public'::regnamespace)
				union
				select b.oid from chain join pg_type d on d.oid = chain.oid join pg_type b on b.oid = d.typbasetype
				where b.typtype = 'd')
			select coalesce(jsonb_agg(distinct p.proname::text), '[]') as calls,
				coalesce(bool_or(p.provolatile = 'v' or p.pronamespace <> 'pg_catalog'::regnamespace), false) as volatile
			from chain join pg_type d on d.oid = chain.oid
			cross join lateral regexp_matches(coalesce(d.typdefaultbin::text, ''), ':(funcid|opfuncid) ([0-9]+)', 'g') as m(match)
			join pg_proc p on p.oid = (m.match)[2]::oid) def), '[]'),
	'functions', coalesce((select jsonb_agg(jsonb_build_object(
		'name', q.name,
		'found', exists (select from pg_proc p where p.proname = q.name
			and p.pronamespace in ('pg_catalog'::regnamespace, 'public'::regnamespace)),
		'public', exists (select from pg_proc p where p.proname = q.name and p.pronamespace = 'public'::regnamespace),
		'volatile', exists (select from pg_proc p where p.proname = q.name and p.provolatile = 'v'
			and p.pronamespace in ('pg_catalog'::regnamespace, 'public'::regnamespace))))
		from req cross join jsonb_array_elements_text(req.r->'functions') as q(name)), '[]'))`

// factsRequest is what the guard asks guardFactsQuery about: the name of each relation of public
// the run's statements name, each column a type change names with its table's name and its target,
// each type an added column has and each function a default calls.
type factsRequest struct {
	Relations []string        `json:"relations"`
	Columns   []columnRequest `json:"columns"`
	Types     []string        `json:"types"`
	Functions []string        `json:"functions"`
}

type columnRequest struct {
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
	OID       int64          `json:"oid"`
	Name      string         `json:"name"`
	Kind      string         `json:"kind"`
	Partition bool           `json:"partition"`
	Bytes     int64          `json:"bytes"`
	TreeBytes int64          `json:"tree_bytes"`
	Table     int64          `json:"table"`
	Parents   []int64        `json:"parents"`
	Children  []int64        `json:"children"`
	Indexes   []catalogIndex `json:"indexes"`
}

type catalogIndex struct {
	Name       string `json:"name"`
	Definition string `json:"definition"`
	Valid      bool   `json:"valid"`
	Attached   bool   `json:"attached"`
	Constraint string `json:"constraint"`
}

// catalogColumn is a column's facts, for the table of pg_class.oid OID.
type catalogColumn struct {
	OID             int64  `json:"oid"`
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

// catalogType is what public and pg_catalog hold of a type name an added column has: whether a
// type bears it, and its domains' constraints and defaults.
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
	Public   bool   `json:"public"`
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

// namesOf is each relation name of public st names as a table, an index, a partition or a parent:
// the relations the catalog's facts are read for, and, for an admitted text's statement other than
// a data statement, those whose facts it leaves unknown.
func namesOf(st pgmigrate.Statement) []pgmigrate.RelationName {
	var names []pgmigrate.RelationName
	for _, touch := range pgmigrate.Touches(st) {
		switch {
		case touch.Kind == pgmigrate.TouchType || touch.Kind == pgmigrate.TouchFunction:
		case touch.Index != (pgmigrate.RelationName{}):
			names = append(names, touch.Index)
		default:
			names = append(names, touch.Relation)
		}
	}
	switch s := st.(type) {
	case pgmigrate.CreateTable:
		names = append(append(names, s.Table, s.PartitionOf), s.Inherits...)
	case pgmigrate.TableStatement:
		names = append(names, s.Table, s.Detached)
	case pgmigrate.Truncate:
		names = append(names, s.Table)
	case pgmigrate.NoTable:
		switch s.DropKind {
		case pgmigrate.DropTable, pgmigrate.DropView, pgmigrate.DropMaterializedView, pgmigrate.DropForeignTable, pgmigrate.DropSequence:
			names = append(names, s.Dropped...)
		}
	case pgmigrate.AttachPartition:
		names = append(names, s.Partition)
	case pgmigrate.IndexBuildStatement:
		names = append(names, s.Index)
	case pgmigrate.UnclassifiedAlter:
		names = append(names, s.Inherits)
	}
	return slices.DeleteFunc(names, func(n pgmigrate.RelationName) bool { return !inPublic(n) })
}

// readGuardFacts reads, in one statement under run (guardRead), every catalog fact the guard
// judges statements with.
func readGuardFacts(ctx context.Context, q pgmigrate.Querier, run pgmigrate.Locking, name string, statements []pgmigrate.Statement) (guardFacts, error) {
	request := factsRequest{Relations: []string{}, Columns: []columnRequest{}, Types: []string{}, Functions: []string{}}
	seen := map[any]bool{}
	for _, statement := range statements {
		names := namesOf(statement)
		if s, ok := statement.(pgmigrate.DML); ok {
			names = append(names, slices.DeleteFunc(slices.Clone(s.Reads), func(n pgmigrate.RelationName) bool { return !inPublic(n) })...)
		}
		for _, n := range names {
			if !seen["relation "+n.Name] {
				seen["relation "+n.Name] = true
				request.Relations = append(request.Relations, n.Name)
			}
		}
		switch s := statement.(type) {
		case pgmigrate.AddColumn:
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
			target, _ := typeName(s.Type)
			if c := (columnRequest{Table: s.Table.Name, Column: s.Column, Target: target}); inPublic(s.Table) && !seen[c] {
				seen[c] = true
				request.Columns = append(request.Columns, c)
			}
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

// runRelation is a relation of public in the run's map: one the catalog holds, moved by each rename
// of the run with its identity, or a table or an index the run creates.
type runRelation struct {
	name    string
	oid     int64  // pg_class.oid of a relation the catalog holds, 0 for one the run creates
	kind    string // pg_class.relkind; r, or p for partitioned, for a table the run creates, i for an index it builds
	created bool
	// partition says it is a partition of a partitioned table: the catalog's relispartition, or a
	// table the run attaches or creates as a partition.
	partition    bool
	bytes        int64          // its size at the step, a partitioned table's its partitions'; an index's is its table's (size)
	treeBytes    int64          // its inheritance tree's size at the step, the table's own and each child's at any depth
	table        *runRelation   // an index's table
	parents      []*runRelation // the tables the map holds that it is a partition or an inheritance child of
	children     []*runRelation // a table's partitions and inheritance children at any depth the map holds
	indexes      []catalogIndex
	indexesBuilt bool // an earlier statement of the run builds an index on it
	// definitions is, for a table the run creates, each index its create table and the run's
	// builds give it, and unread why the guard cannot read one, empty where it reads each (apply).
	definitions []runIndex
	unread      string
}

func (r *runRelation) isTable() bool     { return r.kind == "r" || r.kind == "p" }
func (r *runRelation) isIndex() bool     { return r.kind == "i" || r.kind == "I" }
func (r *runRelation) partitioned() bool { return r.kind == "p" }

// lineage is r and each table the map holds that r is a partition or an inheritance child of, at
// any depth.
func (r *runRelation) lineage() []*runRelation {
	lineage := []*runRelation{r}
	for i := 0; i < len(lineage); i++ {
		for _, parent := range lineage[i].parents {
			if !slices.Contains(lineage, parent) {
				lineage = append(lineage, parent)
			}
		}
	}
	return lineage
}

// runTouch is a pgmigrate.Touch as the guard places it: on the relation of the run's map it
// touches, or by the last name of a type or a function. any matches every object of its kind: a
// placeholder stood for the name, or the guard cannot place an index the touch names. tracked says
// the run's map follows what it changes (apply): the creation of a table, a rename, or a build on a
// table the run creates. keepsIndexes says it is a constraint subcommand that builds and drops no
// index (add check, add foreign key, validate constraint, rename constraint, add unique or primary
// key using index).
type runTouch struct {
	kind         pgmigrate.TouchKind
	rel          *runRelation
	object       string
	last         string
	any          bool
	tracked      bool
	keepsIndexes bool
}

// columnKey is a column a type change names, by its table's pg_class.oid, and the change's target.
type columnKey struct {
	table          int64
	column, target string
}

// runGuard is the guard's state as it reads the run in order: the bound, the catalog's facts, the
// map of the run's relations of public by name, the types the run creates, the touches of each
// statement it has followed, and the plan of the statements the runner measures again.
type runGuard struct {
	bound        int64
	names        map[string]*runRelation
	columns      map[columnKey]catalogColumn
	types        map[string]catalogType
	functions    map[string]catalogFunctionFacts
	createdTypes map[string]bool
	touches      []runTouch
	plan         guardPlan
}

// newRunGuard is the guard of a run under bound, its map started from facts.
func newRunGuard(bound int64, facts guardFacts) *runGuard {
	g := &runGuard{
		bound: bound, names: map[string]*runRelation{}, columns: map[columnKey]catalogColumn{},
		types: map[string]catalogType{}, functions: map[string]catalogFunctionFacts{}, createdTypes: map[string]bool{},
		plan: guardPlan{bound: bound, migrations: map[int]measuredMigration{}},
	}
	byOID := map[int64]*runRelation{}
	for _, r := range facts.Relations {
		rel := &runRelation{name: r.Name, oid: r.OID, kind: r.Kind, partition: r.Partition, bytes: r.Bytes, treeBytes: r.TreeBytes, indexes: r.Indexes}
		g.put(rel)
		byOID[r.OID] = rel
	}
	for _, r := range facts.Relations {
		rel := byOID[r.OID]
		rel.table = byOID[r.Table]
		for _, parent := range r.Parents {
			if p := byOID[parent]; p != nil {
				rel.parents = append(rel.parents, p)
			}
		}
		for _, child := range r.Children {
			if c := byOID[child]; c != nil {
				rel.children = append(rel.children, c)
			}
		}
	}
	for _, c := range facts.Columns {
		g.columns[columnKey{c.OID, c.Column, c.Target}] = c
	}
	for _, t := range facts.Types {
		g.types[t.Name] = t
	}
	for _, f := range facts.Functions {
		g.functions[f.Name] = f
	}
	return g
}

// put adds rel to the run's map under its name.
func (g *runGuard) put(rel *runRelation) {
	g.names[rel.name] = rel
}

// remove takes rel out of the run's map.
func (g *runGuard) remove(rel *runRelation) {
	if g.names[rel.name] == rel {
		delete(g.names, rel.name)
	}
}

// lookup is the relation of public n names in the run's map, nil where it names none, where a
// placeholder stands for it, or where it names another schema's.
func (g *runGuard) lookup(n pgmigrate.RelationName) *runRelation {
	if !inPublic(n) {
		return nil
	}
	return g.names[n.Name]
}

// judgeMigration judges each statement of read in run order and returns each refusal: a piece the
// reader cannot read, each statement pgmigrate.AnySizeRefusal names, each top-level statement the
// guard judges on its table (judge), a call it cannot follow and a call of a body that runs a
// statement other than a data statement. It follows each top-level statement it judged (apply),
// and plans a measure of each it admitted only by its table's size at the step (measured). A
// landed text the store's list admits it does not judge (admit). For a new text the list names it
// lifts only the refusal of a do body's DDL (pgmigrate.BodyDDL), which it judges as a top-level
// statement, measures inside the body right before the statement that runs it, so a loop or a
// branch measures it each time, and does not follow: a loop or a branch of the body decides
// whether and when it ran, so each fact it changes is unknown for the whole body and the rest of
// the run.
func (g *runGuard) judgeMigration(read migrationRead) []error {
	if read.admitted {
		g.admit(read)
		return nil
	}
	m := read.migration
	var refusals []error
	var measures []measure
	for i, piece := range read.pieces {
		if piece.err != nil {
			refusals = append(refusals, &LargeTableRefusal{Migration: m.Name, Statement: "a statement the guard's reader cannot read", Limit: g.bound, Fix: fixUnclassified, why: piece.err.Error(), atAnySize: true})
			continue
		}
		text := ""
		if len(piece.placed) == 1 {
			text = piece.text
		}
		function := ""
		var lifted []int
		for k, p := range piece.placed {
			if read.listed && pgmigrate.BodyDDL(p) && pgmigrate.AnySizeRefusal(p) != "" {
				lifted = append(lifted, k)
			}
		}
		for k, p := range piece.placed {
			if f, ok := p.Statement.(pgmigrate.CreateFunction); ok && !p.InBody && !p.Template {
				function = written(f.Name)
			}
			switch why := pgmigrate.AnySizeRefusal(p); {
			case why != "" && slices.Contains(lifted, k):
				before := len(g.touches)
				for _, other := range lifted {
					if other != k {
						g.touches = append(g.touches, g.unknownAfter(piece.placed[other].Statement)...)
					}
				}
				if refusal := g.judgePlaced(m, p); refusal != nil {
					refusals = append(refusals, refusal)
				} else if planned, ok := g.measured(m, p.Statement); ok {
					planned.piece, planned.at = i, p.At
					planned.refusal.Statement += ", in a do body"
					planned.refusal.why = measuredInBodyWhy
					measures = append(measures, planned)
				}
				g.touches = g.touches[:before]
			case why != "":
				refusals = append(refusals, g.anySizeRefusal(m, p, why, function))
			case p.InBody || p.Template:
			default:
				if refusal := g.judgePlaced(m, p); refusal != nil {
					refusals = append(refusals, refusal)
				} else if planned, ok := g.measured(m, p.Statement); ok {
					planned.piece = i
					measures = append(measures, planned)
				}
				g.apply(p.Statement, text)
			}
		}
		for _, k := range lifted {
			g.touches = append(g.touches, g.unknownAfter(piece.placed[k].Statement)...)
		}
		if piece.unfollowed != nil {
			refusals = append(refusals, &LargeTableRefusal{Migration: m.Name, Statement: "a call the guard cannot follow", Limit: g.bound, Fix: fixCallUnread, why: piece.unfollowed.Error(), atAnySize: true})
		}
		refusals = append(refusals, g.calledBodyRefusals(m, piece.followed)...)
	}
	if len(measures) > 0 {
		pieces := make([]string, len(read.pieces))
		for i, piece := range read.pieces {
			pieces[i] = piece.text
		}
		g.plan.migrations[m.Version] = measuredMigration{pieces: pieces, measures: measures}
	}
	return refusals
}

// What a refusal at a measure says the runner read: before a top-level statement, or inside a do
// body, where the body's own statements before it, a write, a truncate, a trigger, a cascade, a
// call in a condition, a declaration or a domain's check, may have filled the table.
const (
	measuredWhy       = "the runner measured the table right before the statement, in its migration's transaction, above the bound: an earlier statement of the run filled it; the migrations of the run before this one stay applied"
	measuredInBodyWhy = "the runner measured the table right before the statement, inside its do body, in its migration's transaction, above the bound: an earlier statement of the run or of the body filled it; the migrations of the run before this one stay applied"
)

// measured is the measure of st, a top-level statement of migration m that judge admitted, where it
// admitted it only because st's table was at or below the bound at the step: above the bound, the
// reader read st only in part or the allow-list refuses it. The runner measures that table right
// before st (guardPlan), since an earlier statement of the run may have filled it, through a view,
// a trigger, a join or a loop that no reading of the text counts.
func (g *runGuard) measured(m pgmigrate.Migration, st pgmigrate.Statement) (measure, bool) {
	ref, known := g.tableOf(st)
	if !known || ref == nil || ref.rel == nil {
		return measure{}, false
	}
	refusal := g.largeTableRule(m, st, *ref)
	if why := pgmigrate.ReadInPart(st); why != "" {
		refusal = g.refusal(m, st, *ref, "", fixReadWhole)
	}
	if refusal == nil {
		return measure{}, false
	}
	refusal.why = measuredWhy
	return measure{at: -1, table: ref.rel.name, tree: recurses(st), refusal: *refusal}, true
}

// judgePlaced is judge's decision on p, a top-level statement or a do body's DDL a new entry lifts,
// but where p calls a function outside pg_catalog whose arguments name no column
// (pgmigrate.Placed.FoldedCalls): PostgreSQL can run such a call once, while it plans the statement,
// before its build, and so fill the table after the runner's measure, so the guard judges p as on
// a table above the bound. An added column's default is judged by its volatility alone
// (addColumnRefusal), so its calls are left out.
func (g *runGuard) judgePlaced(m pgmigrate.Migration, p pgmigrate.Placed) *LargeTableRefusal {
	calls := p.FoldedCalls
	if s, ok := p.Statement.(pgmigrate.AddColumn); ok {
		calls = slices.DeleteFunc(slices.Clone(calls), func(call string) bool {
			return slices.Contains(s.Column.DefaultCalls, call[strings.LastIndexByte(call, '.')+1:])
		})
	}
	ref, known := g.tableOf(p.Statement)
	if len(calls) == 0 || !known || ref == nil {
		return g.judge(m, p.Statement)
	}
	refusal := g.largeTableRule(m, p.Statement, *ref)
	if refusal == nil {
		return g.judge(m, p.Statement)
	}
	refusal.why = "it calls " + calls[0] + ", a function outside pg_catalog whose arguments name no column, which PostgreSQL can run once while it plans the statement, before the build, so the guard judges it as on a table above the bound: " + refusal.why
	return refusal
}

// unknownAfter is st's touches, st a do body's DDL that a new text's entry lifts, and a change of
// each relation st names, so each fact st may change is unknown for the body's other statements
// and the rest of the run: a loop or a branch of the body decides whether and when st ran, so the
// run's map does not follow it.
func (g *runGuard) unknownAfter(st pgmigrate.Statement) []runTouch {
	touches := g.touchesOf(st)
	for _, name := range namesOf(st) {
		rel := g.lookup(name)
		if rel != nil && rel.isIndex() {
			rel = rel.table
		}
		if rel != nil {
			touches = append(touches, runTouch{kind: pgmigrate.TouchRelation, rel: rel})
		}
	}
	return touches
}

// anySizeRefusal is the refusal of p, a statement of migration m that pgmigrate.AnySizeRefusal
// refuses for why; function is the function or procedure whose body holds p where the piece
// defines one, else "".
func (g *runGuard) anySizeRefusal(m pgmigrate.Migration, p pgmigrate.Placed, why, function string) *LargeTableRefusal {
	r := &LargeTableRefusal{Migration: m.Name, Statement: statementForm(p.Statement), Limit: g.bound, Fix: anySizeFix(p),
		why: why + ", which the guard and CI refuse at any size", atAnySize: true}
	switch {
	case p.Template:
		r.Statement += ", which an execute's format template runs"
	case p.InBody && function != "":
		r.Statement += ", in the body of " + function
	case p.InBody:
		r.Statement += ", in a do body"
	}
	if ref, _ := g.tableOf(p.Statement); ref != nil {
		r.Table, r.Index = written(ref.name), written(ref.index)
	}
	return r
}

// anySizeFix is the fix of p, a statement refused at any size: its kind's; for a data statement an
// execute template names a part of by a placeholder, that part written out; for a statement that
// names no table and that the reader refuses wherever it stands, such as a set_config of
// search_path in a body, objects of public reached by names that need no path, which moving it to
// top level would not give; for a partition's computed bound, a bound of literals; for a domain
// whose check or default calls a function outside pg_catalog, pg_catalog's; else, in a do
// body, a move to top level or an entry of the list for DDL that depends on the data, and in a
// function's body or an execute, a move to top level, where the statement's own fix applies; else
// objects of public reached by names that need no path.
func anySizeFix(p pgmigrate.Placed) string {
	switch p.Statement.(type) {
	case pgmigrate.DynamicSQL:
		return fixDynamic
	case pgmigrate.Unclassified:
		return fixUnclassified
	case pgmigrate.PlaceholderConstraint:
		return fixPlaceholderConstraint
	case pgmigrate.AlterTypeAttribute:
		return fixTypeAttribute
	case pgmigrate.RenameFunction:
		return fixRename
	case pgmigrate.RenameSchema:
		return fixSchemaRename
	case pgmigrate.DML:
		if p.Template {
			return fixPlaceholder
		}
		return fixPublicNames
	case pgmigrate.NoTable:
		if pgmigrate.AnySizeRefusal(pgmigrate.Placed{Statement: p.Statement}) != "" {
			return fixPublicNames
		}
	case pgmigrate.CreateTable, pgmigrate.AttachPartition:
		if pgmigrate.ComputedBound(p.Statement) {
			return fixLiteralBound
		}
	case pgmigrate.AlterDomain:
		if pgmigrate.CallingDomain(p.Statement) {
			return fixDomainCalls
		}
	}
	switch {
	case p.InBody && !p.Function:
		return fixDoBody
	case p.InBody || p.Template:
		return fixInBody
	}
	return fixPublicNames
}

// calledBodyRefusals refuses, at any size, each function of followed, the statements of the bodies
// a piece's calls reach, whose body runs a statement other than a data statement: a branch, a
// loop, an exception block or an early return decides which of its statements run, so none of them
// has a place in the run's order.
func (g *runGuard) calledBodyRefusals(m pgmigrate.Migration, followed []pgmigrate.FollowedStatement) []error {
	var refusals []error
	refused := map[string]bool{}
	for _, f := range followed {
		function := written(f.Function)
		why := pgmigrate.AnySizeRefusal(pgmigrate.Placed{Statement: f.Statement, InBody: true, Function: true, Template: f.Template})
		if why == "" || refused[function] {
			continue
		}
		refused[function] = true
		form := statementForm(f.Statement)
		if ref, _ := g.tableOf(f.Statement); ref != nil && written(ref.name) != "" {
			form += " on " + written(ref.name)
		}
		refusals = append(refusals, &LargeTableRefusal{Migration: m.Name, Statement: "a call of " + function, Limit: g.bound, Fix: fixCalledBody, atAnySize: true,
			why: "the body of " + function + ", which the catalog holds or an earlier statement of the run defines, runs " + form + ": " + why + ", and a called body runs data statements alone, so the guard refuses the call at any size"})
	}
	return refusals
}

// admit follows a migration the store's list admits as written, which it does not judge: the run's
// map follows its top-level statements, and every fact of each relation its statements other than
// data statements change, at any place, is unknown for the rest of the run, since the guard follows
// no body of it. The runner measures such a relation at each later statement as any other
// (guardPlan).
func (g *runGuard) admit(read migrationRead) {
	var changed []pgmigrate.RelationName
	for _, piece := range read.pieces {
		text := ""
		if len(piece.placed) == 1 {
			text = piece.text
		}
		for _, p := range piece.placed {
			if !p.InBody && !p.Template {
				g.apply(p.Statement, text)
			}
			if pgmigrate.AnySizeRefusal(pgmigrate.Placed{Statement: p.Statement, InBody: true, Template: p.Template}) != "" {
				changed = append(changed, namesOf(p.Statement)...)
			}
		}
	}
	for _, name := range changed {
		rel := g.lookup(name)
		if rel != nil && rel.isIndex() {
			rel = rel.table
		}
		if rel != nil {
			g.touches = append(g.touches, runTouch{kind: pgmigrate.TouchRelation, rel: rel})
		}
	}
}

// link makes child a partition or an inheritance child of parent: parent and each table it is a
// partition or a child of gains child and its tree, with their size, a partitioned table's own
// size its partitions'.
func (g *runGuard) link(parent, child *runRelation) {
	child.parents = append(child.parents, parent)
	bytes := max(child.bytes, child.treeBytes)
	for _, r := range parent.lineage() {
		r.children = append(append(r.children, child), child.children...)
		r.treeBytes += bytes
		if r.partitioned() {
			r.bytes += bytes
		}
	}
}

// tableRef is the table whose size decides a statement: the name it writes, the relation of the
// run's map it resolves to, nil where the guard finds none, and the index the statement names.
type tableRef struct {
	name  pgmigrate.RelationName
	index pgmigrate.RelationName
	rel   *runRelation
}

// indexRef is a tableRef of index's table: pg_index's, or that of the run's build of it, as the map
// holds it. A placeholder, a name of no index, and an index whose table the map does not hold give
// one with no table.
func (g *runGuard) indexRef(index pgmigrate.RelationName) *tableRef {
	if found := g.lookup(index); found != nil && found.isIndex() && found.table != nil {
		return &tableRef{name: pgmigrate.RelationName{Name: found.table.name}, rel: found.table, index: index}
	}
	return &tableRef{index: index}
}

// tableOf is the table extraction: the table whose size decides st, nil for a kind that names no
// table's storage, and false for a kind it has no case for, which it reads as naming a table it
// cannot resolve, so a kind the reader adds is refused on a large table until an entry of
// largeTableRule admits it.
func (g *runGuard) tableOf(st pgmigrate.Statement) (*tableRef, bool) {
	table := func(n pgmigrate.RelationName) *tableRef { return &tableRef{name: n, rel: g.lookup(n)} }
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
		ref := table(s.Table)
		ref.index = s.Index
		return ref, true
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
		return g.indexRef(s.Index), true
	case pgmigrate.AlterIndexOther:
		return g.indexRef(s.Index), true
	}
	return nil, false
}

// recurses says whether st, an alter table subcommand, recurses into each inheritance child unless
// only is written; the guard judges it as if it always did, which can only refuse more.
func recurses(st pgmigrate.Statement) bool {
	switch st.(type) {
	case pgmigrate.AddColumn, pgmigrate.AlterColumnType, pgmigrate.TableRewrite, pgmigrate.UnclassifiedAlter, pgmigrate.AddIndexConstraint:
		return true
	}
	return false
}

// size is the bytes of rel that decide st at the step: an index's are its table's; for a statement
// that recurses, the table's inheritance tree's; else its own, which for a partitioned table is its
// partitions'.
func size(st pgmigrate.Statement, rel *runRelation) int64 {
	if rel.isIndex() && rel.table != nil {
		rel = rel.table
	}
	if recurses(st) {
		return max(rel.bytes, rel.treeBytes)
	}
	return rel.bytes
}

// above says whether rel is above the bound for st at the step.
func (g *runGuard) above(st pgmigrate.Statement, rel *runRelation) bool {
	return size(st, rel) > g.bound
}

// judge is the guard's whole decision on st, a top-level statement of migration m: nil where it is
// admitted. An attach or a partition of that makes a partition tree deeper than one level, and a
// marked build of a partitioned table, which PostgreSQL refuses (0A000) and no runner can build,
// are refused at any size. On its table (tableOf) above the bound, or one the guard cannot resolve,
// a statement the reader read only in part is refused, and every other is decided by
// largeTableRule; every other statement is admitted.
func (g *runGuard) judge(m pgmigrate.Migration, st pgmigrate.Statement) *LargeTableRefusal {
	if why := g.depthRefusal(st); why != "" {
		refusal := g.refusal(m, st, tableRef{}, why, fixNestedPartition)
		refusal.atAnySize = true
		return refusal
	}
	ref, known := g.tableOf(st)
	if _, build := st.(pgmigrate.IndexBuildStatement); build && m.NonTransactional && ref != nil && ref.rel != nil && ref.rel.partitioned() {
		refusal := g.refusal(m, st, *ref, "PostgreSQL refuses a concurrent build of a partitioned table (SQLSTATE 0A000), so no runner can build it, at any size", fixPartitioned)
		refusal.atAnySize = true
		return refusal
	}
	switch {
	case !known:
		return g.largeTableRule(m, st, tableRef{})
	case ref == nil, ref.rel != nil && !g.above(st, ref.rel):
		return nil
	}
	if why := pgmigrate.ReadInPart(st); why != "" && ref.rel != nil {
		return g.refusal(m, st, *ref, "the reader read it only in part ("+why+"), and on a table above the bound the guard admits only a statement the reader consumed whole", fixReadWhole)
	}
	return g.largeTableRule(m, st, *ref)
}

// depthRefusal is why st, an attach or a create table … partition of, makes a partition tree
// deeper than one level, as the catalog's facts and the run's statements before it say, in
// whichever order the run builds the tree: its parent is a partition, or the table it makes a
// partition is partitioned. A parent the guard cannot resolve is refused too, since it cannot
// tell. "" otherwise.
func (g *runGuard) depthRefusal(st pgmigrate.Statement) string {
	var parent, child pgmigrate.RelationName
	partitioned := false
	switch s := st.(type) {
	case pgmigrate.AttachPartition:
		parent, child = s.Table, s.Partition
		if c := g.lookup(s.Partition); c != nil {
			partitioned = c.partitioned()
		}
	case pgmigrate.CreateTable:
		if s.PartitionOf == (pgmigrate.RelationName{}) {
			return ""
		}
		parent, child, partitioned = s.PartitionOf, s.Table, s.Partitioned
	default:
		return ""
	}
	switch p := g.lookup(parent); {
	case p == nil:
		return "the guard finds the parent " + written(parent) + " neither in the catalog nor among the run's tables of public, so it cannot tell whether making " + written(child) + " its partition makes a partition tree deeper than one level"
	case p.partition:
		return "the parent " + written(parent) + " is itself a partition, so making " + written(child) + " its partition makes a partition tree deeper than one level"
	case partitioned:
		return written(child) + " is itself partitioned, so making it a partition of " + written(parent) + " makes a partition tree deeper than one level"
	}
	return ""
}

// largeTableRule is the large-table allow-list (store/README.md, "Migration guardrails"): the
// decision on st where its table is above the bound or one the guard cannot resolve, nil where
// the list admits its kind, under that entry's condition. Its default refuses.
func (g *runGuard) largeTableRule(m pgmigrate.Migration, st pgmigrate.Statement, ref tableRef) *LargeTableRefusal {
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
		return g.addColumnRefusal(m, s, ref)
	case pgmigrate.AlterColumnType:
		return g.alterColumnTypeRefusal(m, s, ref)
	case pgmigrate.AttachPartition:
		return g.attachRefusal(m, s, ref)
	}
	return g.refusal(m, st, ref, unjudgedWhy(ref, "it builds or rebuilds an index of the table, or rewrites the table, in the release path"), fixFor(st, ref))
}

// unjudgedWhy is why a statement on ref is refused: its table or its index is a placeholder, or one
// the guard cannot resolve, at any size, or else otherwise.
func unjudgedWhy(ref tableRef, otherwise string) string {
	switch placeholder := cmp.Or(ref.name.Placeholder, ref.index.Placeholder); {
	case placeholder != "":
		return "an execute template's " + placeholder + " stands for the part the guard judges, which it cannot read, so it refuses the statement at any size"
	case ref.rel == nil && ref.index.Known() && !ref.name.Known():
		return "the guard finds the index neither in the catalog nor among the run's builds of public, so it cannot read its table's size and refuses the statement at any size"
	case ref.rel == nil:
		return "the guard finds the table neither in the catalog nor among the run's tables of public, so it cannot read its size and refuses the statement at any size"
	}
	return otherwise
}

// fixFor is the fix of st's form on ref.
func fixFor(st pgmigrate.Statement, ref tableRef) string {
	switch {
	case ref.name.Placeholder != "" || ref.index.Placeholder != "":
		return fixPlaceholder
	case ref.rel == nil && pgmigrate.AnySizeRefusal(pgmigrate.Placed{Statement: st}) == "":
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
	case pgmigrate.PlaceholderConstraint:
		return fixPlaceholderConstraint
	case pgmigrate.AlterTypeAttribute:
		return fixTypeAttribute
	case pgmigrate.RenameFunction:
		return fixRename
	case pgmigrate.RenameSchema:
		return fixSchemaRename
	}
	return fixUnclassified
}

// refusal is the refusal of st, of migration m, on ref. One whose table the guard could not
// resolve, of a kind refused at any size, or of an alter table subcommand the reader does not
// classify is refused at any size by CI too (LargeTableRefusal.atAnySize).
func (g *runGuard) refusal(m pgmigrate.Migration, st pgmigrate.Statement, ref tableRef, why, fix string) *LargeTableRefusal {
	_, unclassifiedAlter := st.(pgmigrate.UnclassifiedAlter)
	r := &LargeTableRefusal{Migration: m.Name, Statement: statementForm(st), Limit: g.bound, Fix: fix, why: why,
		atAnySize: ref.rel == nil || pgmigrate.AnySizeRefusal(pgmigrate.Placed{Statement: st}) != "" || unclassifiedAlter}
	if ref.rel != nil {
		r.Table, r.Bytes = ref.rel.name, size(st, ref.rel)
	} else {
		r.Table = written(ref.name)
	}
	r.Index = written(ref.index)
	return r
}

// statementForm is st's form, as a refusal names it.
func statementForm(st pgmigrate.Statement) string {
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
		return "alter table " + written(s.Table) + " attach partition " + written(s.Partition)
	case pgmigrate.UnclassifiedAlter:
		return "alter table … " + s.Words
	case pgmigrate.AlterIndexOther:
		return "alter index"
	case pgmigrate.Unclassified:
		return cmp.Or(s.Head, "a statement the reader does not know")
	case pgmigrate.AlterTypeAttribute:
		return "alter type " + written(s.Type) + " … attribute"
	case pgmigrate.DynamicSQL:
		return "an execute of SQL the guard cannot read"
	case pgmigrate.PlaceholderConstraint:
		return "alter table " + written(s.Table) + " add constraint " + s.Name + " " + s.Placeholder + ", whose whole constraint an execute template's placeholder stands for, so the guard cannot read whether it builds an index"
	case pgmigrate.RenameFunction:
		return "a rename or schema move of the function " + written(s.Function)
	case pgmigrate.RenameSchema:
		return "alter schema " + s.Schema + " rename to " + s.To
	case pgmigrate.CreateTable:
		form := "create table " + written(s.Table)
		if s.PartitionOf != (pgmigrate.RelationName{}) {
			form += " partition of " + written(s.PartitionOf)
		}
		return form
	case pgmigrate.CreateFunction:
		return "create function " + written(s.Name)
	case pgmigrate.AlterFunction:
		return "alter function " + written(s.Function)
	case pgmigrate.AlterDomain:
		return "alter domain " + written(s.Domain)
	case pgmigrate.CreateType:
		return "create type " + written(s.Type)
	case pgmigrate.RenameType:
		return "a rename or schema move of the type " + written(s.From)
	case pgmigrate.RenameColumn:
		return "alter table … rename column " + s.From + " to " + s.To
	case pgmigrate.RenameRelation:
		return "a rename or schema move of " + written(s.Relation) + " to " + written(s.To)
	case pgmigrate.DropConstraint:
		return "alter table … drop constraint " + s.Name
	case pgmigrate.TableStatement:
		switch {
		case s.Detached != (pgmigrate.RelationName{}):
			return "alter table " + written(s.Table) + " detach partition " + written(s.Detached)
		case s.DropsColumn:
			return "alter table " + written(s.Table) + " drop column " + s.Column
		}
		return s.Kind.String()
	case pgmigrate.Truncate:
		return "truncate"
	case pgmigrate.IndexDropStatement:
		return "drop index"
	case pgmigrate.NoTable:
		form := cmp.Or(s.Head, "a statement that names no table's storage")
		for _, dropped := range s.Dropped {
			form += " " + written(dropped)
		}
		return form
	case pgmigrate.DML:
		return "a row write or read"
	}
	return strings.TrimPrefix(fmt.Sprintf("%T", st), "pgmigrate.")
}

// addColumnRefusal is AddColumn's condition on a large table: nil where the column builds no
// index and rewrites nothing, as the catalog's facts and the run's earlier touches say. A type name
// other than a keyword type or a pg_catalog-qualified one is judged by the worst facts of public's
// and pg_catalog's types of that name (their domains' constraints and defaults), and a default's
// function by every overload of its name in public and pg_catalog. A type, a domain or a function
// an earlier statement of the run touched has facts the guard did not read, so it refuses. A
// default that calls a function outside pg_catalog, or a pg_catalog function that runs a query
// (pgmigrate.RunsQuery), counts as volatile whatever the catalog marks it, since such a function
// can call one that writes rows before the statement builds.
func (g *runGuard) addColumnRefusal(m pgmigrate.Migration, s pgmigrate.AddColumn, ref tableRef) *LargeTableRefusal {
	refuse := func(why, fix string) *LargeTableRefusal { return g.refusal(m, s, ref, why, fix) }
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
	if column.Catalog {
		// pg_catalog's type is no domain and has no default.
		facts = catalogType{Name: typ, Found: true}
	}
	calls := slices.Concat(column.DefaultCalls, facts.DefaultCalls)
	switch {
	case g.touched(pgmigrate.TouchRelation, rel, ""):
		return refuse("an earlier statement of the run created, dropped or renamed the table, or changed it by statements the guard does not follow, so the catalog's facts the guard read before the run are stale", fixAddedColumn)
	case g.touched(pgmigrate.TouchColumn, rel, column.Name):
		return refuse("an earlier statement of the run changed, dropped or renamed a column of its name", fixAddedColumn)
	}
	if name, ok := g.touchedName(pgmigrate.TouchType, append([]string{typ}, facts.Domains...)...); !column.Catalog && ok {
		return refuse("an earlier statement of the run created, altered, dropped or renamed "+name+", its type or a domain of its type's chain, so the guard cannot read the constraints and defaults the step meets", fixAddedColumn)
	}
	if name, ok := g.touchedName(pgmigrate.TouchFunction, calls...); ok {
		return refuse("an earlier statement of the run defines, alters or drops "+name+", a function its default calls, its own or its domain's, so that function's volatility at the step is not the catalog's", fixAddedColumn)
	}
	for _, call := range column.DefaultCalls {
		switch f := g.functions[call]; {
		case !f.Found:
			return refuse("its default calls "+call+", which neither public nor pg_catalog holds, so the guard counts it as volatile and the column as rewriting the table", fixAddedColumn)
		case f.Public:
			return refuse("its default calls "+call+", of which public holds an overload, a function outside pg_catalog that the guard counts as volatile whatever the catalog marks it, so the column rewrites the table", fixAddedColumn)
		case pgmigrate.RunsQuery(call):
			return refuse("its default calls "+call+", a pg_catalog function that runs a query or reads a relation it is given, which the guard counts as volatile, so the column rewrites the table", fixAddedColumn)
		case f.Volatile:
			return refuse("its default calls "+call+", of which public or pg_catalog holds a volatile overload, so it rewrites the table", fixAddedColumn)
		}
	}
	switch {
	case !facts.Found && !g.createdTypes[typ]:
		return refuse("its type "+typ+" is one neither public nor pg_catalog holds and no earlier statement of the run creates as an enum, composite or range type, so the guard cannot tell it from a constrained domain", fixAddedColumn)
	case array:
		return nil
	case facts.Constrained:
		return refuse("its type "+typ+" is a domain whose chain holds a constraint, so it rewrites the table", fixAddedColumn)
	case facts.VolatileDefault || slices.ContainsFunc(facts.DefaultCalls, pgmigrate.RunsQuery):
		return refuse("its type "+typ+" is a domain whose default calls a volatile function, a function outside pg_catalog or one that runs a query, so it rewrites the table", fixAddedColumn)
	}
	return nil
}

// alterColumnTypeRefusal is AlterColumnType's condition on a large table: nil only for a change
// with no using to another type written with no modifier, of pg_catalog and of no type of public's
// of its name, to which the column's type casts binary-coercibly, of the column's collation, of a
// column no index of the table, of a partition or of an inheritance child names, where no earlier
// statement of the run touched the table, its partitions or children, the column or the target
// type.
func (g *runGuard) alterColumnTypeRefusal(m pgmigrate.Migration, s pgmigrate.AlterColumnType, ref tableRef) *LargeTableRefusal {
	refuse := func(why string) *LargeTableRefusal { return g.refusal(m, s, ref, why, fixNewColumn) }
	if ref.rel == nil {
		return g.refusal(m, s, ref, unjudgedWhy(ref, ""), fixFor(s, ref))
	}
	for _, rel := range append([]*runRelation{ref.rel}, ref.rel.children...) {
		switch {
		case g.touched(pgmigrate.TouchRelation, rel, ""):
			return refuse("an earlier statement of the run created, dropped or renamed the table or one of its partitions or inheritance children, or changed one by statements the guard does not follow, so the catalog's facts the guard read before the run are stale")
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
	column, ok := g.columns[columnKey{ref.rel.oid, s.Column, target}]
	collation := cmp.Or(s.Collate, column.TargetCollation)
	switch {
	case !ok || !column.Found:
		return refuse("the catalog holds no column " + s.Column + " of the table")
	case collation != column.Collation:
		return refuse("its collation " + collation + " is not the column's " + column.Collation + ", so PostgreSQL rebuilds each index of the column")
	case column.Type == target:
		return refuse("the column is of the target type already, so the change is one of its modifier, which coerces each value")
	case !column.TargetBuiltIn:
		return refuse("pg_catalog holds no type of the target's name " + target + ", or public holds one too, so the guard cannot tell which the step resolves")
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
// changes no definition, by its creation and its builds, which give the indexes it holds where the
// run creates it (runRelation.definitions), or by a constraint subcommand that keeps every index,
// which at most adds a constraint to an index the catalog read as backing none, so the catalog's
// facts can only make the guard refuse more, since PostgreSQL asks a partition's index for a
// constraint only where the parent's index backs one.
func (g *runGuard) attachRefusal(m pgmigrate.Migration, s pgmigrate.AttachPartition, ref tableRef) *LargeTableRefusal {
	refuse := func(why string) *LargeTableRefusal { return g.refusal(m, s, ref, why, fixAttach) }
	if ref.rel == nil {
		return g.refusal(m, s, ref, unjudgedWhy(ref, ""), fixFor(s, ref))
	}
	partition := ref.rel
	held := partition.indexes
	if partition.created {
		held = partition.runIndexes()
	}
	parent := g.lookup(s.Table)
	switch {
	case parent == nil:
		return refuse("the guard finds the parent " + written(s.Table) + " neither in the catalog nor among the run's tables of public, so it cannot read its indexes")
	case partition.unread != "":
		return refuse("the guard cannot read an index the run gives the partition: " + partition.unread)
	case g.changed(partition, true):
		return refuse("an earlier statement of the run changed the partition (a column, an index or a constraint of it) otherwise than by a rename of it or of one of its indexes, its creation and builds or a constraint subcommand that keeps every index, or changed an index or a constraint the guard cannot place")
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
		match := slices.IndexFunc(held, func(candidate catalogIndex) bool {
			return !used[candidate.Name] && candidate.Valid && !candidate.Attached && index.heldBy(candidate) &&
				(index.constraint == "" || candidate.Constraint == index.constraint)
		})
		if match < 0 {
			return refuse("the partition holds no valid index of the definition of the parent's " + index.name + " that is not attached already and backs a constraint of the kind it backs, so PostgreSQL would build one")
		}
		used[held[match].Name] = true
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
// changed it by statements the guard does not follow, built, dropped or renamed an index of it or
// attached a partition to it. A partitioned parent the run creates gives those the run gives it
// (runRelation.definitions), where the guard read each and no earlier statement changed the parent
// but by its creation, a build the guard read or a rename of it or of one of its indexes.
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
		return nil, "an earlier statement of the run created, dropped or renamed the parent, or changed it by statements the guard does not follow"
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
		switch rel := g.lookup(s.Relation); {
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
			if index := g.lookup(t.Index); index != nil && index.isIndex() && index.table != nil {
				touch.rel = index.table
			} else {
				touch.any = true
			}
		default:
			touch.rel = g.lookup(t.Relation)
		}
		touches = append(touches, touch)
	}
	return touches
}

// apply moves the run's map past st, a top-level statement, and keeps its touches: a table st
// creates in public joins the map, but for an if not exists over a relation of its name, which may
// change nothing, as a partition or an inheritance child of each parent it names (link); a drop of
// a relation leaves it, and a rename moves the relation with its identity, or out of the map to
// another schema; a build joins the map as an index of its table, which counts as holding an index
// the run builds, as an index constraint or a column's inline unique or primary key makes it; an
// attach makes the partition the parent's (link); a type the run creates is noted. It follows no
// row write: the runner measures a table the run may have filled at the statement (guardPlan). A
// table st creates, and a build on one, gives it the indexes the guard reads from text
// (runRelation.definitions): st's piece where st is the whole of it, else empty. The touches of a
// table's creation, of a rename and of a build on a table the run creates are tracked.
func (g *runGuard) apply(st pgmigrate.Statement, text string) {
	touches := g.touchesOf(st)
	switch s := st.(type) {
	case pgmigrate.CreateTable:
		if s.Temporary || !inPublic(s.Table) || s.IfNotExists && g.lookup(s.Table) != nil {
			break
		}
		kind := "r"
		if s.Partitioned {
			kind = "p"
		}
		rel := &runRelation{name: s.Table.Name, kind: kind, created: true}
		g.put(rel)
		touches = []runTouch{{kind: pgmigrate.TouchRelation, rel: rel, tracked: true}}
		g.defineCreated(rel, s.Table, text)
		if parent := g.lookup(s.PartitionOf); parent != nil {
			rel.partition = true
			g.link(parent, rel)
		}
		for _, inherited := range s.Inherits {
			if parent := g.lookup(inherited); parent != nil {
				g.link(parent, rel)
			}
		}
	case pgmigrate.NoTable:
		switch s.DropKind {
		case pgmigrate.DropTable, pgmigrate.DropView, pgmigrate.DropMaterializedView, pgmigrate.DropForeignTable, pgmigrate.DropSequence:
			for _, dropped := range s.Dropped {
				if rel := g.lookup(dropped); rel != nil {
					g.remove(rel)
				}
			}
		}
	case pgmigrate.RenameRelation:
		if rel := g.lookup(s.Relation); rel != nil && s.To.Known() {
			g.remove(rel)
			if s.To.Schema == "" {
				rel.name = s.To.Name
				g.put(rel)
			}
		}
		for i := range touches {
			touches[i].tracked = touches[i].rel != nil && !touches[i].any
		}
	case pgmigrate.IndexBuildStatement:
		table := g.lookup(s.Table)
		if table != nil {
			table.indexesBuilt = true
		}
		var index *runRelation
		if s.Index.Known() && inPublic(s.Table) {
			index = &runRelation{name: s.Index.Name, kind: "i", created: true, table: table}
			g.put(index)
		}
		if table != nil && table.created {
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
		if table := g.lookup(s.Table); table != nil {
			table.indexesBuilt = true
		}
	case pgmigrate.AddColumn:
		if table := g.lookup(s.Table); table != nil {
			table.indexesBuilt = table.indexesBuilt || s.Column.Unique || s.Column.PrimaryKey
		}
	case pgmigrate.IndexDropStatement:
		for _, index := range s.Indexes {
			if rel := g.lookup(index); rel != nil {
				g.remove(rel)
			}
		}
	case pgmigrate.AttachPartition:
		if parent, partition := g.lookup(s.Table), g.lookup(s.Partition); parent != nil && partition != nil {
			partition.partition = true
			g.link(parent, partition)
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
	for _, t := range g.touches {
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
	for _, t := range g.touches {
		if !t.tracked && !(partition && t.keepsIndexes) &&
			(t.rel == rel || t.any && t.kind != pgmigrate.TouchType && t.kind != pgmigrate.TouchFunction) {
			return true
		}
	}
	return false
}

// defineCreated gives table, a table the run creates under the name as, the index of each
// primary-key and unique constraint its create table, of text, writes (tableIndexes), each in the
// map under the name its constraint writes, or else under the one PostgreSQL gives it where the map
// holds no relation of that name, which would make PostgreSQL choose another.
func (g *runGuard) defineCreated(table *runRelation, as pgmigrate.RelationName, text string) {
	indexes, why := tableIndexes(text, as)
	table.unread = why
	for _, index := range indexes {
		name := cmp.Or(index.name, implicitIndexName(table.name, index.definition))
		var rel *runRelation
		if name != "" && (index.name != "" || g.names[name] == nil) {
			rel = &runRelation{name: name, kind: "i", created: true, table: table}
			g.put(rel)
		}
		table.definitions = append(table.definitions, runIndex{rel: rel, definition: index.definition})
	}
}

// touchedName is the name of a touch of kind, a type's or a function's, that an earlier statement
// of the run gave of one of names, matched by last name, or of a name a placeholder left open,
// which matches every name; false where none did.
func (g *runGuard) touchedName(kind pgmigrate.TouchKind, names ...string) (string, bool) {
	for _, t := range g.touches {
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

// indexDefinition is an index the run gives a table it creates, as the guard reads it from the
// statement that defines it (tableIndexes, buildDefinition): a btree index of columns alone, unique
// or not, and the kind of constraint it backs (pg_constraint.contype, p or u), empty for none.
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

// catalogDefinition is d as guardFactsQuery writes a catalog index's definition
// (catalogIndex.Definition), each column quoted where it is not a plain lower-case word. A column
// PostgreSQL quotes as a keyword is written bare, so it matches no catalog index and the guard
// refuses more.
func (d indexDefinition) catalogDefinition() string {
	columns := make([]string, len(d.columns))
	for i, column := range d.columns {
		columns[i] = column
		if strings.TrimLeft(column, "abcdefghijklmnopqrstuvwxyz_0123456789") != "" || column == "" || column[0] >= '0' && column[0] <= '9' {
			columns[i] = pgx.Identifier{column}.Sanitize()
		}
	}
	kind := "CREATE INDEX"
	if d.unique {
		kind = "CREATE UNIQUE INDEX"
	}
	return kind + " USING btree (" + strings.Join(columns, ", ") + ")"
}

// runIndex is an index the run gives a table it creates: its relation in the run's map, which
// follows its renames, nil where the guard cannot tell the name PostgreSQL gives it, and its
// definition.
type runIndex struct {
	rel        *runRelation
	definition indexDefinition
}

// String names the index as a refusal does: by its name in the run's map, or else by its definition.
func (i runIndex) String() string {
	if i.rel != nil {
		return i.rel.name
	}
	return "unnamed " + i.definition.String()
}

// runIndexes is each index the run gives r, a table it creates, as the catalog would hold it: valid
// and attached to no parent.
func (r *runRelation) runIndexes() []catalogIndex {
	indexes := make([]catalogIndex, len(r.definitions))
	for i, index := range r.definitions {
		indexes[i] = catalogIndex{Name: index.String(), Definition: index.definition.catalogDefinition(), Valid: true, Constraint: index.definition.constraint}
	}
	return indexes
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

// Why the guard cannot read an index the run gives a table it creates (runRelation.unread), where
// more than one reading gives it.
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

// buildDefinition reads text, the statement of s, a build on a table the run creates (apply), for
// the definition of the index it builds; why says why it cannot read it where it cannot.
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
