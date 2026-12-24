package store

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// measureSQLState is the SQLSTATE a measure raises where it refuses its statement right before it
// (measureBlock, measureStatement): a class no PostgreSQL error uses.
const measureSQLState = "DG001"

// guardPlan is what the runner reads as it applies a run (guardRun): by version, each pending
// migration's top-level statements' texts, and a measure of each statement the guard judges by
// size that its read at the step did not decide and admit above the bound (stepRefusals), or,
// inside a do body, a check of the settings alone for a lifted statement it did or that it judges
// by no measure (measure.decided). An
// earlier statement of the run, or of the statement's do body, may fill its table, through a view,
// a trigger, a join, a loop or a call, or set what its name denotes or a fact its entry reads, so
// the runner reads them right before the statement, in its migration's transaction, and refuses
// the statement there where it would build or rewrite above the bound (text, refusal); that
// migration applies nothing, and the run's earlier migrations stay applied. An earlier statement
// may also move search_path or standard_conforming_strings by a route the reader does not read, so
// the runner reads both right before each top-level statement after the first and inside each
// in-body measure (settingsMoved).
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
// table's where PostgreSQL resolves its table to one. decided says the measure reads only the
// settings the runner pinned: the guard's read at the step admitted its lifted statement for good
// (unplan), or the guard judges it by no measure (runGuard.settingsCheck). refusal is the
// statement's refusal but for what the measure reads.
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
	decided   bool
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

// guardSettings is what the runner read at a migration's start, right after Pin: search_path as
// written, and the oids of the schemas it resolves to (resolvedGuardSchemas).
type guardSettings struct {
	path, schemas string
}

// resolvedSchemas is the SQL text, from its from clause on, of a select of the schemas search_path
// resolves to, in its order, each as dispatch_measure_n, its row of pg_namespace, but the session's
// temporary schema: the schemas the guard judges an unqualified name in, which the runner requires
// to be pg_catalog and then public at its start (refuseAnotherSchema) and the settings check
// requires to stay as they were at the migration's start (resolvedGuardSchemas). It reads
// current_schemas(true), which lists pg_catalog where the path leaves it implicit, so a path that
// puts public before pg_catalog reads apart from one that does not; that implicit place follows
// from the schemas the path names, so it moves only where they do. current_schemas lists the
// temporary schema from the moment a temporary table brings it into being, as a landed migration's
// own may, so it is left out by its oid; what it holds is read by temporaryShadow instead. Its
// operators are named with pg_catalog, since the refusal reads it under a path it has yet to judge.
const resolvedSchemas = `from pg_catalog.unnest(pg_catalog.current_schemas(true)) with ordinality dispatch_measure_p(name, ord)
	join pg_catalog.pg_namespace dispatch_measure_n on dispatch_measure_n.nspname operator(pg_catalog.=) dispatch_measure_p.name
	where dispatch_measure_n.oid operator(pg_catalog.<>) pg_catalog.pg_my_temp_schema()
	order by dispatch_measure_p.ord`

const resolvedSchemaNames = `array(select dispatch_measure_n.nspname::pg_catalog.text ` + resolvedSchemas + `)`

// resolvedGuardSchemas is the SQL text of the oids of the schemas the guard judges names in
// (resolvedSchemas). A SET ROLE leaves search_path's text as it was and can still change what
// "$user" resolves to, so the guard compares these too, by oid, which also moves where a schema of
// the path is dropped or renamed and another takes its name.
const resolvedGuardSchemas = `(array(select dispatch_measure_n.oid ` + resolvedSchemas + `)::pg_catalog.text)`

// temporaryShadow is the SQL text of what a relation or a type of the session's temporary schema
// shadows, null where none does: one that bears the name of a relation or a type of another schema
// search_path reaches, pg_catalog included, which an unqualified name then resolves to in its place.
// A session with no temporary schema reads nothing more.
const temporaryShadow = `(case when pg_catalog.pg_my_temp_schema() <> 0 then (select 'the temporary ' || dispatch_measure_t.kind || ' '
		|| pg_catalog.quote_ident(dispatch_measure_t.name) || ' shadows the one of schema ' || pg_catalog.quote_ident(dispatch_measure_n.nspname)
	from (select dispatch_measure_c.relname::pg_catalog.text, 'relation' from pg_catalog.pg_class dispatch_measure_c
			where dispatch_measure_c.relnamespace = pg_catalog.pg_my_temp_schema()
		union all select dispatch_measure_y.typname::pg_catalog.text, 'type' from pg_catalog.pg_type dispatch_measure_y
			where dispatch_measure_y.typnamespace = pg_catalog.pg_my_temp_schema()) dispatch_measure_t(name, kind)
	join pg_catalog.pg_namespace dispatch_measure_n on dispatch_measure_n.nspname = any(pg_catalog.current_schemas(true))
		and dispatch_measure_n.oid <> pg_catalog.pg_my_temp_schema()
	where exists (select from pg_catalog.pg_class dispatch_measure_o
			where dispatch_measure_o.relnamespace = dispatch_measure_n.oid and dispatch_measure_o.relname::pg_catalog.text = dispatch_measure_t.name)
		or exists (select from pg_catalog.pg_type dispatch_measure_o
			where dispatch_measure_o.typnamespace = dispatch_measure_n.oid and dispatch_measure_o.typname::pg_catalog.text = dispatch_measure_t.name)
	order by 1 limit 1) end)`

// text is m's text as the runner applies it in its transaction: where the plan holds m, m's
// top-level statements' texts in their order, with a do block that checks the settings the runner
// pinned (settingsBlock) right before each top-level statement after the first, a do block that
// measures the table (measureBlock) right before each top-level statement the plan measures, and a
// PL/pgSQL statement that measures it (measureStatement) written into a do body right before each
// body statement the plan measures, all in the one text the runner applies, so the migration's set
// local and its other settings hold for each statement as in its own text; else m's text as it
// stands. pinned is what the runner read at the migration's start, which the checks compare with.
func (p guardPlan) text(m pgmigrate.Migration, pinned guardSettings) string {
	planned, ok := p.migrations[m.Version]
	if !ok {
		return m.SQL
	}
	return strings.Join(p.measuredPieces(planned, pinned), "")
}

// pieceTexts is text cut at its top-level statements: each statement's text with the settings
// check and the measures the plan writes before it and into it, which joined in order are text;
// for a migration the plan does not hold, its top-level statements' texts (pgmigrate.StatementTexts).
func (p guardPlan) pieceTexts(m pgmigrate.Migration, pinned guardSettings) ([]string, error) {
	planned, ok := p.migrations[m.Version]
	if !ok {
		return pgmigrate.StatementTexts(m.SQL)
	}
	return p.measuredPieces(planned, pinned), nil
}

// measuredPieces is each piece of planned with its settings check and its measures (text).
func (p guardPlan) measuredPieces(planned measuredMigration, pinned guardSettings) []string {
	texts := make([]string, len(planned.pieces))
	next := 0
	for i, piece := range planned.pieces {
		var b strings.Builder
		if i > 0 {
			b.WriteString(settingsBlock(i, pinned))
		}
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
			b.WriteString(measureStatement(number, planned.measures[number], p.bound, pinned))
			from = at
		}
		// The semicolon goes on a line of its own, so a line comment that ends a piece does not
		// hold it.
		b.WriteString(piece[from:] + "\n;\n")
		texts[i] = b.String()
	}
	return texts
}

// refusal is the refusal of the statement of m whose measure or settings check raised err, or nil
// where err is neither's.
func (p guardPlan) refusal(m pgmigrate.Migration, err error) *LargeTableRefusal {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != measureSQLState {
		return nil
	}
	planned := p.migrations[m.Version]
	head, read, _ := strings.Cut(pgErr.Message, " ")
	if head == settingsHead {
		at, moved, _ := strings.Cut(read, " ")
		piece, err := strconv.Atoi(at)
		if err != nil || piece < 1 || piece >= len(planned.pieces) || moved == "" {
			return nil
		}
		return &LargeTableRefusal{Migration: m.Name, Statement: fmt.Sprintf("its top-level statement %d", piece), Limit: p.bound, Fix: fixPublicNames,
			why: moved + "; " + movedWhy + movedRouteWhy, atAnySize: true}
	}
	number, err := strconv.Atoi(head)
	var v verdict
	if err != nil || number < 0 || number >= len(planned.measures) || json.Unmarshal([]byte(read), &v) != nil {
		return nil
	}
	return planned.measures[number].refused(v, p.bound, true)
}

// verdict is what a measure read (measureVerdict): the size, the name and relkind of the table
// PostgreSQL resolved, why the entry refuses the statement, empty for a statement refused above the
// bound whatever else, in the guard's read at the step (stepVerdict), whether it refuses it, and,
// in a do body (inBodyVerdict), which setting the runner pinned moved (settingsMoved).
type verdict struct {
	Bytes  int64  `json:"bytes"`
	Table  string `json:"table"`
	Kind   string `json:"kind"`
	Why    string `json:"why"`
	Refuse bool   `json:"refuse"`
	Moved  string `json:"moved"`
}

// What a refusal at a measure says the runner read: before a top-level statement, or inside a do
// body, where the body's own statements before it, a write, a truncate, a trigger, a cascade, a
// call in a condition, a declaration or a domain's check, may have filled the table; inside a do
// body, no relation of the name, where the measure fails closed (measureStatement); for a form
// refused at any size, the catalog there; and, before a top-level statement after the first or
// inside a do body, a setting the runner pinned that moved (settingsMoved).
const (
	measuredWhy           = "the runner measured the table right before the statement, in its migration's transaction, above the bound, and read the catalog there, since an earlier statement of the run may have filled the table or set what its name denotes or a fact its entry reads"
	measuredInBodyWhy     = "the runner measured the table right before the statement, inside its do body, in its migration's transaction, above the bound, and read the catalog there, since an earlier statement of the run or of the body may have filled the table or set what its name denotes or a fact its entry reads"
	measuredNoRelationWhy = "the runner's measure inside the do body, right before the statement, read no relation of the name the statement writes, and it admits a statement only where it reads the table and admits it; the migrations of the run before this one stay applied"
	readAnySizeWhy        = "the runner read the catalog right before the statement, in its migration's transaction, since an earlier statement of the run wrote a name it reads"
	movedWhy              = "the runner read it right before the statement after it, in its migration's transaction, where it differs from the value the runner pinned at the migration's start"
	movedInBodyWhy        = "the runner read it right before the statement, inside its do body, in its migration's transaction, where it differs from the value the runner pinned at the migration's start"
	movedRouteWhy         = ": a route the guard's reader does not read moved it, such as an update of a view of pg_settings or a set_config in a query a function runs, so a later name may resolve to an object outside public and pg_catalog, or a later string may read otherwise, and no measure reads what such a statement reaches; the migrations of the run before this one stay applied"
)

// refused is m's refusal of its statement where its measure read v under bound: at the statement,
// where the runner read it there, else at the guard's read before the run. A verdict of no table
// is the in-body measure's where the name resolves to no relation, and one of a moved setting the
// in-body measure's where a setting the runner pinned moved, which it refuses at any size.
func (m measure) refused(v verdict, bound int64, atStatement bool) *LargeTableRefusal {
	r := m.refusal
	r.Limit = bound
	if !m.anySize {
		r.Bytes = v.Bytes
	}
	if m.byIndex && v.Table != "" {
		r.Table = v.Table
	}
	if m.build && v.Kind == "p" {
		r.Fix = fixPartitioned
	}
	r.why = cmp.Or(v.Why, r.why)
	switch {
	case !atStatement:
	case v.Moved != "":
		r.Bytes, r.Fix, r.atAnySize = 0, fixPublicNames, true
		r.why = v.Moved + "; " + movedInBodyWhy + movedRouteWhy
	case m.inBody && v.Table == "":
		r.why = measuredNoRelationWhy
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
// with the measure's number and the verdict where it refuses the statement. Its one variable is its
// own, so no variable of a migration stands where the verdict names an alias or a column.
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

// settingsHead is the first word of the message of a settings check's refusal (settingsBlock),
// where a measure's is its number.
const settingsHead = "settings"

// settingsBlock is a do block that reads the settings the runner pinned (settingsMoved) as they
// stand right before the top-level statement numbered piece, from 0, and raises measureSQLState
// with settingsHead, piece and what moved where one of them moved.
func settingsBlock(piece int, pinned guardSettings) string {
	return fmt.Sprintf(settingsBlockTemplate, settingsMoved(pinned), measureSQLState, settingsHead, piece)
}

// settingsBlockTemplate is settingsBlock's text: what moved, the SQLSTATE, settingsHead and the
// statement's number.
const settingsBlockTemplate = `do $dispatch_measure$
declare
	dispatch_measure_moved pg_catalog.text := %[1]s;
begin
	if dispatch_measure_moved is not null then
		raise exception using errcode = '%[2]s', message = '%[3]s %[4]d ' || dispatch_measure_moved;
	end if;
end
$dispatch_measure$
;
`

// settingsMoved is the SQL expression of which setting moved of those pgmigrate.Locking.Pin gives
// a migration that decide what a name resolves to and how a string reads, null where none did:
// search_path where its text is not pinned's, its reset value, which Pin gave it at the migration's
// start, or where it resolves to other schemas than it did then, as after a SET ROLE whose role
// has a schema of its name; standard_conforming_strings where it is not
// pgmigrate.StandardConformingStrings; and else a temporary relation or type that shadows one of a
// schema search_path reaches (temporaryShadow). It reads pinned as literals rather than reset_val from
// pg_settings, whose every read writes out each of the server's settings: a settings check runs
// before each statement after the first of each migration. Its only quote is ' and it holds no $
// (sqlText).
func settingsMoved(pinned guardSettings) string {
	return `(case
			when pg_catalog.current_setting('search_path') is distinct from ` + sqlText(pinned.path) + `
				then 'search_path is ' || pg_catalog.quote_literal(pg_catalog.current_setting('search_path'))
					|| ', where the runner pinned it to ' || pg_catalog.quote_literal(` + sqlText(pinned.path) + `)
			when ` + resolvedGuardSchemas + ` is distinct from ` + sqlText(pinned.schemas) + `
				then 'search_path resolves to the schemas of oids ' || ` + resolvedGuardSchemas + `
					|| ', where it resolved to those of oids ' || ` + sqlText(pinned.schemas) + ` || ' at the migration''s start'
			when pg_catalog.current_setting('standard_conforming_strings') is distinct from '` + pgmigrate.StandardConformingStrings + `'
				then 'standard_conforming_strings is ' || pg_catalog.quote_literal(pg_catalog.current_setting('standard_conforming_strings'))
					|| ', where the runner pinned it to ` + pgmigrate.StandardConformingStrings + `'
			else ` + temporaryShadow + `
		end)`
}

// measureStatement is a PL/pgSQL block that reads m's verdict, which the runner writes into a do
// body right before the statement at m.at, at that statement's nesting, so a branch or a loop runs
// it each time it runs the statement. It fails closed: it runs the verdict's query (inBodyVerdict)
// through execute, whose SQL PL/pgSQL puts no variable into, into a variable of its own block, and
// raises measureSQLState with the measure's number and the verdict unless that is exactly the pass.
// So a null verdict refuses the statement, a name that resolves to no relation among them, and no
// name a body declares, under any plpgsql.variable_conflict, stands for an alias or a column of the
// verdict, since the verdict's names stand only in the executed string and its variable is its own
// block's. An execute leaves FOUND as it was. Its only quote is ' and it holds no $, so it reads
// alike inside any dollar quote.
func measureStatement(number int, m measure, bound int64, pinned guardSettings) string {
	query := "'" + strings.ReplaceAll(inBodyVerdict(m, bound, pinned), "'", "''") + "'"
	return fmt.Sprintf(measureStatementTemplate, query, measureSQLState, number)
}

// measureStatementTemplate is measureStatement's text: the verdict's query as a literal, the
// SQLSTATE and the measure's number.
const measureStatementTemplate = `declare dispatch_measure_verdict pg_catalog.text; begin execute %[1]s into dispatch_measure_verdict; ` +
	`if dispatch_measure_verdict is distinct from 'pass' then raise exception using errcode = '%[2]s', message = '%[3]d ' || coalesce(dispatch_measure_verdict, 'null'); end if; end;
`

// inBodyVerdict is the query of the in-body measure's verdict: what moved of the settings the
// runner pinned (settingsMoved), else pass where m reads the settings alone (decided) or m's
// verdict (stepVerdict) admits the statement, else the verdict's text, or null where the name
// resolves to no relation.
func inBodyVerdict(m measure, bound int64, pinned guardSettings) string {
	verdict := "pg_catalog.jsonb_build_object('refuse', false)"
	if !m.decided {
		verdict = stepVerdict(m, bound)
	}
	return "select case when dispatch_measure_q.dispatch_measure_m is not null then pg_catalog.jsonb_build_object('moved', dispatch_measure_q.dispatch_measure_m)::pg_catalog.text " +
		"when pg_catalog.jsonb_extract_path_text(dispatch_measure_q.dispatch_measure_v, 'refuse') = 'false' then 'pass' " +
		"else coalesce(dispatch_measure_q.dispatch_measure_v::pg_catalog.text, 'null') end from (select " + verdict + " as dispatch_measure_v, " +
		settingsMoved(pinned) + " as dispatch_measure_m) dispatch_measure_q"
}

// measureVerdict is the SQL expression of m's verdict: a jsonb of the size, the table, its relkind
// and why (verdict) where m's statement is refused right then, else null. PostgreSQL resolves the
// name the statement writes (to_regclass), an index's to its table (pg_index), and reads its relkind
// and its size, pg_total_relation_size of the table, summed over pg_partition_tree for a partitioned
// table and over the inheritance tree at any depth for a statement that reaches it (pg_inherits);
// above bound, or at any size for a measure of a form refused at any size, the entry's condition
// decides. It names every object schema-qualified, so no search_path changes what it reads, and its
// texts hold no $ (sqlText).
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

var sqlTextReplacer = strings.NewReplacer("'", "''", "$", "' || pg_catalog.chr(36) || '", `\`, "' || pg_catalog.chr(92) || '")

// sqlText is s as a SQL text expression that holds no $ and no backslash: a literal, each $ written
// as chr(36) and each \ as chr(92), so it reads alike inside any dollar quote and whatever
// standard_conforming_strings is, which the settings check runs to catch where it moved.
func sqlText(s string) string {
	return "('" + sqlTextReplacer.Replace(s) + "')"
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
