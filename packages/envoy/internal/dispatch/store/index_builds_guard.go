package store

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The guard reads every pending migration of a run before the run applies any, so a refused run
// leaves the database wholly on the earlier schema wherever the catalog before the run decides.
// Unless the store's list of landed texts (Store.admittedTexts, AdmittedAnySize outside a test)
// admits a migration as written, it refuses at any size each statement pgmigrate.AnySizeRefusal
// names, a call of a function whose body runs a statement other than a data statement, and an
// attach or a partition of that makes a partition tree deeper than one level: each can change a
// fact at a point the guard cannot place in the run's order, or hide which relation a later
// statement reaches, so CI and every test database meet it before the merge. On a table above the
// store's bound it is an allow-list (sizeCheck): a statement passes only where the reader consumed
// it whole and the allow-list admits its kind, under that entry's condition, so a form that
// rebuilds and that no list here names is refused by construction (store/README.md, "Migration
// guardrails"). PostgreSQL resolves each name and holds each fact the allow-list judges by: right
// before each statement judged by size, the runner reads the relation behind the name the
// statement writes, its size and its entry's condition from the catalog (guardPlan,
// measureVerdict), and the guard's read before the run reads the same at the step only for a
// statement whose relation and facts no earlier statement of the run named (runGuard.fresh), which
// keeps its measure only where it admits it at or below the bound (stepRefusals). The
// reader refuses every other schema, so a relation's name is public's relation, and a type's, a
// domain's or a function's name public's or pg_catalog's, a function by every overload of its name.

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
	fixTypeAttribute         = "a new type, and a column of it by the new-column route (store/README.md, \"Rolling releases\")"
	fixInBody                = "move the statement out of the body or the execute to the top level of a migration, outside any do block, function or procedure, where the guard judges it in the run's order and where its own fix applies (a marked build for an index); a body and an execute run data statements alone: row writes, reads, truncate and lock, with PL/pgSQL's control and messages, and the statements that name no relation, such as create role"
	fixDoBody                = fixInBody + "; DDL a do body runs because it depends on the data or on the server, such as a bound counted from rows, takes instead an entry of store.AdmittedAnySize in its pull request, with its version, the checksum of its text and a reason, in a body written in a dollar quote, outside any block with an exception clause, where each such statement is written out or an execute with no using of a format template in the plain shape whose relation and object names are literal and whose format call passes only variables and literals"
	fixCalledBody            = "define the called function again, before the call, with a body of data statements alone (row writes, reads, truncate and lock, with PL/pgSQL's control and messages), and run its other statement at the top level of a migration, where the guard judges it in the run's order"
	fixPublicNames           = "make each relation, function, procedure, type, domain and schema the migration creates or changes an object of public, reached by names that need no search_path, leave search_path and standard_conforming_strings as they are, and define no function, procedure, type or domain under a pg_catalog function's or type's name"
	fixNestedPartition       = "make the partition of a partition a partition of the tree's root, so every partition tree is one level deep"
	fixReadWhole             = "write the statement in a form pgmigrate's statement reader consumes whole, or have the reader read this form whole first, with its test"
	fixCallUnread            = "call a function by a name written in the text, whose body is plpgsql or sql that the guard and CI read"
	fixNamedCall             = "call the function by its name in the statement that needs it, and use pg_catalog's operators, operator classes and families, casts, aggregates and types, since a function a statement reaches through one of those runs inside the statement, where neither the guard's measure before it nor a reviewer of the statement reads it"
	fixDomainCalls           = "check and default the domain with pg_catalog functions that run no query, pg_catalog's operators and casts to pg_catalog's types, and move what another function does to a statement of the migration, since PostgreSQL runs a domain's check and default wherever it converts a value to the domain, inside a statement and before its build"
)

// guardRun reads every pending migration of migrations that selected admits, those recorded and
// those of the superseded list left out, and refuses the run before it applies any where a
// statement of them is a form refused at any size, or would build or rebuild an index of a table
// above the store's bound or rewrite one as the catalog stands at the step, by facts no earlier
// statement of the run names. Its plan is a measure of each statement it judges by size but those
// its read at the step admits above the bound or at any size, which the runner reads right before
// the statement (guardPlan). It reads the catalog on conn, whose session
// it pins under the run's Locking, a lock timeout tried again within the run's retry budget.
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
	atStep, err := g.stepRefusals(ctx, conn, run, name)
	if err != nil {
		return guardPlan{}, err
	}
	if refusals = append(refusals, atStep...); len(refusals) > 0 {
		return guardPlan{}, fmt.Errorf("migrations refused, none applied: %w", errors.Join(refusals...))
	}
	return g.plan, nil
}

// measureSQLState is the SQLSTATE a measure raises where it refuses its statement right before it
// (measureBlock, measureStatement): a class no PostgreSQL error uses.
const measureSQLState = "DG001"

// guardPlan is what the runner reads as it applies a run (guardRun): by version, a measure of each
// statement the guard judges by size that its read at the step did not decide and admit above the
// bound (stepRefusals). An earlier statement of the run, or of the statement's do
// body, may fill its table, through a view, a trigger, a join, a loop or a call, or set what its
// name denotes or a fact its entry reads, so the runner reads them right before the statement, in
// its migration's transaction, and refuses the statement there where it would build or rewrite
// above the bound (text, refusal); that migration applies nothing, and the run's earlier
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

// measure is what the runner reads right before a statement of piece that the guard judges by
// size, or at any size where the catalog before the run cannot decide it (anySize): at -1, before
// the top-level statement; else at the byte offset at in the piece's text, inside its do body
// (inBody), right before the statement that runs a lifted statement (pgmigrate.Placed.At).
// relation is the name the statement writes, which PostgreSQL resolves at that moment, an index's
// to its table (byIndex, where the refusal names that table); tree says the statement reaches the
// relation's inheritance tree. condition is the SQL of the entry's condition, a text that says why
// the statement is refused, null where it is admitted, and "" for a statement refused above the
// bound whatever else. build says the statement is a plain build, whose fix is the partitioned
// table's where PostgreSQL resolves its table to one. refusal is the statement's refusal but for
// what the measure reads.
type measure struct {
	piece     int
	at        int
	relation  string
	tree      bool
	condition string
	byIndex   bool
	build     bool
	anySize   bool
	inBody    bool
	refusal   LargeTableRefusal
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
	return strings.Join(p.measuredPieces(planned), "")
}

// pieceTexts is text cut at its top-level statements: each statement's text with the measures the
// plan writes before it and into it, which joined in order are text; for a migration the plan
// measures nothing in, its top-level statements' texts (pgmigrate.StatementTexts).
func (p guardPlan) pieceTexts(m pgmigrate.Migration) ([]string, error) {
	planned, ok := p.migrations[m.Version]
	if !ok {
		return pgmigrate.StatementTexts(m.SQL)
	}
	return p.measuredPieces(planned), nil
}

// measuredPieces is each piece of planned with its measures (text).
func (p guardPlan) measuredPieces(planned measuredMigration) []string {
	texts := make([]string, len(planned.pieces))
	next := 0
	for i, piece := range planned.pieces {
		var b strings.Builder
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
		texts[i] = b.String()
	}
	return texts
}

// refusal is the refusal of the statement of m whose measure raised err, or nil where err is no
// measure's.
func (p guardPlan) refusal(m pgmigrate.Migration, err error) *LargeTableRefusal {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != measureSQLState {
		return nil
	}
	planned := p.migrations[m.Version]
	head, read, _ := strings.Cut(pgErr.Message, " ")
	number, err := strconv.Atoi(head)
	var v verdict
	if err != nil || number < 0 || number >= len(planned.measures) || json.Unmarshal([]byte(read), &v) != nil {
		return nil
	}
	return planned.measures[number].refused(v, p.bound, true)
}

// verdict is what a measure read (measureVerdict): the size, the name and relkind of the table
// PostgreSQL resolved, why the entry refuses the statement, empty for a statement refused above the
// bound whatever else, and, in the guard's read at the step (stepVerdict), whether it refuses it.
type verdict struct {
	Bytes  int64  `json:"bytes"`
	Table  string `json:"table"`
	Kind   string `json:"kind"`
	Why    string `json:"why"`
	Refuse bool   `json:"refuse"`
}

// What a refusal at a measure says the runner read: before a top-level statement, or inside a do
// body, where the body's own statements before it, a write, a truncate, a trigger, a cascade, a
// call in a condition, a declaration or a domain's check, may have filled the table; and, for a
// form refused at any size, the catalog there.
const (
	measuredWhy       = "the runner measured the table right before the statement, in its migration's transaction, above the bound, and read the catalog there, since an earlier statement of the run may have filled the table or set what its name denotes or a fact its entry reads"
	measuredInBodyWhy = "the runner measured the table right before the statement, inside its do body, in its migration's transaction, above the bound, and read the catalog there, since an earlier statement of the run or of the body may have filled the table or set what its name denotes or a fact its entry reads"
	readAnySizeWhy    = "the runner read the catalog right before the statement, in its migration's transaction, since an earlier statement of the run wrote a name it reads"
)

// refused is m's refusal of its statement where its measure read v under bound: at the statement,
// where the runner read it there, else at the guard's read before the run.
func (m measure) refused(v verdict, bound int64, atStatement bool) *LargeTableRefusal {
	r := m.refusal
	r.Limit = bound
	if !m.anySize {
		r.Bytes = v.Bytes
	}
	if m.byIndex {
		r.Table = v.Table
	}
	if m.build && v.Kind == "p" {
		r.Fix = fixPartitioned
	}
	r.why = cmp.Or(v.Why, r.why)
	switch {
	case !atStatement:
	case m.anySize:
		r.why = readAnySizeWhy + ": " + r.why
	case m.inBody:
		r.why = measuredInBodyWhy + ": " + r.why + "; the migrations of the run before this one stay applied"
	default:
		r.why = measuredWhy + ": " + r.why + "; the migrations of the run before this one stay applied"
	}
	return &r
}

// measureBlock is a do block that reads m's verdict (measureVerdict) as the catalog stands at that
// point of its migration's transaction, before a top-level statement, and raises measureSQLState
// with the measure's number and the verdict where it refuses the statement.
func measureBlock(number int, m measure, bound int64) string {
	return fmt.Sprintf(measureBlockTemplate, measureVerdict(m, bound), measureSQLState, number)
}

// measureBlockTemplate is measureBlock's text: the verdict, the SQLSTATE and the measure's number.
const measureBlockTemplate = `do $dispatch_measure$
declare
	dispatch_measure_verdict pg_catalog.jsonb := %[1]s;
begin
	if dispatch_measure_verdict is not null then
		raise exception using errcode = '%[2]s', message = '%[3]d ' || dispatch_measure_verdict::pg_catalog.text;
	end if;
end
$dispatch_measure$
;
`

// measureStatement is a PL/pgSQL statement that reads m's verdict as measureBlock does, which the
// runner writes into a do body right before the statement at m.at, at that statement's nesting, so
// a branch or a loop runs it each time it runs the statement. Its only quote is ' and it holds no
// $, so it reads alike inside any dollar quote.
func measureStatement(number int, m measure, bound int64) string {
	return fmt.Sprintf("if %[1]s is not null then raise exception using errcode = '%[2]s', message = '%[3]d ' || %[1]s::pg_catalog.text; end if;\n",
		measureVerdict(m, bound), measureSQLState, number)
}

// measureVerdict is the SQL expression of m's verdict: a jsonb of the size, the table, its relkind
// and why (verdict) where m's statement is refused right then, else null. PostgreSQL resolves the
// name the statement writes (to_regclass), an index's to its table (pg_index), and reads its relkind
// and its size, pg_total_relation_size of the table, summed over pg_partition_tree for a partitioned
// table and over the inheritance tree at any depth for a statement that reaches it (pg_inherits);
// above bound, or at any size for a measure of a form refused at any size, the entry's condition
// decides. It names every object schema-qualified, so no search_path changes what it reads; its
// texts hold no $ (sqlText); and each of its aliases and columns bears the measure's prefix, so no
// variable of a PL/pgSQL body it stands in reads as one of them.
func measureVerdict(m measure, bound int64) string {
	return verdictSQL(m, bound, "where dispatch_measure_z.dispatch_measure_refuse")
}

// stepVerdict is measureVerdict's verdict whether or not it refuses the statement, with whether it
// does, for the guard's read at the step (stepRefusals); null only where the name resolves to no
// relation.
func stepVerdict(m measure, bound int64) string {
	return verdictSQL(m, bound, "")
}

// verdictSQL is measureVerdictTemplate for m under bound, with where as its last clause.
func verdictSQL(m measure, bound int64, where string) string {
	size := measureOwnSize
	if m.tree {
		size = measureTreeSize
	}
	if m.anySize {
		bound = -1
	}
	return fmt.Sprintf(measureVerdictTemplate, sqlText(pgx.Identifier{"public", m.relation}.Sanitize()), size, bound,
		cmp.Or(m.condition, "null::pg_catalog.text"), m.condition == "", where)
}

// sqlText is s as a SQL text expression that holds no $: a literal, each $ written as chr(36).
func sqlText(s string) string {
	return "('" + strings.ReplaceAll(strings.ReplaceAll(s, "'", "''"), "$", "' || pg_catalog.chr(36) || '") + "')"
}

// measureVerdictTemplate is measureVerdict's expression: the relation as a text the regclass is
// read from, the size's expression over its target and tree, the bound, the condition, whether the
// statement is refused above the bound whatever the condition says, and the last clause, which
// keeps the verdict only where it refuses. dispatch_measure_s is the table PostgreSQL resolved: its
// oid, its name, its relkind and its size; a name that resolves to no relation gives no verdict,
// and PostgreSQL then fails the statement itself.
const measureVerdictTemplate = `(with recursive dispatch_measure_target(dispatch_measure_oid) as (
			select coalesce((select dispatch_measure_i.indrelid from pg_catalog.pg_index dispatch_measure_i
				where dispatch_measure_i.indexrelid = dispatch_measure_r.dispatch_measure_oid), dispatch_measure_r.dispatch_measure_oid)
			from (select pg_catalog.to_regclass(%[1]s)::pg_catalog.oid as dispatch_measure_oid) dispatch_measure_r
			where dispatch_measure_r.dispatch_measure_oid is not null
		), dispatch_measure_tree(dispatch_measure_oid) as (
			select dispatch_measure_t.dispatch_measure_oid from dispatch_measure_target dispatch_measure_t
			union
			select dispatch_measure_h.inhrelid from dispatch_measure_tree
				join pg_catalog.pg_inherits dispatch_measure_h on dispatch_measure_h.inhparent = dispatch_measure_tree.dispatch_measure_oid
		), dispatch_measure_s(dispatch_measure_oid, dispatch_measure_name, dispatch_measure_kind, dispatch_measure_bytes) as (
			select dispatch_measure_c.oid, dispatch_measure_c.relname::pg_catalog.text, dispatch_measure_c.relkind::pg_catalog.text, %[2]s
			from dispatch_measure_target dispatch_measure_t join pg_catalog.pg_class dispatch_measure_c on dispatch_measure_c.oid = dispatch_measure_t.dispatch_measure_oid
		)
		select pg_catalog.jsonb_build_object('bytes', dispatch_measure_s.dispatch_measure_bytes, 'table', dispatch_measure_s.dispatch_measure_name,
			'kind', dispatch_measure_s.dispatch_measure_kind, 'why', dispatch_measure_w.dispatch_measure_why, 'refuse', dispatch_measure_z.dispatch_measure_refuse)
		from dispatch_measure_s
		cross join lateral (select case when dispatch_measure_s.dispatch_measure_bytes > %[3]d then %[4]s end as dispatch_measure_why) dispatch_measure_w
		cross join lateral (select dispatch_measure_s.dispatch_measure_bytes > %[3]d
			and (%[5]t or dispatch_measure_w.dispatch_measure_why is not null) as dispatch_measure_refuse) dispatch_measure_z
		%[6]s)`

// measureOwnSize and measureTreeSize are measureVerdictTemplate's size: the table's own, its
// partitions' for a partitioned table, and its inheritance tree's.
const (
	measureOwnSize = `coalesce(case dispatch_measure_c.relkind
				when 'p' then (select pg_catalog.sum(pg_catalog.pg_total_relation_size(dispatch_measure_p.relid))
					from pg_catalog.pg_partition_tree(dispatch_measure_c.oid) dispatch_measure_p)
				else pg_catalog.pg_total_relation_size(dispatch_measure_c.oid) end, 0)`
	measureTreeSize = `(select coalesce(pg_catalog.sum(pg_catalog.pg_total_relation_size(dispatch_measure_e.dispatch_measure_oid)), 0)
				from dispatch_measure_tree dispatch_measure_e)`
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

// readPieces reads each of pending (onProcessors) from one lexing of its text
// (pgmigrate.ReadPieces): the checksum of its tokens, by which the store's list names it, and each
// top-level statement's text and reading, so the text of each is at hand where the runner measures
// a table right before it (guardPlan). A text the lexer refuses is one piece that holds the lexer's
// error. On a cold migration this read of every migration's text is almost all of the guard's time.
func readPieces(pending []pgmigrate.Migration) []pgmigrate.Reading {
	readings := make([]pgmigrate.Reading, len(pending))
	onProcessors(len(pending), func(i int) {
		reading, err := pgmigrate.ReadPieces(pending[i].SQL)
		if err != nil {
			reading = pgmigrate.Reading{Pieces: []pgmigrate.Piece{{Text: pending[i].SQL, Err: err}}}
		}
		readings[i] = reading
	})
	return readings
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
	for i, reading := range readPieces(pending) {
		entry, ok := admitted.EntryOf(pending[i].Version, reading.Checksum)
		read := migrationRead{migration: pending[i], admitted: ok && entry.Landed, listed: ok && !entry.Landed}
		for _, piece := range reading.Pieces {
			p := pieceRead{text: piece.Text, placed: piece.Placed, err: piece.Err}
			if piece.Err == nil && !read.admitted {
				p.followed, p.unfollowed = bodies.FollowCalls(piece.Calls, overloads.define)
			}
			read.pieces = append(read.pieces, p)
			for _, placed := range piece.Placed {
				if f, ok := placed.Statement.(pgmigrate.CreateFunction); ok && !placed.InBody && !placed.Template {
					overloads.add(f)
				}
			}
		}
		reads[i] = read
	}
	return reads
}

// guardFactsQuery reads, in one statement, the catalog's facts the guard's read before the run
// places the run's statements with, for what $1 (factsRequest) names: each relation of public of
// those names, and the table of each index among them, with its kind, an index's table and the
// tables it is a partition or an inheritance child of; and each type name
// an added column has, with whether public or pg_catalog holds it, the domains of each chain of
// each of their types of that name, and the functions a default of a chain calls (the funcid and
// opfuncid of typdefaultbin, since PostgreSQL records no pg_depend row for a built-in function).
// Sizes and the entries' conditions are the measure's to read (measureVerdict).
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
		'table', (select i.indrelid::bigint from pg_index i where i.indexrelid = c.oid),
		'parents', (select coalesce(jsonb_agg(h.inhparent::bigint), '[]') from pg_inherits h where h.inhrelid = c.oid)))
		from rels join pg_class c on c.oid = rels.oid), '[]'),
	'types', coalesce((select jsonb_agg(jsonb_build_object(
		'name', q.name,
		'found', exists (select from pg_type t where t.typname = q.name
			and t.typnamespace in ('pg_catalog'::regnamespace, 'public'::regnamespace)),
		'domains', dom.domains, 'default_calls', dom.calls))
		from req
		cross join jsonb_array_elements_text(req.r->'types') as q(name)
		cross join lateral (with recursive chain(oid) as (
				select t.oid from pg_type t where t.typname = q.name and t.typtype = 'd'
					and t.typnamespace in ('pg_catalog'::regnamespace, 'public'::regnamespace)
				union
				select b.oid from chain join pg_type d on d.oid = chain.oid join pg_type b on b.oid = d.typbasetype
				where b.typtype = 'd')
			select coalesce(jsonb_agg(distinct d.typname::text), '[]') as domains,
				coalesce((select jsonb_agg(distinct p.proname::text) from chain c2 join pg_type d2 on d2.oid = c2.oid
					cross join lateral regexp_matches(coalesce(d2.typdefaultbin::text, ''), ':(funcid|opfuncid) ([0-9]+)', 'g') as m(match)
					join pg_proc p on p.oid = (m.match)[2]::oid), '[]') as calls
			from chain join pg_type d on d.oid = chain.oid) dom), '[]'))`

// factsRequest is what the guard asks guardFactsQuery about: the name of each relation of public
// the run's statements name and each type an added column has.
type factsRequest struct {
	Relations []string `json:"relations"`
	Types     []string `json:"types"`
}

// guardFacts is what guardFactsQuery read.
type guardFacts struct {
	Relations []catalogRelation `json:"relations"`
	Types     []catalogType     `json:"types"`
}

type catalogRelation struct {
	OID     int64   `json:"oid"`
	Name    string  `json:"name"`
	Kind    string  `json:"kind"`
	Table   int64   `json:"table"`
	Parents []int64 `json:"parents"`
}

// catalogType is what public and pg_catalog hold of a type name an added column has: whether a
// type bears it, the domains of its chains and the functions their defaults call.
type catalogType struct {
	Name         string   `json:"name"`
	Found        bool     `json:"found"`
	Domains      []string `json:"domains"`
	DefaultCalls []string `json:"default_calls"`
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

// namesOf is each relation name st names as a table, an index, a partition or a parent, of public
// or a placeholder's: the relations the catalog's facts are read for, and what st names for a
// later statement of the run (runGuard.name).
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
	return slices.DeleteFunc(names, func(n pgmigrate.RelationName) bool { return !inPublic(n) && n.Placeholder == "" })
}

// readGuardFacts reads, in one statement under run (guardRead), the catalog's facts the guard's
// read before the run places statements with.
func readGuardFacts(ctx context.Context, q pgmigrate.Querier, run pgmigrate.Locking, name string, statements []pgmigrate.Statement) (guardFacts, error) {
	request := factsRequest{Relations: []string{}, Types: []string{}}
	seen := map[string]bool{}
	for _, statement := range statements {
		for _, n := range namesOf(statement) {
			if inPublic(n) && !seen["relation "+n.Name] {
				seen["relation "+n.Name] = true
				request.Relations = append(request.Relations, n.Name)
			}
		}
		if s, ok := statement.(pgmigrate.AddColumn); ok && !s.Column.Catalog {
			if typ, _ := typeName(s.Column.Type); !seen["type "+typ] {
				seen["type "+typ] = true
				request.Types = append(request.Types, typ)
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

// runRelation is a relation of public as the catalog holds it before the run, under its name then:
// its kind, an index's table and the tables it is a partition or an inheritance child of. The guard
// follows none of the run's statements in it: it reads only which of these relations an earlier
// statement of the run names (runNames), and decides from one only where none does.
type runRelation struct {
	name    string
	kind    string // pg_class.relkind
	table   *runRelation
	parents []*runRelation
}

func (r *runRelation) partitioned() bool { return r.kind == "p" }

// lineage is r and each table the catalog held that r is a partition or an inheritance child of,
// at any depth.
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

// runNames is what statements of the run named (runGuard.name): relations of the catalog whose
// size, name, tree or indexes may have changed, and those of which only a column or a constraint
// may have (parts), each with its lineage and an index with its table; the last names of types and
// functions; and whether a placeholder stood for a name of each kind, which names every object of
// it.
type runNames struct {
	relations, parts                           map[*runRelation]bool
	types, functions                           map[string]bool
	anyRelation, anyPart, anyType, anyFunction bool
}

// add puts key in the set, which it makes where it is nil.
func add[K comparable](set *map[K]bool, key K) {
	if *set == nil {
		*set = map[K]bool{}
	}
	(*set)[key] = true
}

// runGuard is the guard's state as it reads the run in order: the bound, the catalog's relations of
// public the run's statements name, by their names before the run, and its facts of the types added
// columns have, what the run's statements named so far, the measures the catalog before the run
// decides, and the plan of the measures the runner reads.
type runGuard struct {
	bound     int64
	relations map[string]*runRelation
	types     map[string]catalogType
	named     runNames
	atStep    []stepMeasure
	plan      guardPlan
}

// stepMeasure is a measure the catalog before the run decides (fresh), with the version of its
// migration and its number among that migration's measures in the plan.
type stepMeasure struct {
	measure
	version, number int
}

// newRunGuard is the guard of a run under bound, with the catalog's facts.
func newRunGuard(bound int64, facts guardFacts) *runGuard {
	g := &runGuard{bound: bound, relations: map[string]*runRelation{}, types: map[string]catalogType{},
		plan: guardPlan{bound: bound, migrations: map[int]measuredMigration{}}}
	byOID := map[int64]*runRelation{}
	for _, r := range facts.Relations {
		rel := &runRelation{name: r.Name, kind: r.Kind}
		g.relations[rel.name] = rel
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
	}
	for _, t := range facts.Types {
		g.types[t.Name] = t
	}
	return g
}

// lookup is the relation of public n named in the catalog before the run, nil where it named none,
// where a placeholder stands for it, or where it names another schema's.
func (g *runGuard) lookup(n pgmigrate.RelationName) *runRelation {
	if !inPublic(n) {
		return nil
	}
	return g.relations[n.Name]
}

// fromCatalog is the relation the catalog before the run held under n where no earlier statement
// of the run, nor another lifted statement of body, named it (stale), so the catalog's facts of it
// hold at the statement; nil otherwise.
func (g *runGuard) fromCatalog(n pgmigrate.RelationName, body *runNames) *runRelation {
	if rel := g.lookup(n); !g.stale(rel, false, body) {
		return rel
	}
	return nil
}

// judgeMigration judges each statement of read in run order and returns each refusal: a piece the
// reader cannot read, each statement pgmigrate.AnySizeRefusal names, each top-level statement judge
// refuses at any size, a call it cannot follow and a call of a body that runs a statement other
// than a data statement. It plans each measure judge gives, which its read before the run also
// reads at the step where the catalog before the run decides the statement (fresh, stepRefusals),
// and notes what
// each top-level statement names (name). A landed text the store's list admits it does not judge
// (admit). For a new text the list names it lifts only the refusal of a do body's DDL
// (pgmigrate.BodyDDL), which it judges as a top-level statement and measures inside the body right
// before the statement that runs it, so a loop or a branch measures it each time; a loop or a
// branch of the body decides whether and when it ran, so each lifted statement names what it names
// for each other lifted statement of the body and for the rest of the run.
func (g *runGuard) judgeMigration(read migrationRead) []error {
	if read.admitted {
		g.admit(read)
		return nil
	}
	m := read.migration
	var refusals []error
	var measures []measure
	keep := func(st pgmigrate.Statement, refusal *LargeTableRefusal, planned []measure, body *runNames) {
		if refusal != nil {
			refusals = append(refusals, refusal)
		}
		for _, each := range planned {
			measures = append(measures, each)
			if g.fresh(st, each, body) {
				g.atStep = append(g.atStep, stepMeasure{each, m.Version, len(measures) - 1})
			}
		}
	}
	for i, piece := range read.pieces {
		if piece.err != nil {
			refusals = append(refusals, &LargeTableRefusal{Migration: m.Name, Statement: "a statement the guard's reader cannot read", Limit: g.bound, Fix: fixUnclassified, why: piece.err.Error(), atAnySize: true})
			continue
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
				var body runNames
				for _, other := range lifted {
					if other != k {
						g.name(&body, piece.placed[other].Statement)
					}
				}
				refusal, planned := g.judge(m, p.Statement, &body)
				for n := range planned {
					planned[n].piece, planned[n].at, planned[n].inBody = i, p.At, true
					planned[n].refusal.Statement += ", in a do body"
				}
				keep(p.Statement, refusal, planned, &body)
			case why != "":
				refusals = append(refusals, g.anySizeRefusal(m, p, why, function))
			case p.InBody || p.Template:
			default:
				refusal, planned := g.judge(m, p.Statement, nil)
				for n := range planned {
					planned[n].piece = i
				}
				keep(p.Statement, refusal, planned, nil)
				g.name(&g.named, p.Statement)
			}
		}
		for _, k := range lifted {
			g.name(&g.named, piece.placed[k].Statement)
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

// fresh says whether the catalog before the run decides st, whose measure is m: the relation it
// writes, and for a conditional entry each relation, column, constraint, type and function its
// condition reads, are the catalog's, and no earlier statement of the run, nor another lifted
// statement of body, named them (name).
func (g *runGuard) fresh(st pgmigrate.Statement, m measure, body *runNames) bool {
	rel := g.relations[m.relation]
	if g.stale(rel, false, body) {
		return false
	}
	if s, ok := st.(pgmigrate.AttachPartition); ok {
		return !g.stale(rel, !m.anySize, body) && !g.stale(g.lookup(s.Table), !m.anySize, body)
	}
	if m.condition == "" {
		return true
	}
	switch s := st.(type) {
	case pgmigrate.AlterColumnType:
		target, _ := typeName(s.Type)
		return !g.stale(rel, true, body) && !g.typeNamed(target, body)
	case pgmigrate.AddColumn:
		calls := s.Column.DefaultCalls
		if !s.Column.Catalog {
			typ, _ := typeName(s.Column.Type)
			facts := g.types[typ]
			if !facts.Found || g.typeNamed(typ, body) || slices.ContainsFunc(facts.Domains, func(domain string) bool { return g.typeNamed(domain, body) }) {
				return false
			}
			calls = slices.Concat(calls, facts.DefaultCalls)
		}
		return !slices.ContainsFunc(calls, func(call string) bool { return g.functionNamed(call, body) })
	}
	return true
}

// stale says whether the catalog's facts of rel the guard read before the run may no longer hold:
// the catalog did not hold it, or a statement of the run or of body named it or its table, or,
// where parts, a column or a constraint of it.
func (g *runGuard) stale(rel *runRelation, parts bool, body *runNames) bool {
	if rel == nil {
		return true
	}
	for _, names := range []*runNames{&g.named, body} {
		switch {
		case names == nil:
		case names.anyRelation || names.relations[rel] || rel.table != nil && names.relations[rel.table]:
			return true
		case parts && (names.anyPart || names.parts[rel] || rel.table != nil && names.parts[rel.table]):
			return true
		}
	}
	return false
}

// typeNamed says whether a statement of the run or of body named a type of the last name name.
func (g *runGuard) typeNamed(name string, body *runNames) bool {
	return g.named.anyType || g.named.types[name] || body != nil && (body.anyType || body.types[name])
}

// functionNamed says whether a statement of the run or of body named a function of the last name
// name.
func (g *runGuard) functionNamed(name string, body *runNames) bool {
	return g.named.anyFunction || g.named.functions[name] || body != nil && (body.anyFunction || body.functions[name])
}

// name adds to into what st names, by the names st writes, placed on the catalog's relations of
// those names before the run: each relation namesOf gives, with its table and its lineage (mark),
// among parts where st changes only a column or a constraint of it (a TableStatement other than a
// detach, which changes no size and no index; a RenameColumn; and an AddColumn, which passes on a
// table above the bound only where it rewrites and builds nothing, while a table at or below the
// bound keeps its measure), and the last name of each type and function it touches
// (pgmigrate.Touches). A placeholder names every object of its kind.
func (g *runGuard) name(into *runNames, st pgmigrate.Statement) {
	for _, t := range pgmigrate.Touches(st) {
		switch {
		case t.Kind == pgmigrate.TouchType && t.Any:
			into.anyType = true
		case t.Kind == pgmigrate.TouchType:
			add(&into.types, t.Relation.Name)
		case t.Kind == pgmigrate.TouchFunction && t.Any:
			into.anyFunction = true
		case t.Kind == pgmigrate.TouchFunction:
			add(&into.functions, t.Relation.Name)
		}
	}
	part := false
	switch s := st.(type) {
	case pgmigrate.TableStatement:
		part = s.Detached == (pgmigrate.RelationName{})
	case pgmigrate.RenameColumn, pgmigrate.AddColumn:
		part = true
	}
	for _, n := range namesOf(st) {
		switch {
		case n.Placeholder != "" && part:
			into.anyPart = true
		case n.Placeholder != "":
			into.anyRelation = true
		default:
			g.mark(into, g.lookup(n), part)
		}
	}
}

// mark adds rel, its table and the lineage of each to into, among parts or among relations.
func (g *runGuard) mark(into *runNames, rel *runRelation, part bool) {
	if rel == nil {
		return
	}
	set := &into.relations
	if part {
		set = &into.parts
	}
	for _, r := range rel.lineage() {
		add(set, r)
	}
	if rel.table != nil {
		for _, r := range rel.table.lineage() {
			add(set, r)
		}
	}
}

// stepRefusals reads, in one statement under run (guardRead), the verdict of each measure the
// catalog before the run decides (fresh), as the catalog stands at the step (stepVerdict), and
// returns the refusal of each statement a verdict refuses. A statement it admits with its table
// above the bound, or at any size, keeps no measure in the plan: no earlier statement of the run
// sets what its verdict read, and a table above the bound stays above it. One it admits at or below
// the bound keeps its measure, since the run may fill the table before it.
func (g *runGuard) stepRefusals(ctx context.Context, q pgmigrate.Querier, run pgmigrate.Locking, name string) ([]error, error) {
	if len(g.atStep) == 0 {
		return nil, nil
	}
	var b strings.Builder
	b.WriteString("select dispatch_measure_q.dispatch_measure_n, dispatch_measure_q.dispatch_measure_v::pg_catalog.text from (values ")
	for i, m := range g.atStep {
		if i > 0 {
			b.WriteString(",\n")
		}
		fmt.Fprintf(&b, "(%d, %s)", i, stepVerdict(m.measure, g.bound))
	}
	b.WriteString(") dispatch_measure_q(dispatch_measure_n, dispatch_measure_v) where dispatch_measure_q.dispatch_measure_v is not null order by 1")
	var refusals []error
	var decided []stepMeasure
	err := guardRead(ctx, run, name, "the sizes and facts at the step of the statements it judges by size", func(ctx context.Context) error {
		refusals, decided = nil, nil
		rows, err := q.Query(ctx, b.String(), pgx.QueryExecModeSimpleProtocol)
		if err != nil {
			return err
		}
		var number int
		var read string
		_, err = pgx.ForEachRow(rows, []any{&number, &read}, func() error {
			var v verdict
			if err := json.Unmarshal([]byte(read), &v); err != nil {
				return err
			}
			switch m := g.atStep[number]; {
			case v.Refuse:
				refusals = append(refusals, m.refused(v, g.bound, false))
			case m.anySize || v.Bytes > g.bound:
				decided = append(decided, m)
			}
			return nil
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	g.unplan(decided)
	return refusals, nil
}

// unplan takes each of decided out of its migration's measures in the plan, and a migration it
// leaves with none out of the plan.
func (g *runGuard) unplan(decided []stepMeasure) {
	numbers := map[int][]int{}
	for _, m := range decided {
		numbers[m.version] = append(numbers[m.version], m.number)
	}
	for version, taken := range numbers {
		planned, ok := g.plan.migrations[version]
		if !ok {
			continue
		}
		var kept []measure
		for n, m := range planned.measures {
			if !slices.Contains(taken, n) {
				kept = append(kept, m)
			}
		}
		if len(kept) == 0 {
			delete(g.plan.migrations, version)
			continue
		}
		planned.measures = kept
		g.plan.migrations[version] = planned
	}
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
	if ref, _ := tableOf(p.Statement); ref != nil {
		r.Table, r.Index = written(ref.name), written(ref.index)
	}
	return r
}

// anySizeFix is the fix of p, a statement refused at any size: its kind's; for a data statement an
// execute template names a part of by a placeholder, that part written out; for a statement that
// names no table and that the reader refuses wherever it stands, such as a set_config of
// search_path in a body, objects of public reached by names that need no path, which moving it to
// top level would not give; for an operator, an operator class or family, a cast, an aggregate or
// a type that names a function, a call by its name; for a domain whose check or default applies a
// function outside pg_catalog, pg_catalog's; else, in a do body, a move to top level or an entry
// of the list for DDL that depends on the data, and in a function's body or an execute, a move to
// top level, where the statement's own fix applies; else objects of public reached by names that
// need no path.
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
		switch {
		case pgmigrate.FunctionObject(p.Statement):
			return fixNamedCall
		case pgmigrate.AnySizeRefusal(pgmigrate.Placed{Statement: p.Statement}) != "":
			return fixPublicNames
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
		if ref, _ := tableOf(f.Statement); ref != nil && written(ref.name) != "" {
			form += " on " + written(ref.name)
		}
		refusals = append(refusals, &LargeTableRefusal{Migration: m.Name, Statement: "a call of " + function, Limit: g.bound, Fix: fixCalledBody, atAnySize: true,
			why: "the body of " + function + ", which the catalog holds or an earlier statement of the run defines, runs " + form + ": " + why + ", and a called body runs data statements alone, so the guard refuses the call at any size"})
	}
	return refusals
}

// admit notes what a migration the store's list admits as written names, which it does not judge:
// each of its statements, at any place, names what it names for the rest of the run, since the
// guard follows no body of it. The runner measures such a relation at each later statement as any
// other (guardPlan).
func (g *runGuard) admit(read migrationRead) {
	for _, piece := range read.pieces {
		for _, p := range piece.placed {
			g.name(&g.named, p.Statement)
		}
	}
}

// tableRef is what a statement judged by size writes: the table's name, and the index it names.
type tableRef struct {
	name  pgmigrate.RelationName
	index pgmigrate.RelationName
}

// tableOf is the table extraction: the names st writes, whose relation's size decides it, nil for a
// kind that names no table's storage, and false for a kind it has no case for, which the guard
// refuses at any size, so a kind the reader adds is refused until an entry of sizeCheck admits it.
func tableOf(st pgmigrate.Statement) (*tableRef, bool) {
	table := func(n pgmigrate.RelationName) *tableRef { return &tableRef{name: n} }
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
		return &tableRef{name: s.Table, index: s.Index}, true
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
		return &tableRef{index: s.Index}, true
	case pgmigrate.AlterIndexOther:
		return &tableRef{index: s.Index}, true
	}
	return nil, false
}

// byIndex says whether st writes an index's name, which PostgreSQL resolves to the index's table.
func byIndex(st pgmigrate.Statement) bool {
	switch st.(type) {
	case pgmigrate.ReindexIndex, pgmigrate.AlterIndexOther:
		return true
	}
	return false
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

// judge is the guard's decision on st, a top-level statement of migration m, before the run, body
// what the other lifted statements of st's do body name where st is lifted: its refusal at any size,
// or the measures that decide it at its statement (depthCheck, sizeCheck), or neither where it is
// admitted at any size. A marked build of a table the catalog before the run holds as partitioned,
// which PostgreSQL refuses (0A000) and no runner can build, a kind tableOf has no case for, and a
// statement judged by size whose relation an execute template's placeholder stands for, or for
// which the reader gives no name of public, are refused at any size; PostgreSQL itself refuses a
// marked build of a partitioned table the run creates.
func (g *runGuard) judge(m pgmigrate.Migration, st pgmigrate.Statement, body *runNames) (*LargeTableRefusal, []measure) {
	anySize := func(ref tableRef, why, fix string) (*LargeTableRefusal, []measure) {
		refusal := g.refusal(m, st, ref, why, fix)
		refusal.atAnySize = true
		return refusal, nil
	}
	var measures []measure
	refusal, depth := g.depthCheck(m, st)
	switch {
	case refusal != nil:
		return refusal, nil
	case depth != nil:
		measures = append(measures, *depth)
	}
	ref, known := tableOf(st)
	if s, build := st.(pgmigrate.IndexBuildStatement); build && m.NonTransactional {
		if rel := g.fromCatalog(s.Table, body); rel != nil && rel.partitioned() {
			return anySize(*ref, "PostgreSQL refuses a concurrent build of a partitioned table (SQLSTATE 0A000), so no runner can build it, at any size", fixPartitioned)
		}
	}
	switch {
	case !known:
		return anySize(tableRef{}, "the guard has no case for its kind, so it cannot tell whether it builds an index or rewrites a table, and refuses it at any size", fixUnclassified)
	case ref == nil:
		return nil, measures
	}
	check, judged := allowListEntry(m, st, *ref)
	if !judged {
		return nil, measures
	}
	writes := ref.name
	if byIndex(st) {
		writes = ref.index
	}
	if why := unjudgedWhy(*ref, writes); why != "" {
		return anySize(*ref, why, fixFor(st, *ref))
	}
	sized := measure{at: -1, relation: writes.Name, tree: recurses(st), condition: check.condition, byIndex: byIndex(st),
		build: check.fix == fixMarkedBuild && check.condition == "", refusal: *g.refusal(m, st, *ref, check.why, check.fix)}
	return nil, append(measures, sized)
}

// depthCheck judges st, an attach or a create table … partition of, by whether it makes a partition
// tree deeper than one level, in whichever order the run builds the tree: its parent is a
// partition, or the table it makes a partition is partitioned. It refuses st at any size where the
// statement's text says so (a partition of that is partitioned itself), and where the reader gives
// no name of public for either, since the guard cannot read what it names; else it gives the
// measure that reads the catalog for the rest at any size (depthCondition), which the guard's read
// before the run reads at the step where no earlier statement of the run wrote either name (fresh).
func (g *runGuard) depthCheck(m pgmigrate.Migration, st pgmigrate.Statement) (*LargeTableRefusal, *measure) {
	var parent, child pgmigrate.RelationName
	childPartitioned, attach := false, false
	switch s := st.(type) {
	case pgmigrate.AttachPartition:
		parent, child, attach = s.Table, s.Partition, true
	case pgmigrate.CreateTable:
		if s.PartitionOf == (pgmigrate.RelationName{}) {
			return nil, nil
		}
		parent, child, childPartitioned = s.PartitionOf, s.Table, s.Partitioned
	default:
		return nil, nil
	}
	parentWhy := "the parent " + written(parent) + " is itself a partition, so making " + written(child) + " its partition makes a partition tree deeper than one level"
	childWhy := written(child) + " is itself partitioned, so making it a partition of " + written(parent) + " makes a partition tree deeper than one level"
	refusal := g.refusal(m, st, tableRef{}, "", fixNestedPartition)
	refusal.atAnySize = true
	switch {
	case !inPublic(parent) || !inPublic(child):
		refusal.why = "the reader gives no name of public for the parent " + written(parent) + " or for " + written(child) + ", so the guard cannot tell whether making it a partition makes a partition tree deeper than one level"
		return refusal, nil
	case childPartitioned:
		refusal.why = childWhy
		return refusal, nil
	}
	measured := parent
	if attach {
		measured = child
	}
	return nil, &measure{at: -1, relation: measured.Name, anySize: true, refusal: *refusal,
		condition: fmt.Sprintf(depthCondition, sqlText(pgx.Identifier{"public", parent.Name}.Sanitize()), sqlText(parentWhy), attach, sqlText(childWhy))}
}

// depthCondition is depthCheck's condition, for the parent's name, why its being a partition refuses
// the statement, whether the measure's relation is an attach's partition, and why that partition's
// being partitioned refuses it.
const depthCondition = `case
			when (select dispatch_measure_p.relispartition from pg_catalog.pg_class dispatch_measure_p
				where dispatch_measure_p.oid = pg_catalog.to_regclass(%[1]s)) then %[2]s
			when %[3]t and dispatch_measure_s.dispatch_measure_kind = 'p' then %[4]s
		end`

// sizeCheck is what decides a statement on a table above the bound (the large-table allow-list,
// store/README.md, "Migration guardrails"): why the guard refuses it there and its fix, and, for a
// conditional entry, the SQL of the condition the measure reads from the catalog (measure), ""
// where the statement is refused above the bound whatever else.
type sizeCheck struct{ why, fix, condition string }

// rebuildWhy is why the guard refuses, on a table above the bound, a kind it refuses there whatever
// else.
const rebuildWhy = "it builds or rebuilds an index of the table, or rewrites the table, in the release path"

// allowListEntry is st's entry of the allow-list on ref: false where the list admits st's kind
// whatever its table's size; its default refuses. A statement the reader read only in part is
// refused above the bound whatever its kind.
func allowListEntry(m pgmigrate.Migration, st pgmigrate.Statement, ref tableRef) (sizeCheck, bool) {
	if why := pgmigrate.ReadInPart(st); why != "" {
		return sizeCheck{why: "the reader read it only in part (" + why + "), and on a table above the bound the guard admits only a statement the reader consumed whole", fix: fixReadWhole}, true
	}
	switch s := st.(type) {
	case pgmigrate.DML, pgmigrate.TableStatement, pgmigrate.NoTable, pgmigrate.RenameColumn, pgmigrate.RenameType,
		pgmigrate.DropConstraint, pgmigrate.Truncate, pgmigrate.CreateType, pgmigrate.CreateTable, pgmigrate.RenameRelation,
		pgmigrate.IndexDropStatement, pgmigrate.CreateFunction, pgmigrate.AlterDomain, pgmigrate.AlterFunction:
		return sizeCheck{}, false
	case pgmigrate.IndexBuildStatement:
		switch {
		case s.Concurrent && m.NonTransactional:
			return sizeCheck{}, false
		case s.Only:
			return sizeCheck{why: rebuildWhy, fix: fixMarkedBuild, condition: onlyCondition}, true
		}
	case pgmigrate.AddColumn:
		return addColumnCheck(s.Column)
	case pgmigrate.AlterColumnType:
		return alterColumnTypeCheck(s), true
	case pgmigrate.AttachPartition:
		return sizeCheck{why: rebuildWhy, fix: fixAttach, condition: attachCondition(s)}, true
	}
	return sizeCheck{why: rebuildWhy, fix: fixFor(st, ref)}, true
}

// onlyCondition is the condition of a build on only a relation: PostgreSQL builds no index of a
// partitioned table's partitions there, and on any other relation it builds the index as a plain
// build does.
const onlyCondition = `case when dispatch_measure_s.dispatch_measure_kind <> 'p' then 'it builds on only a relation that is not partitioned at the statement, which builds its index as a plain build does' end`

// addColumnCheck is AddColumn's entry: an inline unique or primary key builds an index, and a stored
// generated, an identity or a serial column rewrites the table, as the statement's text says; else
// the measure reads addColumnCondition, and a column of a keyword type or a pg_catalog-qualified one
// with no default call, which has none, is admitted whatever the table's size.
func addColumnCheck(column pgmigrate.AddedColumn) (sizeCheck, bool) {
	switch typ, _ := typeName(column.Type); {
	case column.Unique:
		return sizeCheck{why: "its inline unique builds an index of the table", fix: fixUniqueBuild}, true
	case column.PrimaryKey:
		return sizeCheck{why: "its inline primary key builds an index of the table", fix: fixKeyConstraint}, true
	case column.StoredGenerated:
		return sizeCheck{why: "a stored generated column rewrites the table", fix: fixAddedColumn}, true
	case column.Identity:
		return sizeCheck{why: "an identity column rewrites the table", fix: fixAddedColumn}, true
	case serialTypes[typ]:
		return sizeCheck{why: "a serial column's default calls nextval, which is volatile, so it rewrites the table", fix: fixAddedColumn}, true
	}
	condition := addColumnCondition(column)
	if condition == "" {
		return sizeCheck{}, false
	}
	return sizeCheck{why: "it rewrites the table", fix: fixAddedColumn, condition: condition}, true
}

// addColumnCondition is the SQL of an added column's condition, "" where it has none to read: for
// each function its default names, a name neither public nor pg_catalog holds, one of which public
// holds an overload, one that runs a query or reads a relation it is given
// (pgmigrate.QueryFunctions), or one of which pg_catalog holds a volatile overload; and, for a type
// other than a keyword type or a pg_catalog-qualified one, a name neither schema holds, or, but for
// an array, a chain of domains of public's or pg_catalog's types of that name that holds a
// constraint, or whose default calls a volatile function, a function outside pg_catalog or one that
// runs a query. A function outside pg_catalog counts as volatile whatever the catalog marks it,
// since it can call one that writes rows before the statement builds.
func addColumnCondition(column pgmigrate.AddedColumn) string {
	var conditions []string
	for _, call := range column.DefaultCalls {
		conditions = append(conditions, fmt.Sprintf(defaultCallCondition, sqlText(call), queryFunctions()))
	}
	if !column.Catalog {
		typ, array := typeName(column.Type)
		conditions = append(conditions, fmt.Sprintf(domainCondition, sqlText(typ), array, queryFunctions()))
	}
	if len(conditions) == 0 {
		return ""
	}
	return "coalesce(" + strings.Join(conditions, ", ") + ")"
}

// queryFunctions is the SQL array of pgmigrate.QueryFunctions, the pg_catalog functions that run a
// query or read a relation they are given.
func queryFunctions() string {
	names := pgmigrate.QueryFunctions()
	for i, name := range names {
		names[i] = sqlText(name)
	}
	return "array[" + strings.Join(names, ", ") + "]::pg_catalog.text[]"
}

// defaultCallCondition is a default call's condition: the function's name and queryFunctions.
const defaultCallCondition = `(select case
			when pg_catalog.count(*) = 0 then 'its default calls ' || %[1]s || ', which neither public nor pg_catalog holds, so the guard counts it as volatile and the column as rewriting the table'
			when pg_catalog.bool_or(dispatch_measure_f.pronamespace = 'public'::pg_catalog.regnamespace) then 'its default calls ' || %[1]s || ', of which public holds an overload, a function outside pg_catalog that the guard counts as volatile whatever the catalog marks it, so the column rewrites the table'
			when %[1]s = any(%[2]s) then 'its default calls ' || %[1]s || ', a pg_catalog function that runs a query or reads a relation it is given, which the guard counts as volatile, so the column rewrites the table'
			when pg_catalog.bool_or(dispatch_measure_f.provolatile = 'v') then 'its default calls ' || %[1]s || ', of which pg_catalog holds a volatile overload, so it rewrites the table'
		end
		from pg_catalog.pg_proc dispatch_measure_f
		where dispatch_measure_f.proname::pg_catalog.text = %[1]s
			and dispatch_measure_f.pronamespace in ('pg_catalog'::pg_catalog.regnamespace, 'public'::pg_catalog.regnamespace))`

// domainCondition is an added column's type's condition: the type's name, whether the column is an
// array of it, and queryFunctions.
const domainCondition = `(with recursive dispatch_measure_d(dispatch_measure_oid) as (
			select dispatch_measure_y.oid from pg_catalog.pg_type dispatch_measure_y
			where dispatch_measure_y.typname::pg_catalog.text = %[1]s and dispatch_measure_y.typtype = 'd'
				and dispatch_measure_y.typnamespace in ('pg_catalog'::pg_catalog.regnamespace, 'public'::pg_catalog.regnamespace)
			union
			select dispatch_measure_b.oid from dispatch_measure_d
				join pg_catalog.pg_type dispatch_measure_y on dispatch_measure_y.oid = dispatch_measure_d.dispatch_measure_oid
				join pg_catalog.pg_type dispatch_measure_b on dispatch_measure_b.oid = dispatch_measure_y.typbasetype
			where dispatch_measure_b.typtype = 'd'
		), dispatch_measure_k(dispatch_measure_name) as (
			select dispatch_measure_y.typname::pg_catalog.text from dispatch_measure_d
				join pg_catalog.pg_type dispatch_measure_y on dispatch_measure_y.oid = dispatch_measure_d.dispatch_measure_oid
			where dispatch_measure_y.typnotnull
				or exists (select from pg_catalog.pg_constraint dispatch_measure_c where dispatch_measure_c.contypid = dispatch_measure_y.oid)
		), dispatch_measure_v(dispatch_measure_name) as (
			select dispatch_measure_p.proname::pg_catalog.text from dispatch_measure_d
				join pg_catalog.pg_type dispatch_measure_y on dispatch_measure_y.oid = dispatch_measure_d.dispatch_measure_oid
				cross join lateral pg_catalog.regexp_matches(coalesce(dispatch_measure_y.typdefaultbin::pg_catalog.text, ''), ':(funcid|opfuncid) ([0-9]+)', 'g')
					dispatch_measure_m(dispatch_measure_match)
				join pg_catalog.pg_proc dispatch_measure_p on dispatch_measure_p.oid = (dispatch_measure_m.dispatch_measure_match)[2]::pg_catalog.oid
			where dispatch_measure_p.provolatile = 'v' or dispatch_measure_p.pronamespace <> 'pg_catalog'::pg_catalog.regnamespace
				or dispatch_measure_p.proname::pg_catalog.text = any(%[3]s)
		)
		select case
			when not exists (select from pg_catalog.pg_type dispatch_measure_y where dispatch_measure_y.typname::pg_catalog.text = %[1]s
					and dispatch_measure_y.typnamespace in ('pg_catalog'::pg_catalog.regnamespace, 'public'::pg_catalog.regnamespace))
				then 'its type ' || %[1]s || ' is one neither public nor pg_catalog holds, so the guard cannot tell it from a constrained domain'
			when %[2]t then null
			when exists (select from dispatch_measure_k) then 'its type ' || %[1]s || ' is a domain whose chain holds a constraint, of '
				|| (select pg_catalog.string_agg(distinct dispatch_measure_k.dispatch_measure_name, ', ') from dispatch_measure_k) || ', so it rewrites the table'
			when exists (select from dispatch_measure_v) then 'its type ' || %[1]s || ' is a domain whose default calls '
				|| (select pg_catalog.string_agg(distinct dispatch_measure_v.dispatch_measure_name, ', ') from dispatch_measure_v)
				|| ', a volatile function, a function outside pg_catalog or one that runs a query, so it rewrites the table'
		end)`

// alterColumnTypeCheck is AlterColumnType's entry: a using clause rewrites the table, and a target
// written with a modifier, or one the grammar reads with one (bpchar(1), bit(1)), coerces each
// value, as the statement's text says; else the measure reads alterColumnTypeCondition.
func alterColumnTypeCheck(s pgmigrate.AlterColumnType) sizeCheck {
	target, _ := typeName(s.Type)
	switch {
	case s.Using:
		return sizeCheck{why: "its using clause rewrites the table", fix: fixNewColumn}
	case target != s.Type || target == "bpchar" || target == "bit":
		return sizeCheck{why: "its target is written with a modifier, or is one the grammar reads with one (bpchar(1), bit(1)), so PostgreSQL coerces each value", fix: fixNewColumn}
	}
	collation := fmt.Sprintf(targetCollation, sqlText(target))
	if s.Collate != "" {
		collation = sqlText(s.Collate)
	}
	return sizeCheck{why: "it rebuilds the column's indexes or rewrites the table", fix: fixNewColumn,
		condition: fmt.Sprintf(alterColumnTypeCondition, sqlText(s.Column), sqlText(target), collation)}
}

// targetCollation is the collation of pg_catalog's type of the target's name, "" for none.
const targetCollation = `coalesce((select dispatch_measure_n.collname::pg_catalog.text from pg_catalog.pg_type dispatch_measure_t
			join pg_catalog.pg_collation dispatch_measure_n on dispatch_measure_n.oid = dispatch_measure_t.typcollation
			where dispatch_measure_t.typname::pg_catalog.text = %[1]s and dispatch_measure_t.typnamespace = 'pg_catalog'::pg_catalog.regnamespace), '')`

// alterColumnTypeCondition is a type change's condition, for the column, the target and the
// change's collation, its collate or else the target's: it refuses where the table holds no column
// of that name, where the collation is not the column's, where the column is of the target type
// already, where pg_catalog holds no type of the target's name or public holds one too, where
// pg_cast casts the column's type to it otherwise than binary-coercibly, and where an index of the
// table, of a partition or of an inheritance child names the column (pg_index.indkey, or a pg_depend
// row from the index to it for an expression or a predicate).
const alterColumnTypeCondition = `(select case
			when dispatch_measure_a.attnum is null then 'the catalog holds no column ' || %[1]s || ' of the table'
			when %[3]s <> coalesce(dispatch_measure_l.collname::pg_catalog.text, '') then 'its collation ' || %[3]s || ' is not the column''s '
				|| coalesce(dispatch_measure_l.collname::pg_catalog.text, '') || ', so PostgreSQL rebuilds each index of the column'
			when dispatch_measure_y.typname::pg_catalog.text = %[2]s
				then 'the column is of the target type already, so the change is one of its modifier, which coerces each value'
			when not exists (select from pg_catalog.pg_type dispatch_measure_t where dispatch_measure_t.typname::pg_catalog.text = %[2]s
					and dispatch_measure_t.typnamespace = 'pg_catalog'::pg_catalog.regnamespace)
				or exists (select from pg_catalog.pg_type dispatch_measure_t where dispatch_measure_t.typname::pg_catalog.text = %[2]s
					and dispatch_measure_t.typnamespace = 'public'::pg_catalog.regnamespace)
				then 'pg_catalog holds no type of the target''s name ' || %[2]s || ', or public holds one too, so the guard cannot tell which PostgreSQL resolves'
			when not exists (select from pg_catalog.pg_cast dispatch_measure_k
					join pg_catalog.pg_type dispatch_measure_t on dispatch_measure_t.oid = dispatch_measure_k.casttarget
				where dispatch_measure_k.castsource = dispatch_measure_a.atttypid and dispatch_measure_t.typname::pg_catalog.text = %[2]s
					and dispatch_measure_t.typnamespace = 'pg_catalog'::pg_catalog.regnamespace and dispatch_measure_k.castmethod = 'b')
				then 'the column''s type ' || dispatch_measure_y.typname::pg_catalog.text || ' casts to ' || %[2]s
					|| ' through a function or its text, not binary-coercibly, so PostgreSQL rewrites the table'
			when exists (select from dispatch_measure_tree dispatch_measure_e
					join pg_catalog.pg_attribute dispatch_measure_q on dispatch_measure_q.attrelid = dispatch_measure_e.dispatch_measure_oid
						and dispatch_measure_q.attname::pg_catalog.text = %[1]s and dispatch_measure_q.attnum > 0 and not dispatch_measure_q.attisdropped
					join pg_catalog.pg_index dispatch_measure_x on dispatch_measure_x.indrelid = dispatch_measure_e.dispatch_measure_oid
				where dispatch_measure_q.attnum = any(dispatch_measure_x.indkey::pg_catalog.int2[])
					or exists (select from pg_catalog.pg_depend dispatch_measure_p
						where dispatch_measure_p.classid = 'pg_catalog.pg_class'::pg_catalog.regclass and dispatch_measure_p.objid = dispatch_measure_x.indexrelid
							and dispatch_measure_p.refclassid = 'pg_catalog.pg_class'::pg_catalog.regclass
							and dispatch_measure_p.refobjid = dispatch_measure_e.dispatch_measure_oid and dispatch_measure_p.refobjsubid = dispatch_measure_q.attnum))
				then 'an index of the table, of a partition or of an inheritance child names the column, so PostgreSQL rebuilds it'
		end
		from (select) dispatch_measure_o
		left join pg_catalog.pg_attribute dispatch_measure_a on dispatch_measure_a.attrelid = dispatch_measure_s.dispatch_measure_oid
			and dispatch_measure_a.attname::pg_catalog.text = %[1]s and dispatch_measure_a.attnum > 0 and not dispatch_measure_a.attisdropped
		left join pg_catalog.pg_type dispatch_measure_y on dispatch_measure_y.oid = dispatch_measure_a.atttypid
		left join pg_catalog.pg_collation dispatch_measure_l on dispatch_measure_l.oid = dispatch_measure_a.attcollation)`

// attachCondition is the SQL of an attach's condition on the partition, for its parent.
func attachCondition(s pgmigrate.AttachPartition) string {
	return fmt.Sprintf(attachTemplate, sqlText(pgx.Identifier{"public", s.Table.Name}.Sanitize()))
}

// attachTemplate is an attach's condition, for the parent's name: each index of the parent
// (pg_index) with the kind of constraint it backs (pg_constraint), and each valid index of the
// partition that is not attached already with the kind of its, whether or not the run created
// either; it refuses where two indexes of the parent share a definition, and where an index of the
// parent has no index of its definition on the partition that backs a constraint of the kind it
// backs, so PostgreSQL would build one. A definition is PostgreSQL's writing of the index
// (pg_get_indexdef) with its name, its table and the only it writes for a partitioned index left
// out.
const attachTemplate = `(with dispatch_measure_pi(dispatch_measure_name, dispatch_measure_def, dispatch_measure_con) as (
			select dispatch_measure_c.relname::pg_catalog.text, ` + indexDefinitionSQL + `, ` + indexConstraintSQL + `
			from pg_catalog.pg_index dispatch_measure_x join pg_catalog.pg_class dispatch_measure_c on dispatch_measure_c.oid = dispatch_measure_x.indexrelid
			where dispatch_measure_x.indrelid = pg_catalog.to_regclass(%[1]s)
		), dispatch_measure_qi(dispatch_measure_def, dispatch_measure_con) as (
			select ` + indexDefinitionSQL + `, ` + indexConstraintSQL + `
			from pg_catalog.pg_index dispatch_measure_x join pg_catalog.pg_class dispatch_measure_c on dispatch_measure_c.oid = dispatch_measure_x.indexrelid
			where dispatch_measure_x.indrelid = dispatch_measure_s.dispatch_measure_oid and dispatch_measure_x.indisvalid and not dispatch_measure_c.relispartition
		)
		select coalesce(
			(select 'the parent''s indexes ' || dispatch_measure_a.dispatch_measure_name || ' and ' || dispatch_measure_b.dispatch_measure_name
					|| ' have one definition, so the guard cannot tell which a partition''s index attaches to'
				from dispatch_measure_pi dispatch_measure_a join dispatch_measure_pi dispatch_measure_b
					on dispatch_measure_a.dispatch_measure_def = dispatch_measure_b.dispatch_measure_def
						and dispatch_measure_a.dispatch_measure_name < dispatch_measure_b.dispatch_measure_name
				order by dispatch_measure_a.dispatch_measure_name, dispatch_measure_b.dispatch_measure_name limit 1),
			(select 'the partition holds no valid index of the definition of the parent''s ' || dispatch_measure_a.dispatch_measure_name
					|| ' that is not attached already and backs a constraint of the kind it backs, so PostgreSQL would build one'
				from dispatch_measure_pi dispatch_measure_a
				where not exists (select from dispatch_measure_qi dispatch_measure_b
					where dispatch_measure_b.dispatch_measure_def = dispatch_measure_a.dispatch_measure_def
						and (dispatch_measure_a.dispatch_measure_con = '' or dispatch_measure_b.dispatch_measure_con = dispatch_measure_a.dispatch_measure_con))
				order by dispatch_measure_a.dispatch_measure_name limit 1)))`

// indexDefinitionSQL and indexConstraintSQL are attachTemplate's definition of the index
// dispatch_measure_x and the kind of constraint it backs, "" for none.
const (
	indexDefinitionSQL = `pg_catalog.regexp_replace(pg_catalog.pg_get_indexdef(dispatch_measure_x.indexrelid), '^(CREATE (UNIQUE )?INDEX) \S+ ON (ONLY )?\S+ ', '\1 ')`
	indexConstraintSQL = `coalesce((select dispatch_measure_k.contype::pg_catalog.text from pg_catalog.pg_constraint dispatch_measure_k
				where dispatch_measure_k.conindid = dispatch_measure_x.indexrelid and dispatch_measure_k.conrelid = dispatch_measure_x.indrelid
					and dispatch_measure_k.contype in ('p', 'u', 'x') limit 1), '')`
)

// unjudgedWhy is why the guard refuses at any size a statement judged by size whose relation it
// cannot name: an execute template's placeholder stands for its table or its index, or the reader
// gives writes, the name it writes, as no name of public; "" otherwise.
func unjudgedWhy(ref tableRef, writes pgmigrate.RelationName) string {
	switch placeholder := cmp.Or(ref.name.Placeholder, ref.index.Placeholder); {
	case placeholder != "":
		return "an execute template's " + placeholder + " stands for the part the guard judges, which it cannot read, so it refuses the statement at any size"
	case !inPublic(writes):
		return "the reader gives no name of public for the relation the statement writes, so the guard cannot measure it and refuses the statement at any size"
	}
	return ""
}

// fixFor is the fix of st's form on ref; a plain build's on a partitioned table is the measure's to
// give (measure.build).
func fixFor(st pgmigrate.Statement, ref tableRef) string {
	if ref.name.Placeholder != "" || ref.index.Placeholder != "" {
		return fixPlaceholder
	}
	switch s := st.(type) {
	case pgmigrate.IndexBuildStatement:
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

// refusal is the refusal of st, of migration m, on ref. One of a kind refused at any size, or of an
// alter table subcommand the reader does not classify, is refused at any size by CI too
// (LargeTableRefusal.atAnySize).
func (g *runGuard) refusal(m pgmigrate.Migration, st pgmigrate.Statement, ref tableRef, why, fix string) *LargeTableRefusal {
	_, unclassifiedAlter := st.(pgmigrate.UnclassifiedAlter)
	return &LargeTableRefusal{Migration: m.Name, Statement: statementForm(st), Table: written(ref.name), Index: written(ref.index), Limit: g.bound, Fix: fix, why: why,
		atAnySize: pgmigrate.AnySizeRefusal(pgmigrate.Placed{Statement: st}) != "" || unclassifiedAlter}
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
