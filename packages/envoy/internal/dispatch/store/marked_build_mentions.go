package store

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// A marked build whose table is large is owed: the runner records it and a background job builds
// it, while the release before may still serve and build its own owed set. Each reads the owed set
// by the index's name and its table, so a later migration that changes the index, renames or moves
// its table, renames or drops a column its statement names, or makes its dropped table again would
// leave an owed build that no release declares, or none at all. MarkedBuildRefusals keeps later
// migrations off a marked build's index, and ReleaseOrderRefusals holds each change that a list of
// indexes no longer owed admits to the release after one that lists the index. Both read with
// libpg_query's parser and scanner, so only the store's test and the release-order command run
// them, never a serving process.

// laterMigrationExceptions are the landed migrations that drop a marked build's index other than by
// its retirement: the embeddings window's transactional drops (20261124011837, 20261124011838) and
// the two marked drops (20261207080201, 20261211125128). The owed set leaves out each index they
// drop.
var laterMigrationExceptions = map[int]bool{20261124011837: true, 20261124011838: true, 20261207080201: true, 20261211125128: true}

// listFirst is the route MarkedBuildRefusals gives a change that the list of indexes no longer owed
// admits.
const listFirst = "list the index in no_longer_owed_indexes.txt (store.NoLongerOwedIndexes) first, in a release of its own"

// releaseFirst is the route ReleaseOrderRefusals gives.
const releaseFirst = "the previous release does not list the index as no longer owed, and the listing ships in a release of its own first"

// MarkedBuildRefusals is the rule that keeps later migrations off a marked build's index. It reads
// each marked build of set with libpg_query (pgmigrate.ParseTree): its index, its table, whether it
// is unique, and each column its key, include list and predicate name. A relation's name is
// public's, since the guard and CheckAdded refuse a relation of another schema, a temporary one and
// a change of search_path at any size. For each migration after a build but the four landed drops
// (laterMigrationExceptions) it refuses, whatever the lists hold: a name token equal to the build's
// index (pgmigrate.ScanSQL, so neither a string nor a comment) in the migration's text, in each do
// body, function body, execute literal and execute format template in it, and in the body of each
// function it calls that an earlier migration defines (pgmigrate.DefinedBelow, followed by
// pgmigrate.FollowCalls); a statement the statement reader cannot read, a call it cannot follow,
// and an execute template's placeholder where an index or a table is named or where the column of a
// drop or rename of a column of the build's table is; and, for a unique build, an insert … on
// conflict on its table, or on a view the set defines that may reach it (views.reached), that names
// no target, and one whose target is its key, or a foreign key that references its key, unless a
// unique key that PostgreSQL takes while the build is owed holds that key at that statement
// (uniqueKeys.holds), since PostgreSQL takes no index that is not valid as an arbiter or a foreign
// key's target. It refuses, unless noLongerOwed holds the index, each rename or schema move of the
// build's table whatever the statement calls the relation, each rename or drop of a column the
// build names, and a table made under the table's name, created or renamed to it, after a statement
// that dropped it. It also refuses each entry of retired that a marked build declares, unless
// noLongerOwed holds it. Each refusal names the migration and its line, or the retired list, and
// the index.
func MarkedBuildRefusals(set []pgmigrate.Migration, retired, noLongerOwed []string) []string {
	builds, findings, refusals := readLaterMigrations(set)
	for _, f := range findings {
		switch {
		case !f.listed:
			refusals = append(refusals, f.at+": "+f.text)
		case !slices.Contains(noLongerOwed, f.build.index):
			refusals = append(refusals, f.at+": "+f.text+"; "+listFirst)
		}
	}
	refusals = append(refusals, retirementRefusals(builds, retired, noLongerOwed, listFirst)...)
	return withoutRepeats(refusals)
}

// ReleaseOrderRefusals names each retirement (an entry of retired that a marked build declares),
// and each table rename, set schema, column rename, column drop and re-creation of a dropped table's
// name of a marked build's index, that the previous release's list does not hold (every form
// MarkedBuildRefusals admits once the head lists it): the listing ships in a release of its own
// first. The release-order command calls it.
func ReleaseOrderRefusals(set []pgmigrate.Migration, retired, releasedNoLongerOwed []string) []string {
	builds, findings, _ := readLaterMigrations(set)
	var refusals []string
	for _, f := range findings {
		if f.listed && !slices.Contains(releasedNoLongerOwed, f.build.index) {
			refusals = append(refusals, f.at+": "+f.text+"; "+releaseFirst)
		}
	}
	refusals = append(refusals, retirementRefusals(builds, retired, releasedNoLongerOwed, releaseFirst)...)
	return withoutRepeats(refusals)
}

// retirementRefusals refuses each entry of retired that a build declares and list leaves out.
func retirementRefusals(builds []*markedBuild, retired, list []string, route string) []string {
	var refusals []string
	for _, entry := range retired {
		i := slices.IndexFunc(builds, func(b *markedBuild) bool { return b.index == entry })
		if i >= 0 && !slices.Contains(list, entry) {
			refusals = append(refusals, "store.RetiredIndexes: it retires the index "+builds[i].described()+"; "+route)
		}
	}
	return refusals
}

func withoutRepeats(refusals []string) []string {
	seen := make(map[string]bool, len(refusals))
	return slices.DeleteFunc(refusals, func(refusal string) bool {
		repeat := seen[refusal]
		seen[refusal] = true
		return repeat
	})
}

// markedBuild is a marked build of a set as libpg_query reads its statement.
type markedBuild struct {
	migration string // its file's name
	table     pgmigrate.RelationName
	name      string // the index's own name
	index     string // the index as the lists name it: its table's schema, a dot and its name
	unique    bool
	key       []string        // each column its key names
	columns   map[string]bool // each column its key, its include list and its predicate name
}

func (b *markedBuild) described() string {
	return fmt.Sprintf("%s (marked build %s)", b.index, b.migration)
}

// laterFinding is a change of a marked build's index by a later migration.
type laterFinding struct {
	at     string // the migration and its line
	build  *markedBuild
	text   string
	listed bool // admitted once a list of indexes no longer owed holds the index
}

// readLaterMigrations reads set's marked builds and each later migration's change of their indexes,
// as MarkedBuildRefusals says, with a refusal for each marked build it cannot read.
func readLaterMigrations(set []pgmigrate.Migration) (builds []*markedBuild, findings []laterFinding, unread []string) {
	ordered := slices.Clone(set)
	slices.SortStableFunc(ordered, func(a, b pgmigrate.Migration) int { return cmp.Compare(a.Version, b.Version) })
	readings := make([]*migrationReading, len(ordered))
	calls := callLookup{definers: map[string][]pgmigrate.Migration{}, lookups: map[lookupKey]func(pgmigrate.RelationName) []pgmigrate.CreateFunction{}}
	for i, m := range ordered {
		readings[i] = migrationReadings.get(m.SQL, readMigration)
		for _, d := range readings[i].definitions {
			calls.definers[d.name] = append(calls.definers[d.name], pgmigrate.Migration{Version: m.Version, Name: m.Name, SQL: d.sql})
		}
	}
	dropped := map[*markedBuild]bool{}
	var keys uniqueKeys
	defined := views{}
	for i, m := range ordered {
		reading := readings[i]
		j := judge{migration: m, builds: builds, dropped: dropped, calls: &calls, keys: &keys, views: defined}
		if len(builds) > 0 && !laterMigrationExceptions[m.Version] {
			j.read(reading)
			findings = append(findings, j.findings...)
		} else {
			for _, s := range reading.statements {
				j.past(s)
			}
		}
		if !m.NonTransactional {
			continue
		}
		switch {
		case reading.parseErr != nil:
			unread = append(unread, fmt.Sprintf("%s: libpg_query cannot read its marked statement (%v), so no rule can keep later migrations off its index", m.Name, reading.parseErr))
		case reading.build != nil:
			b := *reading.build
			b.migration = m.Name
			builds = append(builds, &b)
		}
	}
	return builds, findings, unread
}

// callLookup finds, for a call of a migration, the functions the migrations before it define, as
// pgmigrate.DefinedBelow finds them in the set, the lookup pgmigrate.CheckAdded uses. It gives
// DefinedBelow only the statements that define a function of the called name, each as a migration
// of its own with its migration's version and name: DefinedBelow reads the text of each migration
// it is given, and the rest define nothing it could answer for that name.
type callLookup struct {
	definers map[string][]pgmigrate.Migration // each function's name, and the statements that define one of it, in version order
	lookups  map[lookupKey]func(pgmigrate.RelationName) []pgmigrate.CreateFunction
}

// lookupKey is a called name and how many of its definers stand below the calling migration.
type lookupKey struct {
	name  string
	below int
}

// define is DefinedBelow(set, version) for call.
func (c *callLookup) define(call pgmigrate.RelationName, version int) []pgmigrate.CreateFunction {
	defining := c.definers[call.Name]
	below := slices.IndexFunc(defining, func(m pgmigrate.Migration) bool { return m.Version >= version })
	if below < 0 {
		below = len(defining)
	}
	if below == 0 {
		return nil
	}
	key := lookupKey{call.Name, below}
	lookup, ok := c.lookups[key]
	if !ok {
		lookup = pgmigrate.DefinedBelow(defining[:below], version)
		c.lookups[key] = lookup
	}
	return lookup(call)
}

// judge reads one migration against the marked builds before it.
type judge struct {
	migration pgmigrate.Migration
	builds    []*markedBuild
	dropped   map[*markedBuild]bool // the builds whose table a statement since the build dropped
	calls     *callLookup
	keys      *uniqueKeys // the keys a foreign key may reference, as the statements so far leave them
	views     views       // the views the statements so far leave
	findings  []laterFinding
}

func (j *judge) at(line int) string {
	return fmt.Sprintf("%s line %d", j.migration.Name, line)
}

// unconditional adds a finding for every build that no list admits.
func (j *judge) unconditional(line int, text func(b *markedBuild) string) {
	for _, b := range j.builds {
		j.findings = append(j.findings, laterFinding{at: j.at(line), build: b, text: text(b)})
	}
}

// cannotTell adds, for every build, the finding that reason keeps the rule from reading the line.
func (j *judge) cannotTell(line int, reason string) {
	j.unconditional(line, func(b *markedBuild) string {
		return fmt.Sprintf("%s, so no check can tell whether it changes the index %s or its table", reason, b.described())
	})
}

func (j *judge) read(reading *migrationReading) {
	if reading.parseErr != nil {
		j.cannotTell(1, fmt.Sprintf("libpg_query cannot parse it (%v)", reading.parseErr))
		return
	}
	for _, s := range reading.statements {
		j.part(s.scan, s.base, false)
		for _, problem := range s.problems {
			j.cannotTell(s.line, problem)
		}
		bodies, problems := j.follow(s.calls)
		for _, body := range bodies {
			j.part(textScans.get(body, readTextScan), s.line, true)
		}
		for _, problem := range problems {
			j.cannotTell(s.line, problem)
		}
		j.past(s)
	}
}

// past moves the keys and the views past s.
func (j *judge) past(s statementReading) {
	j.keys.apply(s.keys, j.migration.NonTransactional)
	j.views.apply(s.views)
}

// follow reads the body of each function calls names that a migration before this one defines,
// and of each function those bodies call (pgmigrate.FollowCalls), and answers each body's text and
// why the statement reader leaves the rule unable to tell what one changes.
func (j *judge) follow(calls []pgmigrate.RelationName) (bodies, problems []string) {
	type identity struct{ schema, name, args string }
	kept := map[identity]bool{}
	define := func(call pgmigrate.RelationName) []pgmigrate.CreateFunction {
		found := j.calls.define(call, j.migration.Version)
		for _, f := range found {
			if key := (identity{f.Name.Schema, f.Name.Name, f.Args}); !kept[key] {
				kept[key] = true
				bodies = append(bodies, f.Body)
			}
		}
		return found
	}
	followed, err := pgmigrate.FollowCalls(calls, define)
	if err != nil {
		problems = append(problems, err.Error())
	}
	for _, st := range followed {
		if problem := typedProblem(st.Statement); problem != "" {
			problems = append(problems, fmt.Sprintf("the body of %s, which it calls: %s", relationText(st.Function), problem))
		}
	}
	return bodies, problems
}

// part judges what scan read of a text that starts on base, every line of it base where fixed.
func (j *judge) part(scan textScan, base int, fixed bool) {
	line := func(relative int) int {
		if fixed {
			return base
		}
		return base + relative
	}
	for _, b := range j.builds {
		if at, ok := scan.names[b.name]; ok {
			j.findings = append(j.findings, laterFinding{at: j.at(line(at)), build: b,
				text: fmt.Sprintf("it names the index %s, which a later migration drops or changes only by retiring it (store.RetiredIndexes)", b.described())})
		}
	}
	for _, p := range scan.problems {
		j.cannotTell(line(p.line), p.reason)
	}
	for _, f := range scan.forms {
		for _, b := range j.builds {
			if text, listed, ok := j.form(f, b); ok {
				j.findings = append(j.findings, laterFinding{at: j.at(line(f.line)), build: b, text: text, listed: listed})
			}
		}
	}
}

// form judges f against b: what it does to b's index, and whether a list of indexes no longer owed
// admits it; ok is false for a form that leaves b's index alone.
func (j *judge) form(f form, b *markedBuild) (text string, listed, ok bool) {
	on := f.relation.Same(b.table)
	switch f.kind {
	case moveForm:
		switch {
		case on:
			return fmt.Sprintf("it renames or moves %s, the table of the index %s", relationText(f.relation), b.described()), true, true
		case j.dropped[b] && f.to.Same(b.table):
			return remade(f.to, b), true, true
		}
	case renameColumnForm, dropColumnForm:
		verb := "renames"
		if f.kind == dropColumnForm {
			verb = "drops"
		}
		switch {
		case on && f.placeholder:
			return fmt.Sprintf("a placeholder of an execute template names the column it %s on %s, the table of the index %s", verb, relationText(f.relation), b.described()), false, true
		case on && b.columns[f.column]:
			return fmt.Sprintf("it %s the column %s of %s, which the index %s names", verb, f.column, relationText(f.relation), b.described()), true, true
		}
	case dropTableForm:
		if on {
			j.dropped[b] = true
		}
	case createTableForm:
		if on && j.dropped[b] {
			return remade(f.relation, b), true, true
		}
	case upsertForm:
		if !b.unique {
			break
		}
		for _, r := range j.views.reached(reach{table: f.relation, columns: f.columns, anyTarget: f.anyTarget}, map[pgmigrate.RelationName]bool{}) {
			if !r.table.Same(b.table) {
				continue
			}
			into := relationText(f.relation)
			if r.table != f.relation {
				into = fmt.Sprintf("the view %s, which may reach %s,", into, relationText(r.table))
			}
			switch {
			case r.anyTarget:
				return fmt.Sprintf("its insert … on conflict on %s relies on the unique index %s%s", into, b.described(), reliesOnValid), false, true
			case covers(r.columns, b.key) && !j.keys.holds(r.table, r.columns, j.builds):
				return fmt.Sprintf("its insert … on conflict (%s) on %s has a target only the unique index %s covers: PostgreSQL infers no arbiter from an index that is not valid, so the statement fails (SQLSTATE 42P10) while the index is owed, and a store task runs it once the index is valid, never a migration",
					strings.Join(f.columns, ", "), into, b.described()), false, true
			}
		}
	case referenceForm:
		if on && b.unique && covers(f.columns, b.key) && !j.keys.holds(f.relation, f.columns, j.builds) {
			return fmt.Sprintf("its foreign key references the key (%s) of %s, which only the unique index %s covers: PostgreSQL takes no index that is not valid as a foreign key's target, and the index is not valid while it is owed, so a store task adds such a foreign key once the index is valid, never a migration",
				strings.Join(f.columns, ", "), relationText(f.relation), b.described()), false, true
		}
	}
	return "", false, false
}

// reliesOnValid ends the refusal of a statement that relies on a unique build's key.
const reliesOnValid = ", which is not valid while it is owed: code relies on such an index only once the catalog reads it valid, and keeps its earlier path until then"

func remade(table pgmigrate.RelationName, b *markedBuild) string {
	return fmt.Sprintf("it makes a table %s again after a statement dropped it, and the index %s would then be owed on a table no build declared it for", relationText(table), b.described())
}

// views is the views a set's statements have defined so far, by name.
type views map[pgmigrate.RelationName]view

// view is a view as an insert into it reaches a table. A view whose query selects from one
// relation, with no set operation and no with, reaches that relation (table): each of its own
// columns reads the columns of table its expression names (columns, nil where the rule cannot tell),
// and, where rest says so, a column it does not list is table's own of that name. Any other view
// may reach each relation its query names (others).
type view struct {
	table   pgmigrate.RelationName
	columns map[string][]string
	rest    bool
	others  []pgmigrate.RelationName
}

// reach is a relation an insert … on conflict may write, with its conflict target's columns there,
// or anyTarget where it names none or the rule cannot tell which columns of the relation it names.
type reach struct {
	table     pgmigrate.RelationName
	columns   []string
	anyTarget bool
}

// reached is each relation an insert … on conflict into r.table may write: r itself where no view
// of vs bears its name, else each relation the view reaches, through each view it reaches in turn,
// since PostgreSQL infers an updatable view's arbiter on the view's table. path holds the views the
// walk stands in, so a cycle of names ends.
func (vs views) reached(r reach, path map[pgmigrate.RelationName]bool) []reach {
	v, ok := vs[r.table]
	if !ok || path[r.table] {
		return []reach{r}
	}
	path[r.table] = true
	defer delete(path, r.table)
	if !v.table.Known() {
		var all []reach
		for _, other := range v.others {
			all = append(all, vs.reached(reach{table: other, anyTarget: true}, path)...)
		}
		return all
	}
	next := reach{table: v.table, anyTarget: r.anyTarget}
	if !r.anyTarget {
		next.columns, ok = v.read(r.columns)
		next.anyTarget = !ok
	}
	return vs.reached(next, path)
}

// read is the columns of v's table that v's columns names read, or false where the rule cannot tell
// for one of them.
func (v view) read(names []string) ([]string, bool) {
	if v.columns == nil {
		return nil, false
	}
	var read []string
	for _, name := range names {
		switch columns, ok := v.columns[name]; {
		case ok:
			read = append(read, columns...)
		case v.rest:
			read = append(read, name)
		default:
			return nil, false
		}
	}
	return read, true
}

// viewChange is what a statement does to a name that may be a view's: it defines or replaces a
// view under name (defined), drops the view (gone), renames the relation (to), or renames a column
// of it (column).
type viewChange struct {
	name    pgmigrate.RelationName
	defined *view
	gone    bool
	to      pgmigrate.RelationName
	column  bool
}

// apply moves vs past a statement whose changes are changes.
func (vs views) apply(changes []viewChange) {
	for _, c := range changes {
		v, known := vs[c.name]
		switch {
		case c.defined != nil:
			vs[c.name] = *c.defined
		case !known:
		case c.gone:
			delete(vs, c.name)
		case c.to.Known():
			delete(vs, c.name)
			vs[c.to] = v
		case c.column:
			v.columns = nil
			vs[c.name] = v
		}
	}
}

// covers says whether names holds every column of a non-empty key.
func covers(names, key []string) bool {
	if len(key) == 0 {
		return false
	}
	for _, column := range key {
		if !slices.Contains(names, column) {
			return false
		}
	}
	return true
}

func relationText(n pgmigrate.RelationName) string {
	if n.Schema != "" {
		return n.Schema + "." + n.Name
	}
	return n.Name
}

// typedProblem is why the statement reader's reading of st leaves the rule unable to tell what it
// changes, or "": SQL it cannot read, a constraint a placeholder stands for, which may reference or
// build any key, or an execute template's placeholder where an index or a table is named.
func typedProblem(st pgmigrate.Statement) string {
	switch st.(type) {
	case pgmigrate.DynamicSQL:
		return "it runs SQL that the statement reader cannot read (pgmigrate.DynamicSQL)"
	case pgmigrate.PlaceholderConstraint:
		return "an execute template's placeholder stands for a whole constraint (pgmigrate.PlaceholderConstraint)"
	}
	for _, n := range relationsOf(st) {
		if n.Placeholder != "" {
			return "a placeholder of an execute template names an index or a table"
		}
	}
	return ""
}

// relationsOf is each index or table st names.
func relationsOf(st pgmigrate.Statement) []pgmigrate.RelationName {
	switch s := st.(type) {
	case pgmigrate.TableStatement:
		return []pgmigrate.RelationName{s.Table}
	case pgmigrate.NoTable:
		switch s.DropKind {
		case pgmigrate.DropTable, pgmigrate.DropMaterializedView, pgmigrate.DropForeignTable:
			return s.Dropped
		}
	case pgmigrate.RenameColumn:
		return []pgmigrate.RelationName{s.Table}
	case pgmigrate.DropConstraint:
		return []pgmigrate.RelationName{s.Table}
	case pgmigrate.Truncate:
		return []pgmigrate.RelationName{s.Table}
	case pgmigrate.AlterIndexOther:
		return []pgmigrate.RelationName{s.Index}
	case pgmigrate.CreateTable:
		return []pgmigrate.RelationName{s.Table}
	case pgmigrate.RenameRelation:
		return []pgmigrate.RelationName{s.Relation, s.To}
	case pgmigrate.IndexBuildStatement:
		return []pgmigrate.RelationName{s.Table, s.Index}
	case pgmigrate.IndexDropStatement:
		return s.Indexes
	case pgmigrate.ReindexTable:
		return []pgmigrate.RelationName{s.Table}
	case pgmigrate.ReindexIndex:
		return []pgmigrate.RelationName{s.Index}
	case pgmigrate.ClusterTable:
		return []pgmigrate.RelationName{s.Table}
	case pgmigrate.AddIndexConstraint:
		return []pgmigrate.RelationName{s.Table}
	case pgmigrate.AddColumn:
		return []pgmigrate.RelationName{s.Table}
	case pgmigrate.AlterColumnType:
		return []pgmigrate.RelationName{s.Table}
	case pgmigrate.TableRewrite:
		return []pgmigrate.RelationName{s.Table}
	case pgmigrate.AttachPartition:
		return []pgmigrate.RelationName{s.Table, s.Partition}
	case pgmigrate.UnclassifiedAlter:
		return []pgmigrate.RelationName{s.Table}
	}
	return nil
}

// memo keeps a reading of each text, which the text alone decides, made once however many callers
// ask for it at once, so the rules read each migration of a set once per process however many sets
// they are given (the store's test gives one for each case, each the embedded set and a few files
// after it).
type memo[V any] struct{ readings sync.Map }

type memoEntry[V any] struct {
	once    sync.Once
	reading V
}

func (m *memo[V]) get(text string, read func(string) V) V {
	e, ok := m.readings.Load(text)
	if !ok {
		e, _ = m.readings.LoadOrStore(text, &memoEntry[V]{})
	}
	entry := e.(*memoEntry[V])
	entry.once.Do(func() { entry.reading = read(text) })
	return entry.reading
}

var (
	migrationReadings memo[*migrationReading]
	textScans         memo[textScan]
)

// migrationReading is what the rules read of a migration's text.
type migrationReading struct {
	parseErr    error
	build       *markedBuild // its index build, its migration's name left to the caller
	statements  []statementReading
	definitions []definition // none where the statement reader refuses a statement: PostgreSQL refuses the whole text then
}

// definition is a function or procedure a statement defines: its name and the statement's text.
type definition struct{ name, sql string }

// statementReading is what the rules read of one statement of a migration.
type statementReading struct {
	base     int // the line of the migration its text starts on
	line     int // the line its first token stands on
	scan     textScan
	problems []string // why the statement reader leaves the rule unable to tell what it changes
	calls    []pgmigrate.RelationName
	keys     keyChange
	views    []viewChange
}

// uniqueKey is a key PostgreSQL takes as a foreign key's target once its statement has run: a
// primary key, a unique constraint that is not deferrable, or a unique index, of columns alone and
// with no predicate, that a migration builds by name.
type uniqueKey struct {
	table   pgmigrate.RelationName
	columns []string // sorted
	index   string   // the index's name, for a unique index
	created bool     // written in its table's own create table
}

// keyChange is what one statement does to the unique keys: the keys its own text adds, and each
// table and index whose keys it may take away, its bodies' statements included.
type keyChange struct {
	added   []uniqueKey
	tables  []pgmigrate.RelationName // each table it drops, renames or moves, or drops or renames a column or drops a constraint of
	indexes []string                 // each index it drops or renames
}

// uniqueKeys is the unique keys a set's statements have made so far, in order.
type uniqueKeys []uniqueKey

// apply moves k past a statement whose change is c, in a migration marked where marked says: a
// marked migration's unique index is a marked build, not valid while it is owed.
func (k *uniqueKeys) apply(c keyChange, marked bool) {
	for _, key := range c.added {
		if key.index == "" || !marked {
			*k = append(*k, key)
		}
	}
	if len(c.tables) == 0 && len(c.indexes) == 0 {
		return
	}
	*k = slices.DeleteFunc(*k, func(key uniqueKey) bool {
		return slices.ContainsFunc(c.tables, func(table pgmigrate.RelationName) bool { return table.Same(key.table) }) ||
			key.index != "" && slices.Contains(c.indexes, key.index)
	})
}

// holds says whether a unique key of table is columns, in any order, that PostgreSQL takes as an
// arbiter or a foreign key's target while each build of builds is owed. A key that a marked unique
// build declares stays that build's whatever other unique key of the set also holds it, before or
// after the build, a waived plain unique build, unique constraint or primary key included: the
// guard can refuse that other key on a large table, and a superseded entry then leaves only the
// marked build. Only a primary key or unique constraint written in its table's own create table
// holds such a key, since the guard refuses no create table.
func (k uniqueKeys) holds(table pgmigrate.RelationName, columns []string, builds []*markedBuild) bool {
	sorted := slices.Sorted(slices.Values(columns))
	declared := slices.ContainsFunc(builds, func(b *markedBuild) bool {
		return b.unique && b.table.Same(table) && slices.Equal(slices.Sorted(slices.Values(b.key)), sorted)
	})
	return slices.ContainsFunc(k, func(key uniqueKey) bool {
		return key.table == table && slices.Equal(key.columns, sorted) && (key.created || !declared)
	})
}

// keyChangeOf reads what stmt, which the statement reader reads as statements, does to the unique
// keys: the keys a create table, an alter table's added constraint or column, or a create unique
// index adds, from libpg_query's tree, each read only where its statement surely makes it (no if
// not exists, no using index); and, from statements, each table a drop, a rename, a schema move, a
// drop or rename of a column or a drop of a constraint touches, and each index a drop or a rename
// names.
func keyChangeOf(stmt *pg_query.Node, statements []pgmigrate.Statement) keyChange {
	var c keyChange
	add := func(rv *pg_query.RangeVar, index string, columns []string) {
		if len(columns) > 0 {
			c.added = append(c.added, uniqueKey{table: rangeRelation(rv), columns: slices.Sorted(slices.Values(columns)), index: index})
		}
	}
	constraint := func(rv *pg_query.RangeVar, node *pg_query.Node, column string) {
		con := node.GetConstraint()
		if con == nil || con.GetIndexname() != "" || con.GetDeferrable() ||
			con.GetContype() != pg_query.ConstrType_CONSTR_PRIMARY && con.GetContype() != pg_query.ConstrType_CONSTR_UNIQUE {
			return
		}
		columns := []string{column}
		if column == "" {
			columns = nil
			for _, key := range con.GetKeys() {
				columns = append(columns, key.GetString_().GetSval())
			}
		}
		add(rv, "", columns)
	}
	columnDef := func(rv *pg_query.RangeVar, def *pg_query.ColumnDef) {
		for _, node := range def.GetConstraints() {
			constraint(rv, node, def.GetColname())
		}
	}
	switch n := stmt.GetNode().(type) {
	case *pg_query.Node_CreateStmt:
		if !n.CreateStmt.GetIfNotExists() {
			rv := n.CreateStmt.GetRelation()
			for _, elt := range n.CreateStmt.GetTableElts() {
				if def := elt.GetColumnDef(); def != nil {
					columnDef(rv, def)
				} else {
					constraint(rv, elt, "")
				}
			}
			for i := range c.added {
				c.added[i].created = true
			}
		}
	case *pg_query.Node_AlterTableStmt:
		if n.AlterTableStmt.GetObjtype() == pg_query.ObjectType_OBJECT_TABLE {
			rv := n.AlterTableStmt.GetRelation()
			for _, node := range n.AlterTableStmt.GetCmds() {
				switch cmd := node.GetAlterTableCmd(); cmd.GetSubtype() {
				case pg_query.AlterTableType_AT_AddConstraint:
					constraint(rv, cmd.GetDef(), "")
				case pg_query.AlterTableType_AT_AddColumn:
					columnDef(rv, cmd.GetDef().GetColumnDef())
				}
			}
		}
	case *pg_query.Node_IndexStmt:
		s := n.IndexStmt
		if s.GetUnique() && s.GetWhereClause() == nil && s.GetIdxname() != "" && !s.GetIfNotExists() {
			var columns []string
			for _, param := range s.GetIndexParams() {
				if param.GetIndexElem().GetName() == "" {
					return c
				}
				columns = append(columns, param.GetIndexElem().GetName())
			}
			add(s.GetRelation(), s.GetIdxname(), columns)
		}
	}
	for _, st := range statements {
		switch s := st.(type) {
		case pgmigrate.NoTable:
			if s.DropKind == pgmigrate.DropTable {
				c.tables = append(c.tables, s.Dropped...)
			}
		case pgmigrate.RenameRelation:
			c.tables = append(c.tables, s.Relation)
			c.indexes = append(c.indexes, s.Relation.Name)
		case pgmigrate.DropConstraint:
			c.tables = append(c.tables, s.Table)
		case pgmigrate.RenameColumn:
			c.tables = append(c.tables, s.Table)
		case pgmigrate.TableStatement:
			if s.DropsColumn {
				c.tables = append(c.tables, s.Table)
			}
		case pgmigrate.IndexDropStatement:
			for _, index := range s.Indexes {
				c.indexes = append(c.indexes, index.Name)
			}
		}
	}
	return c
}

// rangeRelation is rv's table as the statement reader keeps a name: a schema written public reads
// as empty.
func rangeRelation(rv *pg_query.RangeVar) pgmigrate.RelationName {
	table := pgmigrate.RelationName{Schema: rv.GetSchemaname(), Name: rv.GetRelname()}
	if table.Schema == "public" {
		table.Schema = ""
	}
	return table
}

func readMigration(sql string) *migrationReading {
	reading := &migrationReading{}
	tree, err := pgmigrate.ParseTree(sql)
	if err != nil {
		reading.parseErr = err
		return reading
	}
	line, at, refused := 1, 0, false
	for _, raw := range tree.GetStmts() {
		start, end := int(raw.GetStmtLocation()), len(sql)
		if n := int(raw.GetStmtLen()); n > 0 {
			end = start + n
		}
		if start < at || end > len(sql) || start > end {
			return &migrationReading{parseErr: fmt.Errorf("libpg_query places a statement at bytes %d to %d of %d", start, end, len(sql))}
		}
		line += strings.Count(sql[at:start], "\n")
		at = start
		text := sql[start:end]
		s := statementReading{base: line, scan: textScans.get(text, readTextScan)}
		s.line = line + s.scan.first
		if build := raw.GetStmt().GetIndexStmt(); build != nil && build.GetIdxname() != "" && reading.build == nil {
			reading.build = buildOf(build)
		}
		statements, err := pgmigrate.ReadStatements(text)
		if err != nil {
			s.problems = append(s.problems, fmt.Sprintf("the statement reader cannot read it (%v)", err))
			refused = true
		}
		for _, st := range statements {
			if f, ok := st.(pgmigrate.CreateFunction); ok && f.Name.Known() {
				reading.definitions = append(reading.definitions, definition{f.Name.Name, text})
			}
			if problem := typedProblem(st); problem != "" {
				s.problems = append(s.problems, problem)
			}
		}
		s.keys = keyChangeOf(raw.GetStmt(), statements)
		s.views = viewChangesOf(raw.GetStmt())
		if err == nil {
			if s.calls, err = pgmigrate.CalledNames(text); err != nil {
				s.problems = append(s.problems, fmt.Sprintf("the statement reader cannot read its calls (%v)", err))
			}
		}
		reading.statements = append(reading.statements, s)
	}
	if refused {
		reading.definitions = nil
	}
	return reading
}

// buildOf reads an index build's index, table and the columns it names.
func buildOf(stmt *pg_query.IndexStmt) *markedBuild {
	relation := stmt.GetRelation()
	b := &markedBuild{
		table:   pgmigrate.RelationName{Schema: relation.GetSchemaname(), Name: relation.GetRelname()},
		name:    stmt.GetIdxname(),
		unique:  stmt.GetUnique(),
		columns: map[string]bool{},
	}
	schema := "public"
	switch b.table.Schema {
	case "", "public":
		b.table.Schema = ""
	default:
		schema = b.table.Schema
	}
	b.index = schema + "." + b.name
	for _, param := range stmt.GetIndexParams() {
		key := map[string]bool{}
		if name := param.GetIndexElem().GetName(); name != "" {
			key[name] = true
		}
		columnsOf(param.GetIndexElem().GetExpr(), key)
		for column := range key {
			b.key = append(b.key, column)
			b.columns[column] = true
		}
	}
	for _, param := range stmt.GetIndexIncludingParams() {
		if name := param.GetIndexElem().GetName(); name != "" {
			b.columns[name] = true
		}
	}
	columnsOf(stmt.GetWhereClause(), b.columns)
	return b
}

// columnsOf adds to into the column each ColumnRef within node names.
func columnsOf(node *pg_query.Node, into map[string]bool) {
	walk(node, func(m protoreflect.Message) {
		if ref, ok := m.Interface().(*pg_query.ColumnRef); ok {
			if fields := ref.GetFields(); len(fields) > 0 {
				if name := fields[len(fields)-1].GetString_().GetSval(); name != "" {
					into[name] = true
				}
			}
		}
	})
}

// relationsWithin is each relation a RangeVar within node names.
func relationsWithin(node *pg_query.Node) []pgmigrate.RelationName {
	var names []pgmigrate.RelationName
	walk(node, func(m protoreflect.Message) {
		if rv, ok := m.Interface().(*pg_query.RangeVar); ok {
			names = append(names, rangeRelation(rv))
		}
	})
	return names
}

// walk calls each with node's message and with every message within it.
func walk(node *pg_query.Node, each func(protoreflect.Message)) {
	if node == nil {
		return
	}
	var visit func(protoreflect.Message)
	visit = func(m protoreflect.Message) {
		each(m)
		m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
			switch {
			case fd.IsList() && fd.Message() != nil:
				for i := range v.List().Len() {
					visit(v.List().Get(i).Message())
				}
			case fd.Message() != nil && !fd.IsMap():
				visit(v.Message())
			}
			return true
		})
	}
	visit(node.ProtoReflect())
}

// viewChangesOf reads what stmt does to the views a set defines: a create view, a drop view, and a
// rename of a relation or of a column of one, which PostgreSQL makes whatever the statement calls
// the relation. The guard and CheckAdded refuse a view's definition, drop or rename in a body or an
// execute at any size, so only a top-level statement changes a view.
func viewChangesOf(stmt *pg_query.Node) []viewChange {
	switch n := stmt.GetNode().(type) {
	case *pg_query.Node_ViewStmt:
		v := viewOf(n.ViewStmt)
		return []viewChange{{name: rangeRelation(n.ViewStmt.GetView()), defined: &v}}
	case *pg_query.Node_DropStmt:
		if n.DropStmt.GetRemoveType() != pg_query.ObjectType_OBJECT_VIEW {
			return nil
		}
		var changes []viewChange
		for _, object := range n.DropStmt.GetObjects() {
			changes = append(changes, viewChange{name: listRelation(object), gone: true})
		}
		return changes
	case *pg_query.Node_RenameStmt:
		s := n.RenameStmt
		if s.GetRelation() == nil {
			return nil
		}
		name := rangeRelation(s.GetRelation())
		switch s.GetRenameType() {
		case pg_query.ObjectType_OBJECT_COLUMN:
			return []viewChange{{name: name, column: true}}
		case pg_query.ObjectType_OBJECT_TABLE, pg_query.ObjectType_OBJECT_VIEW, pg_query.ObjectType_OBJECT_MATVIEW,
			pg_query.ObjectType_OBJECT_FOREIGN_TABLE, pg_query.ObjectType_OBJECT_INDEX, pg_query.ObjectType_OBJECT_SEQUENCE:
			return []viewChange{{name: name, to: pgmigrate.RelationName{Schema: name.Schema, Name: s.GetNewname()}}}
		}
	}
	return nil
}

// viewOf reads a view's query as an insert into the view reaches a table (view). A view that lists
// its own column names and selects * leaves its columns unknown: which of the table's columns each
// name takes depends on the table's column order.
func viewOf(stmt *pg_query.ViewStmt) view {
	sel := stmt.GetQuery().GetSelectStmt()
	from := sel.GetFromClause()
	if sel.GetOp() != pg_query.SetOperation_SETOP_NONE || sel.GetWithClause() != nil || len(from) != 1 || from[0].GetRangeVar() == nil {
		return view{others: relationsWithin(stmt.GetQuery())}
	}
	v := view{table: rangeRelation(from[0].GetRangeVar()), columns: map[string][]string{}}
	aliases := stmt.GetAliases()
	star, unnamed := false, false
	for k, target := range sel.GetTargetList() {
		value := target.GetResTarget().GetVal()
		fields := value.GetColumnRef().GetFields()
		name := target.GetResTarget().GetName()
		switch {
		case len(fields) > 0 && fields[len(fields)-1].GetAStar() != nil:
			if len(aliases) > 0 {
				return view{table: v.table}
			}
			star = true
			continue
		case k < len(aliases):
			name = aliases[k].GetString_().GetSval()
		case name == "" && len(fields) > 0:
			name = fields[len(fields)-1].GetString_().GetSval()
		}
		if name == "" {
			unnamed = true
			continue
		}
		read := map[string]bool{}
		columnsOf(value, read)
		v.columns[name] = slices.Sorted(maps.Keys(read))
	}
	// PostgreSQL names an expression with no alias by rules of its own, so a name the view does not
	// list may be such an expression's rather than the table's.
	v.rest = star && !unnamed
	return v
}

// listRelation is the relation a drop statement's object names, as rangeRelation reads one.
func listRelation(object *pg_query.Node) pgmigrate.RelationName {
	var parts []string
	for _, item := range object.GetList().GetItems() {
		parts = append(parts, item.GetString_().GetSval())
	}
	var name pgmigrate.RelationName
	if len(parts) > 0 {
		name.Name = parts[len(parts)-1]
	}
	if len(parts) > 1 && parts[len(parts)-2] != "public" {
		name.Schema = parts[len(parts)-2]
	}
	return name
}

// textScan is what the rules read of a text with PostgreSQL's scanner (pgmigrate.ScanSQL), each
// line counted from 0 at the text's first: every name token, the forms by which it acts on a
// relation, and why a part could not be read. It reads again the text of each do body, function
// body, execute literal and execute format template, at its line.
type textScan struct {
	first    int            // the line of its first token
	names    map[string]int // each name token as Postgres reads it, and the first line it stands on
	forms    []form
	problems []problem
}

type problem struct {
	line   int
	reason string
}

// formKind is the kind of a form.
type formKind int

const (
	moveForm         formKind = iota + 1 // a relation's rename or set schema, whatever the statement calls it
	renameColumnForm                     // a column's rename, whatever the statement calls the relation
	dropColumnForm                       // an alter table's drop of a column
	dropTableForm                        // a drop table
	createTableForm                      // a create table
	upsertForm                           // an insert … on conflict
	referenceForm                        // a references with its column list
)

// form is a statement's act on a relation that the rules judge.
type form struct {
	kind        formKind
	line        int
	relation    pgmigrate.RelationName
	to          pgmigrate.RelationName // moveForm: the relation's name after it
	column      string                 // renameColumnForm, dropColumnForm
	placeholder bool                   // renameColumnForm, dropColumnForm: an execute template's placeholder names the column
	columns     []string               // upsertForm: its conflict target's names; referenceForm: the referenced columns
	anyTarget   bool                   // upsertForm: its on conflict names no target
}

func readTextScan(sql string) textScan {
	scan := textScan{names: map[string]int{}}
	tokens, err := tokensOf(sql)
	if err != nil {
		scan.problems = append(scan.problems, problem{0, fmt.Sprintf("PostgreSQL's scanner cannot read a text of it (%v)", err)})
		return scan
	}
	if len(tokens) > 0 {
		scan.first = tokens[0].line
	}
	for i, t := range tokens {
		if _, seen := scan.names[t.word]; t.name && !seen {
			scan.names[t.word] = t.line
		}
		if readsAgain(tokens, i) {
			scan.add(textScans.get(stringValue(sql[t.start:t.end]), readTextScan), t.line)
		}
		scan.forms = append(scan.forms, formsAt(tokens, i)...)
	}
	return scan
}

// add adds inner, read from a text that starts on line, to s.
func (s *textScan) add(inner textScan, line int) {
	for name, at := range inner.names {
		if seen, ok := s.names[name]; !ok || line+at < seen {
			s.names[name] = line + at
		}
	}
	for _, f := range inner.forms {
		f.line += line
		s.forms = append(s.forms, f)
	}
	for _, p := range inner.problems {
		s.problems = append(s.problems, problem{line + p.line, p.reason})
	}
}

// mentionToken is a significant token of a text: neither space nor a comment.
type mentionToken struct {
	kind       pg_query.Token
	word       string // a name as Postgres reads it, a keyword in lower case, else the token's text
	keyword    bool   // an unquoted keyword
	name       bool   // an identifier or a keyword, which may stand for a name
	start, end int
	line       int // counted from 0 at the text's first line
}

func tokensOf(sql string) ([]mentionToken, error) {
	scanned, err := pgmigrate.ScanSQL(sql)
	if err != nil {
		return nil, err
	}
	var tokens []mentionToken
	line, at := 0, 0
	for _, st := range scanned.GetTokens() {
		kind := st.GetToken()
		if kind == pg_query.Token_SQL_COMMENT || kind == pg_query.Token_C_COMMENT {
			continue
		}
		start, end := int(st.GetStart()), int(st.GetEnd())
		if start < at || end < start || end > len(sql) {
			return nil, fmt.Errorf("the scanner places a token at bytes %d to %d of %d", start, end, len(sql))
		}
		line += strings.Count(sql[at:start], "\n")
		at = start
		t := mentionToken{kind: kind, start: start, end: end, line: line, word: sql[start:end]}
		switch {
		case kind == pg_query.Token_IDENT:
			t.word, t.name = identifierValue(t.word), true
		case st.GetKeywordKind() != pg_query.KeywordKind_NO_KEYWORD:
			t.word, t.keyword, t.name = asciiLower(t.word), true, true
		}
		tokens = append(tokens, t)
	}
	return tokens, nil
}

// identifierValue is an identifier token as Postgres reads it: a quoted name as written, each
// doubled quote one, any other downcased; cut to 63 bytes on a character's boundary.
func identifierValue(text string) string {
	if strings.HasPrefix(text, `"`) {
		text = strings.ReplaceAll(text[1:len(text)-1], `""`, `"`)
	} else {
		text = asciiLower(text)
	}
	if len(text) > 63 {
		cut := 63
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		text = text[:cut]
	}
	return text
}

func asciiLower(s string) string {
	return strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, s)
}

// stringValue is the value of a string literal token: a dollar quote's body, or a quoted string's
// with each doubled quote one (an E'…' string's backslash escapes left as written).
func stringValue(text string) string {
	if text[0] == '$' {
		tag := text[:strings.IndexByte(text[1:], '$')+2]
		return text[len(tag) : len(text)-len(tag)]
	}
	if text[0] == 'e' || text[0] == 'E' {
		text = text[1:]
	}
	return strings.ReplaceAll(text[1:len(text)-1], "''", "'")
}

// readsAgain says whether tokens[i] is a string whose value is SQL the rules read: a do body, a
// function body, an execute's literal, or an execute format's template.
func readsAgain(tokens []mentionToken, i int) bool {
	if tokens[i].kind != pg_query.Token_SCONST {
		return false
	}
	switch {
	case isKeyword(tokens, i-1, "as"), isKeyword(tokens, i-1, "do"), isKeyword(tokens, i-1, "execute"):
		return true
	case isKeyword(tokens, i-3, "do", "language") && tokens[i-1].name:
		return true
	case isPunct(tokens, i-1, "(") && isName(tokens, i-2, "format"):
		return isKeyword(tokens, i-3, "execute") || isPunct(tokens, i-3, ".") && isKeyword(tokens, i-5, "execute")
	}
	return false
}

func isKeyword(tokens []mentionToken, i int, words ...string) bool {
	for k, word := range words {
		if i+k < 0 || i+k >= len(tokens) || !tokens[i+k].keyword || tokens[i+k].word != word {
			return false
		}
	}
	return true
}

func isName(tokens []mentionToken, i int, word string) bool {
	return i >= 0 && i < len(tokens) && tokens[i].name && tokens[i].word == word
}

func isPunct(tokens []mentionToken, i int, mark string) bool {
	return i >= 0 && i < len(tokens) && !tokens[i].name && tokens[i].word == mark
}

// isPlaceholder says whether tokens[i] is the % of an execute template's placeholder.
func isPlaceholder(tokens []mentionToken, i int) bool {
	return i >= 0 && i < len(tokens) && tokens[i].kind == pg_query.Token_ASCII_37
}

// relationAt reads the qualified name at tokens[i] as the statement reader keeps one
// (pgmigrate.RelationName): a name of three parts keeps the last two, and a schema written public
// reads as empty. ok is false where no name, or a placeholder, stands there.
func relationAt(tokens []mentionToken, i int) (name pgmigrate.RelationName, next int, ok bool) {
	var parts []string
	j := i
	for j < len(tokens) && tokens[j].name {
		parts = append(parts, tokens[j].word)
		j++
		if !isPunct(tokens, j, ".") || j+1 >= len(tokens) || !tokens[j+1].name {
			break
		}
		j++
	}
	if len(parts) == 0 {
		return pgmigrate.RelationName{}, i, false
	}
	name.Name = parts[len(parts)-1]
	if len(parts) > 1 && parts[len(parts)-2] != "public" {
		name.Schema = parts[len(parts)-2]
	}
	return name, j, true
}

// columnAt reads the column named at tokens[i], or whether a placeholder names it.
func columnAt(tokens []mentionToken, i int) (column string, placeholder bool) {
	switch {
	case isPlaceholder(tokens, i):
		return "", true
	case i < len(tokens) && tokens[i].name:
		return tokens[i].word, false
	}
	return "", false
}

// formsAt reads the forms of the statement whose head stands at tokens[i].
func formsAt(tokens []mentionToken, i int) []form {
	switch {
	case isKeyword(tokens, i, "alter"):
		return alterForms(tokens, i)
	case isKeyword(tokens, i, "drop"):
		return dropTableForms(tokens, i)
	case isKeyword(tokens, i, "create"):
		return createTableForms(tokens, i)
	case isKeyword(tokens, i, "insert", "into"):
		return upsertForms(tokens, i)
	case isKeyword(tokens, i, "references"):
		relation, j, ok := relationAt(tokens, i+1)
		if ok && isPunct(tokens, j, "(") {
			return []form{{kind: referenceForm, line: tokens[i].line, relation: relation, columns: namesWithin(tokens, j)}}
		}
	}
	return nil
}

// alterForms reads an alter table, index, view, materialized view, foreign table or sequence: a
// rename or a set schema of the relation, a rename of a column, and each drop of a column among its
// subcommands. PostgreSQL renames a table and its columns whatever the statement calls the relation.
func alterForms(tokens []mentionToken, i int) []form {
	j := i + 1
	switch {
	case isKeyword(tokens, j, "table"), isKeyword(tokens, j, "index"), isKeyword(tokens, j, "view"), isKeyword(tokens, j, "sequence"):
		j++
	case isKeyword(tokens, j, "materialized", "view"), isKeyword(tokens, j, "foreign", "table"):
		j += 2
	default:
		return nil
	}
	if isKeyword(tokens, j, "if", "exists") {
		j += 2
	}
	if isKeyword(tokens, j, "only") {
		j++
	}
	relation, j, ok := relationAt(tokens, j)
	if !ok {
		return nil
	}
	if isPunct(tokens, j, "*") {
		j++
	}
	line := tokens[i].line
	switch {
	case isKeyword(tokens, j, "rename", "to"):
		to, _, _ := relationAt(tokens, j+2)
		return []form{{kind: moveForm, line: line, relation: relation, to: pgmigrate.RelationName{Schema: relation.Schema, Name: to.Name}}}
	case isKeyword(tokens, j, "set", "schema"):
		to := pgmigrate.RelationName{Name: relation.Name}
		if j+2 < len(tokens) && tokens[j+2].name && tokens[j+2].word != "public" {
			to.Schema = tokens[j+2].word
		}
		return []form{{kind: moveForm, line: line, relation: relation, to: to}}
	case isKeyword(tokens, j, "rename", "constraint"):
		return nil
	case isKeyword(tokens, j, "rename"):
		k := j + 1
		if isKeyword(tokens, k, "column") {
			k++
		}
		column, placeholder := columnAt(tokens, k)
		return []form{{kind: renameColumnForm, line: line, relation: relation, column: column, placeholder: placeholder}}
	}
	var forms []form
	for _, item := range subcommandStarts(tokens, j) {
		if !isKeyword(tokens, item, "drop") || isKeyword(tokens, item+1, "constraint") {
			continue
		}
		k := item + 1
		if isKeyword(tokens, k, "column") {
			k++
		}
		if isKeyword(tokens, k, "if", "exists") {
			k += 2
		}
		column, placeholder := columnAt(tokens, k)
		forms = append(forms, form{kind: dropColumnForm, line: tokens[item].line, relation: relation, column: column, placeholder: placeholder})
	}
	return forms
}

// subcommandStarts is the index of the first token of each comma-separated item from tokens[from]
// to the end of its statement.
func subcommandStarts(tokens []mentionToken, from int) []int {
	starts := []int{from}
	depth := 0
	for k := from; k < len(tokens); k++ {
		switch {
		case isPunct(tokens, k, "("), isPunct(tokens, k, "["):
			depth++
		case isPunct(tokens, k, ")"), isPunct(tokens, k, "]"):
			if depth--; depth < 0 {
				return starts
			}
		case depth == 0 && isPunct(tokens, k, ";"):
			return starts
		case depth == 0 && isPunct(tokens, k, ","):
			starts = append(starts, k+1)
		}
	}
	return starts
}

// dropTableForms reads a drop table or drop foreign table of each table it names.
func dropTableForms(tokens []mentionToken, i int) []form {
	j := i + 1
	switch {
	case isKeyword(tokens, j, "table"):
		j++
	case isKeyword(tokens, j, "foreign", "table"):
		j += 2
	default:
		return nil
	}
	if isKeyword(tokens, j, "if", "exists") {
		j += 2
	}
	var forms []form
	for {
		relation, next, ok := relationAt(tokens, j)
		if !ok {
			return forms
		}
		forms = append(forms, form{kind: dropTableForm, line: tokens[i].line, relation: relation})
		if !isPunct(tokens, next, ",") {
			return forms
		}
		j = next + 1
	}
}

// createTableForms reads a create [global | local] [temporary | temp | unlogged] [foreign] table.
func createTableForms(tokens []mentionToken, i int) []form {
	j := i + 1
	if isKeyword(tokens, j, "global") || isKeyword(tokens, j, "local") {
		j++
	}
	if isKeyword(tokens, j, "temporary") || isKeyword(tokens, j, "temp") || isKeyword(tokens, j, "unlogged") {
		j++
	}
	if isKeyword(tokens, j, "foreign") {
		j++
	}
	if !isKeyword(tokens, j, "table") {
		return nil
	}
	j++
	if isKeyword(tokens, j, "if", "not", "exists") {
		j += 3
	}
	relation, _, ok := relationAt(tokens, j)
	if !ok {
		return nil
	}
	return []form{{kind: createTableForm, line: tokens[i].line, relation: relation}}
}

// upsertForms reads the on conflict of an insert into, outside parentheses, to its statement's end:
// its target's names, or that it names none; on constraint names a constraint, never a marked
// build's index.
func upsertForms(tokens []mentionToken, i int) []form {
	relation, j, ok := relationAt(tokens, i+2)
	if !ok {
		return nil
	}
	depth := 0
	for k := j; k < len(tokens); k++ {
		switch {
		case isPunct(tokens, k, "("), isPunct(tokens, k, "["):
			depth++
		case isPunct(tokens, k, ")"), isPunct(tokens, k, "]"):
			if depth--; depth < 0 {
				return nil
			}
		case depth == 0 && isPunct(tokens, k, ";"):
			return nil
		case depth == 0 && isKeyword(tokens, k, "on", "conflict"):
			upsert := form{kind: upsertForm, line: tokens[i].line, relation: relation}
			switch {
			case isPunct(tokens, k+2, "("):
				upsert.columns = namesWithin(tokens, k+2)
			case isKeyword(tokens, k+2, "on", "constraint"):
				return nil
			default:
				upsert.anyTarget = true
			}
			return []form{upsert}
		}
	}
	return nil
}

// namesWithin is each name inside the parentheses that open at tokens[open] but a function's.
func namesWithin(tokens []mentionToken, open int) []string {
	var names []string
	depth := 0
	for k := open; k < len(tokens); k++ {
		switch {
		case isPunct(tokens, k, "("):
			depth++
		case isPunct(tokens, k, ")"):
			if depth--; depth == 0 {
				return names
			}
		case tokens[k].name && !isPunct(tokens, k+1, "("):
			names = append(names, tokens[k].word)
		}
	}
	return names
}
