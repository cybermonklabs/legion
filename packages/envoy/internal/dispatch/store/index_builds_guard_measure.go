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

const (
	measureSQLState  = "DG001"
	fastPassSQLState = "DG002"
)

var crossCheckedBlocks bool

type guardPlan struct {
	bound      int64
	migrations map[int]measuredMigration
}

type measuredMigration struct {
	pieces   []string
	measures []measure
}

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

type guardPlanKey struct{}

func withGuardPlan(ctx context.Context, plan guardPlan) context.Context {
	return context.WithValue(ctx, guardPlanKey{}, plan)
}

func guardPlanOf(ctx context.Context) guardPlan {
	plan, _ := ctx.Value(guardPlanKey{}).(guardPlan)
	return plan
}

type guardSettings struct {
	path, schemas string
	names         []string
}

const resolvedSchemas = `from pg_catalog.unnest(pg_catalog.current_schemas(true)) with ordinality dispatch_measure_p(name, ord)
	join pg_catalog.pg_namespace dispatch_measure_n on dispatch_measure_n.nspname operator(pg_catalog.=) dispatch_measure_p.name
	where dispatch_measure_n.oid operator(pg_catalog.<>) pg_catalog.pg_my_temp_schema()
	order by dispatch_measure_p.ord`

const resolvedSchemaNames = `array(select dispatch_measure_n.nspname::pg_catalog.text ` + resolvedSchemas + `)`

const resolvedGuardSchemas = `(array(select dispatch_measure_n.oid ` + resolvedSchemas + `)::pg_catalog.text)`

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

func (p guardPlan) text(m pgmigrate.Migration, pinned guardSettings) string {
	planned, ok := p.migrations[m.Version]
	if !ok {
		return m.SQL
	}
	return strings.Join(p.measuredPieces(planned, pinned), "")
}

func (p guardPlan) pieceTexts(m pgmigrate.Migration, pinned guardSettings) ([]string, error) {
	planned, ok := p.migrations[m.Version]
	if !ok {
		return pgmigrate.StatementTexts(m.SQL)
	}
	return p.measuredPieces(planned, pinned), nil
}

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
		b.WriteString(piece[from:] + "\n;\n")
		texts[i] = b.String()
	}
	return texts
}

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

type verdict struct {
	Bytes  int64  `json:"bytes"`
	Table  string `json:"table"`
	Kind   string `json:"kind"`
	Why    string `json:"why"`
	Refuse bool   `json:"refuse"`
	Moved  string `json:"moved"`
}

const (
	measuredWhy           = "the runner measured the table right before the statement, in its migration's transaction, above the bound, and read the catalog there, since an earlier statement of the run may have filled the table or set what its name denotes or a fact its entry reads"
	measuredInBodyWhy     = "the runner measured the table right before the statement, inside its do body, in its migration's transaction, above the bound, and read the catalog there, since an earlier statement of the run or of the body may have filled the table or set what its name denotes or a fact its entry reads"
	measuredNoRelationWhy = "the runner's measure inside the do body, right before the statement, read no relation of the name the statement writes, and it admits a statement only where it reads the table and admits it; the migrations of the run before this one stay applied"
	readAnySizeWhy        = "the runner read the catalog right before the statement, in its migration's transaction, since an earlier statement of the run wrote a name it reads"
	movedWhy              = "the runner read it right before the statement after it, in its migration's transaction, where it differs from the value the runner pinned at the migration's start"
	movedInBodyWhy        = "the runner read it right before the statement, inside its do body, in its migration's transaction, where it differs from the value the runner pinned at the migration's start"
	movedRouteWhy         = ": a route the guard's reader does not read moved it, such as an update of a view of pg_settings or a set_config in a query a function runs, so a later name may resolve to an object outside public and pg_catalog, or a later string may read otherwise, and no measure reads what such a statement reaches; the migrations of the run before this one stay applied"
)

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

func measureBlock(number int, m measure, bound int64) string {
	return measureBlockReading(number, m, bound, !m.anySize, crossCheckedBlocks)
}

func measureBlockReading(number int, m measure, bound int64, fast, crossChecked bool) string {
	return fmt.Sprintf(measureBlockTemplate, sqlLiteral("select "+measureVerdict(m, bound)), measureSQLState, number,
		sqlText(pgx.Identifier{"public", m.relation}.Sanitize()), fast, bound, crossChecked, fastPassSQLState)
}

const measureBlockTemplate = `do $dispatch_measure$
declare
	dispatch_measure_relation pg_catalog.oid := pg_catalog.to_regclass(%[4]s);
	dispatch_measure_kind pg_catalog."char";
	dispatch_measure_children pg_catalog.bool;
	dispatch_measure_passed pg_catalog.bool := false;
	dispatch_measure_verdict pg_catalog.jsonb;
begin
	if %[5]t then
		if dispatch_measure_relation is null then
			dispatch_measure_passed := true;
		else
			select dispatch_measure_c.relkind, dispatch_measure_c.relhassubclass
				into dispatch_measure_kind, dispatch_measure_children
				from pg_catalog.pg_class dispatch_measure_c
				where dispatch_measure_c.oid operator(pg_catalog.=) dispatch_measure_relation;
			dispatch_measure_passed := coalesce(dispatch_measure_kind operator(pg_catalog.=) any ('{r,m}'::pg_catalog."char"[])
				and not dispatch_measure_children
				and pg_catalog.pg_total_relation_size(dispatch_measure_relation) operator(pg_catalog.<=) %[6]d, false);
		end if;
		if dispatch_measure_passed and not %[7]t then
			return;
		end if;
	end if;
	execute %[1]s into dispatch_measure_verdict;
	if dispatch_measure_verdict is not null then
		if dispatch_measure_passed then
			raise exception using errcode = '%[8]s', message = 'the fast pass of measure %[3]d passed what its full read refuses: ' || dispatch_measure_verdict::pg_catalog.text;
		end if;
		raise exception using errcode = '%[2]s', message = '%[3]d ' || dispatch_measure_verdict::pg_catalog.text;
	end if;
end
$dispatch_measure$
;
`

const settingsHead = "settings"

func settingsBlock(piece int, pinned guardSettings) string {
	return settingsBlockReading(piece, pinned, true, crossCheckedBlocks)
}

func settingsBlockReading(piece int, pinned guardSettings, fast, crossChecked bool) string {
	return fmt.Sprintf(settingsBlockTemplate, sqlLiteral("select "+settingsMoved(pinned)), measureSQLState, settingsHead, piece,
		sqlText(pinned.path), pgmigrate.StandardConformingStrings, sqlText(pinned.schemas), fast, crossChecked, fastPassSQLState, sameResolvedSchemas(pinned))
}

func sameResolvedSchemas(pinned guardSettings) string {
	oids := strings.Split(strings.TrimSuffix(strings.TrimPrefix(pinned.schemas, "{"), "}"), ",")
	if len(pinned.names) == 0 || len(pinned.names) != len(oids) {
		return "false"
	}
	var names, identities strings.Builder
	for i, name := range pinned.names {
		oid, err := strconv.ParseUint(oids[i], 10, 32)
		if err != nil {
			return "false"
		}
		if i > 0 {
			names.WriteString(", ")
		}
		names.WriteString(sqlText(name))
		fmt.Fprintf(&identities, " and pg_catalog.to_regnamespace(%s)::pg_catalog.oid operator(pg_catalog.=) %d::pg_catalog.oid",
			sqlText(pgx.Identifier{name}.Sanitize()), oid)
	}
	return "pg_catalog.current_schemas(true) operator(pg_catalog.=) array[" + names.String() + "]::pg_catalog.name[]" + identities.String()
}

const settingsBlockTemplate = `do $dispatch_measure$
declare
	dispatch_measure_passed pg_catalog.bool := false;
	dispatch_measure_moved pg_catalog.text;
begin
	if %[8]t and pg_catalog.current_setting('search_path') operator(pg_catalog.=) %[5]s
		and pg_catalog.current_setting('standard_conforming_strings') operator(pg_catalog.=) '%[6]s'
		and pg_catalog.pg_my_temp_schema() operator(pg_catalog.=) 0::pg_catalog.oid then
		dispatch_measure_passed := %[11]s;
		if dispatch_measure_passed and not %[9]t then
			return;
		end if;
	end if;
	execute %[1]s into dispatch_measure_moved;
	if dispatch_measure_moved is not null then
		if dispatch_measure_passed then
			raise exception using errcode = '%[10]s', message = 'the fast pass of the settings block before piece %[4]d passed what its full read refuses: ' || dispatch_measure_moved;
		end if;
		raise exception using errcode = '%[2]s', message = '%[3]s %[4]d ' || dispatch_measure_moved;
	end if;
end
$dispatch_measure$
;
`

func sqlLiteral(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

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

func measureStatement(number int, m measure, bound int64, pinned guardSettings) string {
	return fmt.Sprintf(measureStatementTemplate, sqlLiteral(inBodyVerdict(m, bound, pinned)), measureSQLState, number)
}

const measureStatementTemplate = `declare dispatch_measure_verdict pg_catalog.text; begin execute %[1]s into dispatch_measure_verdict; ` +
	`if dispatch_measure_verdict is distinct from 'pass' then raise exception using errcode = '%[2]s', message = '%[3]d ' || coalesce(dispatch_measure_verdict, 'null'); end if; end;
`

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

func measureVerdict(m measure, bound int64) string {
	return verdictSQL(m, bound, "where dispatch_measure_z.dispatch_measure_refuse")
}

func stepVerdict(m measure, bound int64) string {
	return verdictSQL(m, bound, "")
}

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

func sqlText(s string) string {
	return "('" + sqlTextReplacer.Replace(s) + "')"
}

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

const (
	measureOwnSize = `coalesce(case dispatch_measure_c.relkind
				when 'p' then (select pg_catalog.sum(pg_catalog.pg_total_relation_size(dispatch_measure_p.relid))
					from pg_catalog.pg_partition_tree(dispatch_measure_c.oid) dispatch_measure_p)
				else pg_catalog.pg_total_relation_size(dispatch_measure_c.oid) end, 0)`
	measureTreeSize = `(select coalesce(pg_catalog.sum(pg_catalog.pg_total_relation_size(dispatch_measure_e.dispatch_measure_oid)), 0)
				from dispatch_measure_tree dispatch_measure_e)`
)
