package store

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// A marked build whose table is large is owed: the runner records it and a background job builds
// it, while the release before may still serve and build its own owed set. Each reads the owed set
// by the index's name and its table, so a later migration that changes the index, renames or moves
// its table, renames or drops a column its statement names, or makes its dropped table again would
// leave an owed build that no release declares, or none at all. The store's test of later
// migrations refuses such a migration, from the catalog of a database on which each marked build is
// owed, unless the list of indexes no longer owed holds the index; ReleaseOrderRefusals, which runs
// with no database, holds each change that list admits to the release after one that lists the
// index. It reads with the statement reader, never with libpg_query.

// owedBefore says whether b's index is owed before the migration of version runs: b's migration
// comes before it, neither retired nor noLongerOwed lists the index, and no migration between the
// two drops it (markedBuild.droppedBy).
func owedBefore(b *markedBuild, version int, retired, noLongerOwed []string) bool {
	return b.Version < version && (b.droppedBy == 0 || b.droppedBy >= version) && !slices.Contains(retired, b.index) && !slices.Contains(noLongerOwed, b.index)
}

// owedAt is each of builds whose index is owed before the migration of version runs (owedBefore).
func owedAt(builds []*markedBuild, version int, retired, noLongerOwed []string) []*markedBuild {
	return slices.DeleteFunc(slices.Clone(builds), func(b *markedBuild) bool { return !owedBefore(b, version, retired, noLongerOwed) })
}

// laterMigrationExceptions are the landed migrations that drop a marked build's index other than by
// its retirement: the embeddings window's transactional drops (20261124011837, 20261124011838) and
// the two marked drops (20261207080201, 20261211125128). The owed set leaves out each index they
// drop.
var laterMigrationExceptions = map[int]bool{20261124011837: true, 20261124011838: true, 20261207080201: true, 20261211125128: true}

// releaseFirst is the route ReleaseOrderRefusals gives.
const releaseFirst = "the previous release does not list the index as no longer owed, and the listing ships in a release of its own first"

// ReleaseOrderRefusals names each change of a marked build's index that a list of indexes no longer
// owed admits and that releasedNoLongerOwed, the previous release's list, does not hold: a
// retirement (an entry of retired that a marked build declares); a rename or schema move of the
// build's table, whatever the statement calls the relation; a rename or drop of a column the
// build's statement names; a table made under the table's name, created or renamed to it, after a
// statement that dropped it; and a drop, rename, alter index, reindex, cluster … using or using
// index whose written target is the index. It judges each migration after the build where the
// index is owed before it runs (owedBefore), but a baseline and the four landed drops
// (laterMigrationExceptions): its do bodies, the bodies of the functions it defines and of each
// function it calls that an earlier migration defines (pgmigrate.DefinedBelow, followed by
// pgmigrate.FollowCalls). The listing ships in a release of its own first, since the release before
// may still serve and build or report each index its own set owes. The release-order command calls
// it.
func ReleaseOrderRefusals(set []pgmigrate.Migration, retired, releasedNoLongerOwed []string) []string {
	ordered := inVersionOrder(set)
	builds := markedBuildsOf(ordered)
	calls := newCallLookup(ordered)
	dropped := map[*markedBuild]bool{}
	var refusals []string
	for _, m := range ordered {
		if m.Baseline != nil || laterMigrationExceptions[m.Version] {
			continue
		}
		owed := owedAt(builds, m.Version, retired, releasedNoLongerOwed)
		if len(owed) == 0 {
			continue
		}
		judge := func(line int, st pgmigrate.Statement, where string) {
			for _, b := range owed {
				if text, ok := releaseOrderForm(st, b, dropped); ok {
					refusals = append(refusals, fmt.Sprintf("%s line %d: %s%s; %s", m.Name, line, where, text, releaseFirst))
				}
			}
		}
		for _, piece := range readLater(m.SQL).pieces {
			for _, st := range piece.statements {
				judge(st.line, st.statement, "")
			}
			followed, _ := calls.follow(piece.calls, m.Version)
			for _, st := range followed {
				judge(piece.line, st, "the body of a function it calls: ")
			}
		}
	}
	refusals = append(refusals, retirementRefusals(builds, retired, releasedNoLongerOwed, releaseFirst)...)
	return withoutRepeats(refusals)
}

// releaseOrderForm is what st does to b's index of the forms ReleaseOrderRefusals names, with dropped
// moved past st, and whether st is one.
func releaseOrderForm(st pgmigrate.Statement, b *markedBuild, dropped map[*markedBuild]bool) (string, bool) {
	for _, target := range writtenIndexTargets(st) {
		if b.named(target.name) {
			return target.what + " the index " + b.described(), true
		}
	}
	switch s := st.(type) {
	case pgmigrate.RenameRelation:
		switch {
		case s.Relation.Same(b.table):
			return fmt.Sprintf("it renames or moves %s, the table of the index %s", s.Relation.String(), b.described()), true
		case dropped[b] && s.To.Same(b.table):
			return remade(s.To, b), true
		}
	case pgmigrate.RenameColumn:
		if s.Table.Same(b.table) && b.columns[s.From] {
			return fmt.Sprintf("it renames the column %s of %s, which the index %s names", s.From, s.Table.String(), b.described()), true
		}
	case pgmigrate.TableStatement:
		if s.DropsColumn && s.Table.Same(b.table) && b.columns[s.Column] {
			return fmt.Sprintf("it drops the column %s of %s, which the index %s names", s.Column, s.Table.String(), b.described()), true
		}
	case pgmigrate.NoTable:
		if (s.DropKind == pgmigrate.DropTable || s.DropKind == pgmigrate.DropForeignTable) && slices.ContainsFunc(s.Dropped, b.table.Same) {
			dropped[b] = true
		}
	case pgmigrate.CreateTable:
		if dropped[b] && s.Table.Same(b.table) {
			return remade(s.Table, b), true
		}
	}
	return "", false
}

func remade(table pgmigrate.RelationName, b *markedBuild) string {
	return fmt.Sprintf("it makes a table %s again after a statement dropped it, and the index %s would then be owed on a table no build declared it for", table.String(), b.described())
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

func inVersionOrder(set []pgmigrate.Migration) []pgmigrate.Migration {
	ordered := slices.Clone(set)
	slices.SortStableFunc(ordered, func(a, b pgmigrate.Migration) int { return cmp.Compare(a.Version, b.Version) })
	return ordered
}

// markedBuild is a marked build of a set (indexBuildOf), with each name its statement writes after
// its table's (pgmigrate.IndexBuildStatement.Names): its key's and include list's columns and its
// predicate's, with whatever function, operator class or keyword stands among them, so a column it
// names is never left out.
type markedBuild struct {
	OwableIndex
	table   pgmigrate.RelationName // as the statement reader keeps a name: public reads as empty
	index   string                 // the index as the lists name it: its table's schema, a dot and its name
	columns map[string]bool
	// droppedBy is the version of the first later migration of the set that drops the index
	// (indexReadings), 0 where none does. A baseline drops nothing here: it runs only on a database
	// that records no version (pgmigrate.PlanRun), never on one where the build is owed.
	droppedBy int
}

func (b *markedBuild) described() string {
	return fmt.Sprintf("%s (marked build %s)", b.index, b.Migration)
}

// named says whether n, a name as the statement reader keeps it, is b's index.
func (b *markedBuild) named(n pgmigrate.RelationName) bool {
	return n.Known() && n.Name == b.Index && cmp.Or(n.Schema, migrationSchema) == b.Schema
}

// markedBuildsOf is each marked build of ordered, a set in version order, in that order.
func markedBuildsOf(ordered []pgmigrate.Migration) []*markedBuild {
	var builds []*markedBuild
	for _, m := range ordered {
		if m.Baseline != nil {
			continue
		}
		reading := indexReadings.get(m.SQL, readIndexes)
		for _, b := range builds {
			if b.droppedBy == 0 && slices.ContainsFunc(reading.drops, b.named) {
				b.droppedBy = m.Version
			}
		}
		index, ok := indexBuildOf(m)
		if !ok {
			continue
		}
		table := pgmigrate.RelationName{Name: index.Table}
		if index.Schema != migrationSchema {
			table.Schema = index.Schema
		}
		columns := make(map[string]bool, len(reading.build.Names))
		for _, name := range reading.build.Names {
			columns[name] = true
		}
		builds = append(builds, &markedBuild{OwableIndex: index, table: table, index: index.qualified(), columns: columns})
	}
	return builds
}

// laterReading is each top-level statement of a migration's text (laterPiece). A top-level
// statement the reader cannot read gives nothing: the guard and CI refuse it at any size.
type laterReading struct {
	pieces []laterPiece
}

// laterPiece is a top-level statement of a migration: its line, its text, each statement it runs,
// its do bodies' and the bodies' of the functions it defines included, the names it calls, and each
// of those statements that pgmigrate.Overloads reads, each definition of a function or procedure of
// a known name and each statement that moves a type name (pgmigrate.MovedTypes), none where the
// statement reader cannot read a statement of the migration, since PostgreSQL refuses the whole
// text then.
type laterPiece struct {
	line       int
	text       string
	statements []laterStatement
	calls      []pgmigrate.RelationName
	overloads  []pgmigrate.Statement
}

// laterStatement is a statement a piece runs and the line of the migration it stands on: the
// piece's own where a function's body or a body written in a '…' or E'…' literal holds it
// (pgmigrate.Placed.At).
type laterStatement struct {
	line      int
	statement pgmigrate.Statement
}

// indexTarget is an index a statement writes as its target, and what the statement does to it.
type indexTarget struct {
	name pgmigrate.RelationName
	what string
}

// laterReadings keeps each text's laterReading, read once per process however many sets name it.
var laterReadings memo[*laterReading]

func readLater(sql string) *laterReading {
	return laterReadings.get(sql, readLaterText)
}

func readLaterText(sql string) *laterReading {
	reading := &laterReading{}
	read, err := pgmigrate.ReadPieces(sql)
	if err != nil {
		reading.pieces = []laterPiece{{line: 1, text: sql}}
		return reading
	}
	unread := slices.ContainsFunc(read.Pieces, func(p pgmigrate.Piece) bool { return p.Err != nil })
	for _, piece := range read.Pieces {
		line := lineAt(sql, piece.Start)
		later := laterPiece{line: line, text: piece.Text, calls: piece.Calls}
		for _, placed := range piece.Placed {
			at := line
			if placed.At >= 0 {
				at = lineAt(sql, piece.Start+placed.At)
			}
			later.statements = append(later.statements, laterStatement{line: at, statement: placed.Statement})
			moved, anyName := pgmigrate.MovedTypes(placed.Statement)
			if f, ok := placed.Statement.(pgmigrate.CreateFunction); !unread && (ok && f.Name.Known() || len(moved) > 0 || anyName) {
				later.overloads = append(later.overloads, placed.Statement)
			}
		}
		reading.pieces = append(reading.pieces, later)
	}
	return reading
}

// lineAt is the line of sql, counted from 1, that byte offset stands on.
func lineAt(sql string, offset int) int {
	return 1 + strings.Count(sql[:offset], "\n")
}

// writtenIndexTargets is each index st writes as its target where st is a drop, a rename, an alter
// index, an alter table subcommand of a relation that may be an index (PostgreSQL's alter table
// spelling of alter index), a reindex, a cluster … using (or the older cluster <index> on) or a
// constraint's or a replica identity's using index of indexes named in its text. A rename of any
// relation counts, since the statement reader keeps no kind of the relation it renames, and so
// does an alter table's relation, which only the caller's name match tells from a table.
func writtenIndexTargets(st pgmigrate.Statement) []indexTarget {
	switch s := st.(type) {
	case pgmigrate.IndexDropStatement:
		targets := make([]indexTarget, len(s.Indexes))
		for i, index := range s.Indexes {
			targets[i] = indexTarget{name: index, what: "it drops"}
		}
		return targets
	case pgmigrate.RenameRelation:
		return []indexTarget{{name: s.Relation, what: "it renames or moves"}}
	case pgmigrate.AlterIndexOther:
		return []indexTarget{{name: s.Index, what: "it alters"}}
	case pgmigrate.TableStatement:
		if s.Kind != pgmigrate.TableAlterIndexSet && s.Kind != pgmigrate.TableSafeAlter {
			return nil
		}
		targets := []indexTarget{{name: s.Table, what: "it alters"}}
		if s.Index.Known() {
			targets = append(targets, indexTarget{name: s.Index, what: "a constraint or a replica identity takes"})
		}
		return targets
	case pgmigrate.ReindexIndex:
		return []indexTarget{{name: s.Index, what: "it reindexes"}}
	case pgmigrate.ClusterTable:
		if s.Index.Known() {
			return []indexTarget{{name: s.Index, what: "it clusters its table on"}}
		}
	}
	return nil
}

// callLookup finds, for a call of a migration, the functions the migrations before it define, as
// pgmigrate.DefinedBelow finds them in the set. It gives DefinedBelow only the top-level statements
// that define a function of the called name, and those that move a type name an earlier one of
// those definitions writes in its Args, or a name a placeholder stands for (pgmigrate.MovedTypes),
// each as a migration of its own with its migration's version and name: DefinedBelow reads the text
// of each migration it is given, and the rest neither define a function of that name nor change
// which of its definitions replaces which.
type callLookup struct {
	definers map[string][]pgmigrate.Migration // each function's name, and the statements that define one of it or move a type name one of those writes, in version order
	lookups  map[lookupKey]func(pgmigrate.RelationName) []pgmigrate.CreateFunction
	bodies   pgmigrate.FunctionBodies
}

// lookupKey is a called name and how many of the statements callLookup gives DefinedBelow for it
// stand below the calling migration.
type lookupKey struct {
	name  string
	below int
}

func newCallLookup(ordered []pgmigrate.Migration) *callLookup {
	c := &callLookup{definers: map[string][]pgmigrate.Migration{}, lookups: map[lookupKey]func(pgmigrate.RelationName) []pgmigrate.CreateFunction{}}
	naming := map[string][]string{}
	given := map[string]int{}
	pieces := 0
	for _, m := range ordered {
		if m.Baseline != nil {
			continue
		}
		for _, piece := range readLater(m.SQL).pieces {
			pieces++
			if len(piece.overloads) == 0 {
				continue
			}
			give := func(name string) {
				if given[name] != pieces {
					given[name] = pieces
					c.definers[name] = append(c.definers[name], pgmigrate.Migration{Version: m.Version, Name: m.Name, SQL: piece.text})
				}
			}
			for _, st := range piece.overloads {
				if f, ok := st.(pgmigrate.CreateFunction); ok {
					give(f.Name.Name)
					for _, t := range f.ArgTypes() {
						if !slices.Contains(naming[t], f.Name.Name) {
							naming[t] = append(naming[t], f.Name.Name)
						}
					}
					continue
				}
				moved, anyName := pgmigrate.MovedTypes(st)
				if anyName {
					for name := range c.definers {
						give(name)
					}
				}
				for _, t := range moved {
					for _, name := range naming[t] {
						give(name)
					}
				}
			}
		}
	}
	return c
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

// follow is each statement of the body of each function calls names that a migration below version
// defines, and of each function those bodies call (pgmigrate.FollowCalls), or why a call cannot be
// followed.
func (c *callLookup) follow(calls []pgmigrate.RelationName, version int) ([]pgmigrate.Statement, error) {
	followed, err := c.bodies.FollowCalls(calls, func(call pgmigrate.RelationName) []pgmigrate.CreateFunction { return c.define(call, version) })
	if err != nil {
		return nil, err
	}
	statements := make([]pgmigrate.Statement, len(followed))
	for i, f := range followed {
		statements[i] = f.Statement
	}
	return statements, nil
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
