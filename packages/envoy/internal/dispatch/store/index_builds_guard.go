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

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// LargeTableRefusal is a statement of a pending migration the guard refuses: it would build or
// rebuild an index of a table above the store's bound, or rewrite one, in the release path, or it
// is a form the guard refuses at any size because it cannot judge it.
type LargeTableRefusal struct {
	Migration string
	Statement string
	Table     string
	Index     string
	Bytes     int64
	Limit     int64
	Fix       string
	why       string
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

const (
	fixMarkedBuild       = "a marked build in a migration of its own, whose first line is `-- pgmigrate:non-transactional`, building the index with create index concurrently if not exists"
	fixUniqueBuild       = "a migration that drops the constraint if it exists, then a marked unique build (create unique index concurrently if not exists, in a migration of its own whose first line is `-- pgmigrate:non-transactional`) whose index holds the key, with no constraint"
	fixReindex           = "a marked build of the same definition under a new name, and the retirement of the old index (store.RetiredIndexes), which a release before lists as no longer owed where a marked build declares it"
	fixAttach            = "a marked build of each of the parent's indexes on the partition, in an earlier release, so that the attach finds a valid index of each definition and builds none; where the parent's index backs a constraint (a primary key or a unique constraint), that release also adds the constraint to the partition using index the marked build's index, so the attach finds the constraint too"
	fixKeyConstraint     = "no route builds a primary-key or exclusion constraint off the release path: the superseded entry names the constraint as a difference, and store/README.md, \"Rolling releases\", says how a person plans such a change"
	fixNewColumn         = "a new column, a backfill, writes to both columns, and a later drop of the old column (store/README.md, \"Rolling releases\"), after a release that lists as no longer owed each index of a marked build that names that column"
	fixAddedColumn       = "a nullable column with no volatile default, filled by a trigger and a batched backfill, as the landed search-column migrations do; a change of its type, of a domain of its type or of a function its default calls goes in an earlier release"
	fixPersonPlans       = "no migration runs it on a table above the bound: the superseded entry names what differs, and store/README.md, \"Rolling releases\", says how a person plans such a change"
	fixUnclassifiedAlter = "the guard's classification (pgmigrate's statement reader) gains the subcommand first, with its test"
	fixUnclassified      = "pgmigrate's statement reader classifies the statement first, with its test; until then it is refused at any size"
	fixPartitioned       = "PostgreSQL builds no index of a partitioned table concurrently, so a background task of the store that builds the index on each partition, as api.RunMeaningVectorIndexBuild builds each partition's HNSW index; no task builds any other index of a partitioned table today, so such a task is new work"
	fixPlaceholder       = "name the table or the index in the text rather than through the execute template's placeholder, so the guard can read its size"
	fixCalledBody        = "define the called function again, before the call, with a body of data statements alone (row writes, reads, truncate and lock, with PL/pgSQL's control and messages), and run its other statement at the top level of a migration, where the guard judges it in the run's order"
	fixPublicNames       = "make each relation, function, procedure, type, domain and schema the migration creates or changes an object of public, reached by names that need no search_path, leave search_path and standard_conforming_strings as they are, and define no function, procedure, type or domain under a pg_catalog function's or type's name"
	fixNestedPartition   = "make the partition of a partition a partition of the tree's root, so every partition tree is one level deep"
	fixReadWhole         = "write the statement in a form pgmigrate's statement reader consumes whole, or have the reader read this form whole first, with its test"
	fixCallUnread        = "call a function by a name written in the text, whose body is plpgsql or sql that the guard and CI read"
)

func (s *Store) guardRun(ctx context.Context, conn *pgx.Conn, run pgmigrate.Locking, migrations []pgmigrate.Migration, recorded map[int]bool, selected func(int) bool) (_ guardPlan, err error) {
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
	restore, err := s.boundGuardReads(ctx, conn)
	if err != nil {
		return guardPlan{}, err
	}
	defer func() {
		if restoreErr := restore(); restoreErr != nil {
			err = errors.Join(err, restoreErr)
		}
	}()
	name := pending[0].Name
	overloads, err := catalogOverloads(ctx, conn, run, name, recordedDefinitions(migrations, recorded))
	if err != nil {
		return guardPlan{}, err
	}
	reads := readPending(pending, overloads, s.admittedTexts())
	var statements []pgmigrate.Statement
	for _, read := range reads {
		for _, piece := range read.pieces {
			for each := range piece.statements() {
				statements = append(statements, each.statement)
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

// boundGuardReads sets conn's statement_timeout, session-level, to the runner's bound
// (pgmigrate.MigrationStatementTimeout) for the guard's reads before the run, so the role's own
// default does not end them, and answers the function that sets the value in force before again.
func (s *Store) boundGuardReads(ctx context.Context, conn *pgx.Conn) (restore func() error, err error) {
	var previous string
	if err := conn.QueryRow(ctx, `select current_setting('statement_timeout')`, pgx.QueryExecModeExec).Scan(&previous); err != nil {
		return nil, fmt.Errorf("read the session's statement_timeout before the large-table guard's reads: %w", err)
	}
	bound := strconv.FormatInt(pgmigrate.MigrationStatementTimeout.Milliseconds(), 10)
	if _, err := conn.Exec(ctx, `select set_config('statement_timeout', $1, false)`, pgx.QueryExecModeExec, bound); err != nil {
		return nil, fmt.Errorf("bound the large-table guard's reads by the runner's statement_timeout: %w", err)
	}
	return func() error {
		restoring, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.lockTimeout())
		defer cancel()
		if _, err := conn.Exec(restoring, `select set_config('statement_timeout', $1, false)`, pgx.QueryExecModeExec, previous); err != nil {
			return fmt.Errorf("give the session's statement_timeout %s back after the large-table guard's reads: %w", previous, err)
		}
		return nil
	}, nil
}

type runRelation struct {
	name                  string
	kind                  string
	table                 *runRelation
	children, descendants []*runRelation
}

func (r *runRelation) partitioned() bool { return r.kind == "p" }

func (r *runRelation) tree() []*runRelation {
	if r.descendants == nil {
		r.descendants = []*runRelation{r}
		for i := 0; i < len(r.descendants); i++ {
			for _, child := range r.descendants[i].children {
				if !slices.Contains(r.descendants, child) {
					r.descendants = append(r.descendants, child)
				}
			}
		}
	}
	return r.descendants
}

type runNames struct {
	relations, parts, identities                            map[*runRelation]bool
	types, functions                                        map[string]bool
	anyRelation, anyPart, anyIdentity, anyType, anyFunction bool
}

func add[K comparable](set *map[K]bool, key K) {
	if *set == nil {
		*set = map[K]bool{}
	}
	(*set)[key] = true
}

func (n *runNames) relationNamed(rel *runRelation, tree, parts bool) bool {
	if rel == nil {
		return false
	}
	if n.relations[rel] || parts && n.parts[rel] {
		return true
	}
	if tree {
		for _, member := range rel.tree() {
			if n.relations[member] || parts && n.parts[member] {
				return true
			}
		}
	}
	return false
}

type runGuard struct {
	bound     int64
	relations map[string]*runRelation
	types     map[typeKey]catalogType
	named     runNames
	atStep    []stepMeasure
	plan      guardPlan
}

type stepMeasure struct {
	measure
	version, number int
}

func newRunGuard(bound int64, facts guardFacts) *runGuard {
	g := &runGuard{bound: bound, relations: map[string]*runRelation{}, types: map[typeKey]catalogType{},
		plan: guardPlan{bound: bound, migrations: map[int]measuredMigration{}}}
	byOID := map[int64]*runRelation{}
	for _, r := range facts.Relations {
		rel := &runRelation{name: r.Name, kind: r.Kind}
		if r.Public {
			g.relations[rel.name] = rel
		}
		byOID[r.OID] = rel
	}
	for _, r := range facts.Relations {
		rel := byOID[r.OID]
		rel.table = byOID[r.Table]
		for _, parent := range r.Parents {
			if p := byOID[parent]; p != nil {
				p.children = append(p.children, rel)
			}
		}
	}
	for _, t := range facts.Types {
		g.types[typeKey{t.Schema, t.Name}] = t
	}
	return g
}

func (g *runGuard) lookup(n pgmigrate.RelationName) *runRelation {
	if !inPublic(n) {
		return nil
	}
	return g.relations[n.Name]
}

func (g *runGuard) fromCatalog(n pgmigrate.RelationName, body *runNames) *runRelation {
	if rel := g.lookup(n); !g.identityStale(rel, body) {
		return rel
	}
	return nil
}

func (g *runGuard) judgeMigration(read migrationRead) []error {
	if read.admitted {
		g.admit(read)
		g.planMigration(read, nil)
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
			if !each.decided && g.fresh(st, each, body) {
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
			if why, _ := pgmigrate.AnySizeRefusal(p); read.listed && pgmigrate.BodyDDL(p) && why != "" {
				lifted = append(lifted, k)
			}
		}
		for k, p := range piece.placed {
			if f, ok := p.Statement.(pgmigrate.CreateFunction); ok && !p.InBody && !p.Template {
				function = f.Name.String()
			}
			switch why, fix := pgmigrate.AnySizeRefusal(p); {
			case why != "" && slices.Contains(lifted, k):
				var body runNames
				g.nameBody(&body, piece, k)
				refusal, planned := g.judge(m, p.Statement, &body)
				if refusal == nil && len(planned) == 0 {
					planned = []measure{g.settingsCheck(m, p.Statement)}
				}
				for n := range planned {
					planned[n].piece, planned[n].at, planned[n].inBody = i, p.At, true
					planned[n].refusal.Statement += ", in a do body"
				}
				keep(p.Statement, refusal, planned, &body)
			case why != "":
				refusals = append(refusals, g.anySizeRefusal(m, p, why, fix, function))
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
		g.nameBody(&g.named, piece, -1)
		if piece.unfollowed != nil {
			refusals = append(refusals, &LargeTableRefusal{Migration: m.Name, Statement: "a call the guard cannot follow", Limit: g.bound, Fix: fixCallUnread, why: piece.unfollowed.Error(), atAnySize: true})
		}
		refusals = append(refusals, g.calledBodyRefusals(m, piece.followed)...)
	}
	g.planMigration(read, measures)
	return refusals
}

func (g *runGuard) settingsCheck(m pgmigrate.Migration, st pgmigrate.Statement) measure {
	ref, _ := tableOf(st)
	if ref == nil {
		ref = &tableRef{}
	}
	return measure{decided: true, refusal: *g.refusal(m, st, *ref, "", fixPublicNames)}
}

func (g *runGuard) planMigration(read migrationRead, measures []measure) {
	pieces := make([]string, len(read.pieces))
	for i, piece := range read.pieces {
		pieces[i] = piece.text
	}
	g.plan.migrations[read.migration.Version] = measuredMigration{pieces: pieces, measures: measures}
}

func (g *runGuard) fresh(st pgmigrate.Statement, m measure, body *runNames) bool {
	rel := g.relations[m.relation]
	target := rel
	if rel != nil && rel.table != nil {
		target = rel.table
	}
	tree := m.tree || target != nil && target.partitioned()
	if m.anySize {
		tree = false
	}
	if g.stale(rel, tree, false, body) {
		return false
	}
	if s, ok := st.(pgmigrate.AttachPartition); ok {
		return !g.stale(rel, false, !m.anySize, body) && !g.stale(g.lookup(s.Table), false, !m.anySize, body)
	}
	if m.condition == "" {
		return true
	}
	switch s := st.(type) {
	case pgmigrate.AlterColumnType:
		return !g.stale(rel, true, true, body) && !g.typeNamed(s.Type, body)
	case pgmigrate.AddColumn:
		var calls []string
		for _, call := range s.Column.DefaultCalls {
			calls = append(calls, call.Name)
		}
		if !s.Column.Catalog {
			facts := g.types[typeKey{s.Column.TypeSchema, s.Column.Type}]
			if !facts.Found || g.typeNamed(s.Column.Type, body) || slices.ContainsFunc(facts.Domains, func(domain string) bool { return g.typeNamed(domain, body) }) {
				return false
			}
			calls = slices.Concat(calls, facts.DefaultCalls)
		}
		return !slices.ContainsFunc(calls, func(call string) bool { return g.functionNamed(call, body) })
	}
	return true
}

func (g *runGuard) stale(rel *runRelation, tree, parts bool, body *runNames) bool {
	if rel == nil {
		return true
	}
	for _, names := range []*runNames{&g.named, body} {
		switch {
		case names == nil:
		case names.anyRelation || names.relationNamed(rel, tree, parts) || names.relationNamed(rel.table, tree, parts):
			return true
		case parts && names.anyPart:
			return true
		}
	}
	return false
}

func (g *runGuard) identityStale(rel *runRelation, body *runNames) bool {
	if rel == nil {
		return true
	}
	return g.named.anyIdentity || g.named.identities[rel] ||
		body != nil && (body.anyIdentity || body.identities[rel])
}

func (g *runGuard) typeNamed(name string, body *runNames) bool {
	return g.named.anyType || g.named.types[name] || body != nil && (body.anyType || body.types[name])
}

func (g *runGuard) functionNamed(name string, body *runNames) bool {
	return g.named.anyFunction || g.named.functions[name] || body != nil && (body.anyFunction || body.functions[name])
}

func (g *runGuard) nameBody(into *runNames, piece pieceRead, except int) {
	for each := range piece.statements() {
		if !each.effect || except >= 0 && each.placed == except {
			continue
		}
		g.name(into, each.statement)
	}
}

func (g *runGuard) name(into *runNames, st pgmigrate.Statement) {
	if s, ok := st.(pgmigrate.RenameRelation); ok && inPublic(s.To) {
		rel := g.fromCatalog(s.Relation, into)
		if rel != nil && rel.kind == "i" && rel.table != nil && !g.identityStale(rel.table, into) {
			g.mark(into, rel, pgmigrate.TouchIdentity, pgmigrate.TouchOwn)
			g.mark(into, g.lookup(s.To), pgmigrate.TouchIdentity, pgmigrate.TouchOwn)
			return
		}
	}
	for _, t := range pgmigrate.Touches(st) {
		switch t.Kind {
		case pgmigrate.TouchType:
			if t.Reach == pgmigrate.TouchAny {
				into.anyType = true
			} else {
				add(&into.types, t.Relation.Name)
			}
		case pgmigrate.TouchFunction:
			if t.Reach == pgmigrate.TouchAny {
				into.anyFunction = true
			} else {
				add(&into.functions, t.Relation.Name)
			}
		default:
			g.mark(into, g.lookup(t.Relation), t.Kind, t.Reach)
		}
	}
}

func (g *runGuard) mark(into *runNames, rel *runRelation, kind pgmigrate.TouchKind, reach pgmigrate.TouchReach) {
	part, identity := kind == pgmigrate.TouchPart, kind == pgmigrate.TouchIdentity
	if reach == pgmigrate.TouchAny {
		if part {
			into.anyPart = true
		} else {
			into.anyRelation = true
			into.anyIdentity = into.anyIdentity || identity
		}
		return
	}
	if rel == nil {
		return
	}
	set := &into.relations
	if part {
		set = &into.parts
	}
	for _, target := range [2]*runRelation{rel, rel.table} {
		if target == nil {
			continue
		}
		own := reach == pgmigrate.TouchOwn ||
			reach == pgmigrate.TouchPartitions && target.kind != "" && !target.partitioned() && !g.identityStale(target, into)
		if own {
			add(set, target)
		} else {
			for _, member := range target.tree() {
				add(set, member)
			}
		}
	}
	if identity {
		for _, member := range rel.tree() {
			add(&into.identities, member)
		}
	}
}

func (g *runGuard) stepRefusals(ctx context.Context, q pgmigrate.Querier, run pgmigrate.Locking, name string) ([]error, error) {
	if len(g.atStep) == 0 {
		return nil, nil
	}
	small, err := g.smallStepRelations(ctx, q, run, name)
	if err != nil {
		return nil, err
	}
	var b strings.Builder
	for i, m := range g.atStep {
		if !g.plan.crossChecked && !m.anySize && small[m.relation] {
			continue
		}
		if b.Len() == 0 {
			b.WriteString("select dispatch_measure_q.dispatch_measure_n, dispatch_measure_q.dispatch_measure_v::pg_catalog.text from (values ")
		} else {
			b.WriteString(",\n")
		}
		fmt.Fprintf(&b, "(%d, %s)", i, stepVerdict(m.measure, g.bound))
	}
	if b.Len() == 0 {
		return nil, nil
	}
	b.WriteString(") dispatch_measure_q(dispatch_measure_n, dispatch_measure_v) where dispatch_measure_q.dispatch_measure_v is not null order by 1")
	var refusals []error
	var decided []stepMeasure
	err = guardRead(ctx, run, name, "the sizes and facts at the step of the statements it judges by size", func(ctx context.Context) error {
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
			case !m.anySize && small[m.relation] && (v.Refuse || v.Bytes > g.bound):
				return fmt.Errorf("%s: the preflight fast pass of measure %d passed what its full read would refuse or unplan: %s", fastPassSQLState, number, read)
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

func (g *runGuard) smallStepRelations(ctx context.Context, q pgmigrate.Querier, run pgmigrate.Locking, name string) (map[string]bool, error) {
	small := map[string]bool{}
	var names []string
	for _, m := range g.atStep {
		if !m.anySize && !small[m.relation] {
			small[m.relation] = true
			names = append(names, m.relation)
		}
	}
	if len(names) == 0 {
		return nil, nil
	}
	const query = `with dispatch_measure_r as materialized (
		select dispatch_measure_q.dispatch_measure_name,
			pg_catalog.to_regclass(pg_catalog.format('%I.%I', 'public', dispatch_measure_q.dispatch_measure_name))::pg_catalog.oid as dispatch_measure_oid
		from pg_catalog.unnest($1::pg_catalog.text[]) dispatch_measure_q(dispatch_measure_name)
	)
	select dispatch_measure_r.dispatch_measure_name
	from dispatch_measure_r join pg_catalog.pg_class dispatch_measure_c
		on dispatch_measure_c.oid operator(pg_catalog.=) coalesce((select dispatch_measure_i.indrelid from pg_catalog.pg_index dispatch_measure_i
			where dispatch_measure_i.indexrelid operator(pg_catalog.=) dispatch_measure_r.dispatch_measure_oid), dispatch_measure_r.dispatch_measure_oid)
	where dispatch_measure_c.relkind operator(pg_catalog.=) any ('{r,m}'::pg_catalog."char"[])
		and not dispatch_measure_c.relhassubclass
		and pg_catalog.pg_total_relation_size(dispatch_measure_c.oid) operator(pg_catalog.<=) $2::pg_catalog.int8`
	err := guardRead(ctx, run, name, "the sizes and facts at the step of the statements it judges by size", func(ctx context.Context) error {
		clear(small)
		rows, err := q.Query(ctx, query, names, g.bound)
		if err != nil {
			return err
		}
		var relation string
		_, err = pgx.ForEachRow(rows, []any{&relation}, func() error {
			small[relation] = true
			return nil
		})
		return err
	})
	return small, err
}

func (g *runGuard) unplan(decided []stepMeasure) {
	numbers := map[int][]int{}
	for _, m := range decided {
		numbers[m.version] = append(numbers[m.version], m.number)
	}
	for version, taken := range numbers {
		planned := g.plan.migrations[version]
		var kept []measure
		for n, m := range planned.measures {
			switch {
			case !slices.Contains(taken, n):
			case m.inBody:
				m.decided = true
			default:
				continue
			}
			kept = append(kept, m)
		}
		planned.measures = kept
		g.plan.migrations[version] = planned
	}
}

func (g *runGuard) anySizeRefusal(m pgmigrate.Migration, p pgmigrate.Placed, why, fix, function string) *LargeTableRefusal {
	r := &LargeTableRefusal{Migration: m.Name, Statement: statementForm(p.Statement), Limit: g.bound, Fix: fix,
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
		r.Table, r.Index = ref.name.String(), ref.index.String()
	}
	return r
}

func (g *runGuard) calledBodyRefusals(m pgmigrate.Migration, followed []pgmigrate.FollowedStatement) []error {
	var refusals []error
	refused := map[string]bool{}
	for _, f := range followed {
		function := f.Function.String()
		why, _ := pgmigrate.AnySizeRefusal(pgmigrate.Placed{Statement: f.Statement, InBody: true, Function: true, Template: f.Template})
		if why == "" || refused[function] {
			continue
		}
		refused[function] = true
		form := statementForm(f.Statement)
		if ref, _ := tableOf(f.Statement); ref != nil && ref.name.String() != "" {
			form += " on " + ref.name.String()
		}
		refusals = append(refusals, &LargeTableRefusal{Migration: m.Name, Statement: "a call of " + function, Limit: g.bound, Fix: fixCalledBody, atAnySize: true,
			why: "the body of " + function + ", which the catalog holds or an earlier statement of the run defines, runs " + form + ": " + why + ", and a called body runs data statements alone, so the guard refuses the call at any size"})
	}
	return refusals
}

func (g *runGuard) admit(read migrationRead) {
	for _, piece := range read.pieces {
		for _, p := range piece.placed {
			if !p.InBody && !p.Template {
				g.name(&g.named, p.Statement)
			}
		}
		g.nameBody(&g.named, piece, -1)
		if piece.unfollowed != nil {
			g.named.anyRelation = true
			g.named.anyIdentity = true
		}
	}
}

type tableRef struct {
	name  pgmigrate.RelationName
	index pgmigrate.RelationName
}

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

func byIndex(st pgmigrate.Statement) bool {
	switch st.(type) {
	case pgmigrate.ReindexIndex, pgmigrate.AlterIndexOther:
		return true
	}
	return false
}

func recurses(st pgmigrate.Statement) bool {
	switch st.(type) {
	case pgmigrate.AddColumn, pgmigrate.AlterColumnType, pgmigrate.TableRewrite, pgmigrate.UnclassifiedAlter, pgmigrate.AddIndexConstraint:
		return true
	}
	return false
}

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
	parentWhy := "the parent " + parent.String() + " is itself a partition, so making " + child.String() + " its partition makes a partition tree deeper than one level"
	childWhy := child.String() + " is itself partitioned, so making it a partition of " + parent.String() + " makes a partition tree deeper than one level"
	refusal := g.refusal(m, st, tableRef{}, "", fixNestedPartition)
	refusal.atAnySize = true
	switch {
	case !inPublic(parent) || !inPublic(child):
		refusal.why = "the reader gives no name of public for the parent " + parent.String() + " or for " + child.String() + ", so the guard cannot tell whether making it a partition makes a partition tree deeper than one level"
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

func unjudgedWhy(ref tableRef, writes pgmigrate.RelationName) string {
	switch placeholder := cmp.Or(ref.name.Placeholder, ref.index.Placeholder); {
	case placeholder != "":
		return "an execute template's " + placeholder + " stands for the part the guard judges, which it cannot read, so it refuses the statement at any size"
	case !inPublic(writes):
		return "the reader gives no name of public for the relation the statement writes, so the guard cannot measure it and refuses the statement at any size"
	}
	return ""
}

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
	}
	return fixUnclassified
}

func (g *runGuard) refusal(m pgmigrate.Migration, st pgmigrate.Statement, ref tableRef, why, fix string) *LargeTableRefusal {
	_, unclassifiedAlter := st.(pgmigrate.UnclassifiedAlter)
	return &LargeTableRefusal{Migration: m.Name, Statement: statementForm(st), Table: ref.name.String(), Index: ref.index.String(), Limit: g.bound, Fix: fix, why: why,
		atAnySize: unclassifiedAlter}
}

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
		return "alter table … add column " + s.Column.Name + " " + typeSpelling(s.Column.TypeSchema, s.Column.Type, s.Column.TypeArrayDimensions, s.Column.TypeModifiers)
	case pgmigrate.AlterColumnType:
		return "alter table … alter column " + s.Column + " type " + typeSpelling(s.TypeSchema, s.Type, s.TypeArrayDimensions, s.TypeModifiers)
	case pgmigrate.TableRewrite:
		return "alter table … " + s.Kind.String()
	case pgmigrate.AttachPartition:
		return "alter table " + s.Table.String() + " attach partition " + s.Partition.String()
	case pgmigrate.UnclassifiedAlter:
		return "alter table … " + s.Words
	case pgmigrate.AlterIndexOther:
		return "alter index"
	case pgmigrate.Unclassified:
		return cmp.Or(s.Head, "a statement the reader does not know")
	case pgmigrate.AlterTypeAttribute:
		return "alter type " + s.Type.String() + " … attribute"
	case pgmigrate.DynamicSQL:
		return "an execute of SQL the guard cannot read"
	case pgmigrate.PlaceholderConstraint:
		return "alter table " + s.Table.String() + " add constraint " + s.Name + " " + s.Placeholder + ", whose whole constraint an execute template's placeholder stands for, so the guard cannot read whether it builds an index"
	case pgmigrate.RenameFunction:
		return "a rename or schema move of the function " + s.Function.String()
	case pgmigrate.RenameSchema:
		return "alter schema " + s.Schema + " rename to " + s.To
	case pgmigrate.CreateTable:
		form := "create table " + s.Table.String()
		if s.PartitionOf != (pgmigrate.RelationName{}) {
			form += " partition of " + s.PartitionOf.String()
		}
		return form
	case pgmigrate.CreateFunction:
		return "create function " + s.Name.String()
	case pgmigrate.AlterFunction:
		return "alter function " + s.Function.String()
	case pgmigrate.AlterDomain:
		return "alter domain " + s.Domain.String()
	case pgmigrate.CreateType:
		return "create type " + s.Type.String()
	case pgmigrate.RenameType:
		return "a rename or schema move of the type " + s.From.String()
	case pgmigrate.RenameColumn:
		return "alter table … rename column " + s.From + " to " + s.To
	case pgmigrate.RenameRelation:
		return "a rename or schema move of " + s.Relation.String() + " to " + s.To.String()
	case pgmigrate.DropConstraint:
		return "alter table … drop constraint " + s.Name
	case pgmigrate.TableStatement:
		switch {
		case s.Detached != (pgmigrate.RelationName{}):
			return "alter table " + s.Table.String() + " detach partition " + s.Detached.String()
		case s.DropsColumn:
			return "alter table " + s.Table.String() + " drop column " + s.Column
		}
		return s.Kind.String()
	case pgmigrate.Truncate:
		return "truncate"
	case pgmigrate.IndexDropStatement:
		return "drop index"
	case pgmigrate.NoTable:
		form := cmp.Or(s.Head, "a statement that names no table's storage")
		for _, dropped := range s.Dropped {
			form += " " + dropped.String()
		}
		return form
	case pgmigrate.DML:
		return "a row write or read"
	}
	return strings.TrimPrefix(fmt.Sprintf("%T", st), "pgmigrate.")
}

func typeSpelling(schema, name string, dimensions int, modifiers []string) string {
	if schema != "" && schema != "public" && schema != "pg_catalog" {
		name = schema + "." + name
	}
	if len(modifiers) != 0 {
		name += "(" + strings.Join(modifiers, ",") + ")"
	}
	return name + strings.Repeat("[]", dimensions)
}
