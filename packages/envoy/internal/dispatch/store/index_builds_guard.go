package store

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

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

// runRelation is a relation as the catalog holds it before the run: its name then, its kind, an
// index's table and the tables it is a partition or an inheritance child of. The guard follows
// none of the run's statements in it: it reads only which of these relations an earlier statement
// of the run names (runNames), and decides from one only where none does.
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

// newRunGuard is the guard of a run under bound, with the catalog's facts: each relation by its
// oid, an ancestor outside public among them so a lineage reaches every ancestor, and a relation of
// public by its name too.
func newRunGuard(bound int64, facts guardFacts) *runGuard {
	g := &runGuard{bound: bound, relations: map[string]*runRelation{}, types: map[string]catalogType{},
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
				function = f.Name.String()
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

// name adds to into what st names (pgmigrate.Touches): each relation, placed on the catalog's
// relation of its name before the run with its table and its lineage (mark), among parts where st
// changes only a column or a constraint of it (TouchPart: an AddColumn passes on a table above the
// bound only where it rewrites and builds nothing, while a table at or below the bound keeps its
// measure), and the last name of each type and function. A placeholder names every object of its
// kind.
func (g *runGuard) name(into *runNames, st pgmigrate.Statement) {
	for _, t := range pgmigrate.Touches(st) {
		switch part := t.Kind == pgmigrate.TouchPart; {
		case t.Kind == pgmigrate.TouchType && t.Any:
			into.anyType = true
		case t.Kind == pgmigrate.TouchType:
			add(&into.types, t.Relation.Name)
		case t.Kind == pgmigrate.TouchFunction && t.Any:
			into.anyFunction = true
		case t.Kind == pgmigrate.TouchFunction:
			add(&into.functions, t.Relation.Name)
		case t.Any && part:
			into.anyPart = true
		case t.Any:
			into.anyRelation = true
		default:
			g.mark(into, g.lookup(t.Relation), part)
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
		r.Table, r.Index = ref.name.String(), ref.index.String()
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
		function := f.Function.String()
		why := pgmigrate.AnySizeRefusal(pgmigrate.Placed{Statement: f.Statement, InBody: true, Function: true, Template: f.Template})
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
// which neither the step nor the background job can build, a kind tableOf has no case for, and a
// statement judged by size whose relation an execute template's placeholder stands for, or for
// which the reader gives no name of public, are refused at any size. A marked build of a table the
// run creates, or that an earlier statement of the run names, the step refuses at the build's turn
// where it reads the table partitioned, whatever its size (applyMarkedBuild).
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
	}
	return fixUnclassified
}

// refusal is the refusal of st, of migration m, on ref. One of a kind refused at any size, or of an
// alter table subcommand the reader does not classify, is refused at any size by CI too
// (LargeTableRefusal.atAnySize).
func (g *runGuard) refusal(m pgmigrate.Migration, st pgmigrate.Statement, ref tableRef, why, fix string) *LargeTableRefusal {
	_, unclassifiedAlter := st.(pgmigrate.UnclassifiedAlter)
	return &LargeTableRefusal{Migration: m.Name, Statement: statementForm(st), Table: ref.name.String(), Index: ref.index.String(), Limit: g.bound, Fix: fix, why: why,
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
