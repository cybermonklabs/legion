package store

import (
	"cmp"
	"encoding/binary"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func owedBefore(b *markedBuild, version int, retired, noLongerOwed []string) bool {
	return b.Version < version && (b.droppedBy == 0 || b.droppedBy >= version) && !slices.Contains(retired, b.index) && !slices.Contains(noLongerOwed, b.index)
}

// markedBuildSet is what the rules read of a set, in version order, before they judge its
// migrations: its marked builds, each with the version of the migration that drops its index, and
// each called name's definitions and the moves of a type name after its first one. A migration's
// verdict rests only on the migrations before it, since a later drop leaves a build owed
// (owedBefore) and a call resolves only to definitions below its version (callLookup.define), so a
// migration added after every migration of the set changes none of the set's verdicts.
type markedBuildSet struct {
	builds []*markedBuild
	calls  *callLookup
}

func readMarkedBuildSet(ordered []pgmigrate.Migration) *markedBuildSet {
	return &markedBuildSet{builds: markedBuildsOf(ordered), calls: newCallLookup(ordered)}
}

// with is s followed by added, in version order, each after every migration s has read. s does not
// change, so parallel callers may share it.
func (s *markedBuildSet) with(added []pgmigrate.Migration) *markedBuildSet {
	builds := make([]*markedBuild, len(s.builds))
	for i, b := range s.builds {
		copied := *b
		builds[i] = &copied
	}
	return &markedBuildSet{builds: appendBuildsOf(builds, added), calls: s.calls.with(added)}
}

// owedAt gives the position of each build owed before version, whatever list lifts it: a rule
// reads a set once, and each list lifts its refusals afterwards (unlisted).
func (s *markedBuildSet) owedAt(version int) []int {
	var owed []int
	for i, b := range s.builds {
		if owedBefore(b, version, nil, nil) {
			owed = append(owed, i)
		}
	}
	return owed
}

type buildRefusal struct {
	build int
	text  string
}

func (s *markedBuildSet) unlisted(refused []buildRefusal, retired, noLongerOwed []string) []string {
	var refusals []string
	for _, r := range refused {
		if index := s.builds[r.build].index; !slices.Contains(retired, index) && !slices.Contains(noLongerOwed, index) {
			refusals = append(refusals, r.text)
		}
	}
	return refusals
}

var laterMigrationExceptions = map[int]bool{20261124011837: true, 20261124011838: true, 20261207080201: true, 20261211125128: true}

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
	return readReleaseOrder(set).refusals(retired, releasedNoLongerOwed)
}

// releaseOrder is ReleaseOrderRefusals' reading of a set before a list lifts any refusal: each
// refusal with the build it names, and whether a statement dropped each build's table while the
// build was owed, which makes a later table of that name a remade one.
type releaseOrder struct {
	set     *markedBuildSet
	refused []buildRefusal
	dropped []bool
}

func readReleaseOrder(set []pgmigrate.Migration) *releaseOrder {
	ordered := inVersionOrder(set)
	r := &releaseOrder{set: readMarkedBuildSet(ordered)}
	r.dropped = make([]bool, len(r.set.builds))
	r.judge(ordered)
	return r
}

// with is r's set followed by added, each after every migration of the set: it judges only the
// added migrations (markedBuildSet.with). r does not change, so parallel callers may share it.
func (r *releaseOrder) with(added []pgmigrate.Migration) *releaseOrder {
	added = inVersionOrder(added)
	w := &releaseOrder{set: r.set.with(added), refused: slices.Clip(r.refused)}
	w.dropped = make([]bool, len(w.set.builds))
	copy(w.dropped, r.dropped)
	w.judge(added)
	return w
}

func (r *releaseOrder) judge(ordered []pgmigrate.Migration) {
	for _, m := range ordered {
		if m.Baseline != nil || laterMigrationExceptions[m.Version] {
			continue
		}
		owed := r.set.owedAt(m.Version)
		if len(owed) == 0 {
			continue
		}
		judge := func(line int, st pgmigrate.Statement, where string) {
			for _, i := range owed {
				if text, ok := releaseOrderForm(st, r.set.builds[i], &r.dropped[i]); ok {
					r.refused = append(r.refused, buildRefusal{i, fmt.Sprintf("%s line %d: %s%s; %s", m.Name, line, where, text, releaseFirst)})
				}
			}
		}
		for _, piece := range readLater(m.SQL).pieces {
			for _, st := range piece.statements {
				judge(st.line, st.statement, "")
			}
			followed, _ := r.set.calls.follow(piece.calls, m.Version)
			for _, st := range followed {
				judge(piece.line, st, "the body of a function it calls: ")
			}
		}
	}
}

func (r *releaseOrder) refusals(retired, releasedNoLongerOwed []string) []string {
	refusals := r.set.unlisted(r.refused, retired, releasedNoLongerOwed)
	return withoutRepeats(append(refusals, retirementRefusals(r.set.builds, retired, releasedNoLongerOwed, releaseFirst)...))
}

func releaseOrderForm(st pgmigrate.Statement, b *markedBuild, dropped *bool) (string, bool) {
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
		case *dropped && s.To.Same(b.table):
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
			*dropped = true
		}
	case pgmigrate.CreateTable:
		if *dropped && s.Table.Same(b.table) {
			return remade(s.Table, b), true
		}
	}
	return "", false
}

func remade(table pgmigrate.RelationName, b *markedBuild) string {
	return fmt.Sprintf("it makes a table %s again after a statement dropped it, and the index %s would then be owed on a table no build declared it for", table.String(), b.described())
}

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

type markedBuild struct {
	OwableIndex
	table     pgmigrate.RelationName
	index     string
	columns   map[string]bool
	droppedBy int
}

func (b *markedBuild) described() string {
	return fmt.Sprintf("%s (marked build %s)", b.index, b.Migration)
}

func (b *markedBuild) named(n pgmigrate.RelationName) bool {
	return n.Known() && n.Name == b.Index && cmp.Or(n.Schema, migrationSchema) == b.Schema
}

func markedBuildsOf(ordered []pgmigrate.Migration) []*markedBuild {
	return appendBuildsOf(nil, ordered)
}

func appendBuildsOf(builds []*markedBuild, ordered []pgmigrate.Migration) []*markedBuild {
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

type laterReading struct {
	pieces []laterPiece
}

type laterPiece struct {
	id         uint64
	line       int
	text       string
	statements []laterStatement
	calls      []pgmigrate.RelationName
	overloads  []pgmigrate.Statement
}

type laterStatement struct {
	line      int
	statement pgmigrate.Statement
}

type indexTarget struct {
	name pgmigrate.RelationName
	what string
}

var laterReadings memo[*laterReading]

var laterPieces atomic.Uint64

func readLater(sql string) *laterReading {
	return laterReadings.get(sql, readLaterText)
}

func readLaterText(sql string) *laterReading {
	reading := &laterReading{}
	read, err := pgmigrate.ReadPieces(sql)
	if err != nil {
		reading.pieces = []laterPiece{{id: laterPieces.Add(1), line: 1, text: sql}}
		return reading
	}
	unread := slices.ContainsFunc(read.Pieces, func(p pgmigrate.Piece) bool { return p.Err != nil })
	for _, piece := range read.Pieces {
		line := lineAt(sql, piece.Start)
		later := laterPiece{id: laterPieces.Add(1), line: line, text: piece.Text, calls: piece.Calls}
		for _, placed := range piece.Placed {
			at := line
			if placed.At >= 0 {
				at = lineAt(sql, piece.Start+placed.At)
			}
			later.statements = append(later.statements, laterStatement{line: at, statement: placed.Statement})
			if f, ok := placed.Statement.(pgmigrate.CreateFunction); !unread && (ok && f.Name.Known() || pgmigrate.MovesATypeName(placed.Statement)) {
				later.overloads = append(later.overloads, placed.Statement)
			}
		}
		reading.pieces = append(reading.pieces, later)
	}
	return reading
}

func lineAt(sql string, offset int) int {
	return 1 + strings.Count(sql[:offset], "\n")
}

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

type callLookup struct {
	definers map[string]definitions
	lookups  map[lookupKey]func(pgmigrate.RelationName) []pgmigrate.CreateFunction
	bodies   pgmigrate.FunctionBodies
}

type definitions struct {
	migrations []pgmigrate.Migration
	pieces     []uint64
}

type lookupKey struct {
	name  string
	below int
}

func newCallLookup(ordered []pgmigrate.Migration) *callLookup {
	c := &callLookup{definers: map[string]definitions{}}
	c.read(ordered)
	return c
}

// with is c followed by the definitions and moves of added, each after every migration c has read.
// c does not change, so parallel callers may share it.
func (c *callLookup) with(added []pgmigrate.Migration) *callLookup {
	w := &callLookup{definers: make(map[string]definitions, len(c.definers))}
	for name, d := range c.definers {
		w.definers[name] = definitions{migrations: slices.Clip(d.migrations), pieces: slices.Clip(d.pieces)}
	}
	w.read(added)
	return w
}

func (c *callLookup) read(ordered []pgmigrate.Migration) {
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
					d := c.definers[name]
					d.migrations = append(d.migrations, pgmigrate.Migration{Version: m.Version, Name: m.Name, SQL: piece.text})
					d.pieces = append(d.pieces, piece.id)
					c.definers[name] = d
				}
			}
			for _, st := range piece.overloads {
				if f, ok := st.(pgmigrate.CreateFunction); ok {
					give(f.Name.Name)
					continue
				}
				for name := range c.definers {
					give(name)
				}
			}
		}
	}
}

// definedBelowReadings keeps pgmigrate.DefinedBelow's reading of each run of definitions, keyed by
// their pieces (laterPiece.id, one for each piece of each text laterReadings reads): their texts are
// the whole of what it reads, since their versions only order them and each is below the call's
// version. A set read again so reads no definition again.
var definedBelowReadings memo[func(pgmigrate.RelationName) []pgmigrate.CreateFunction]

func (c *callLookup) define(call pgmigrate.RelationName, version int) []pgmigrate.CreateFunction {
	defining := c.definers[call.Name]
	below := slices.IndexFunc(defining.migrations, func(m pgmigrate.Migration) bool { return m.Version >= version })
	if below < 0 {
		below = len(defining.migrations)
	}
	if below == 0 {
		return nil
	}
	key := lookupKey{call.Name, below}
	lookup, ok := c.lookups[key]
	if !ok {
		ids := make([]byte, 0, binary.MaxVarintLen64*below)
		for _, id := range defining.pieces[:below] {
			ids = binary.AppendUvarint(ids, id)
		}
		lookup = definedBelowReadings.get(string(ids), func(string) func(pgmigrate.RelationName) []pgmigrate.CreateFunction {
			return pgmigrate.DefinedBelow(defining.migrations[:below], version)
		})
		if c.lookups == nil {
			c.lookups = map[lookupKey]func(pgmigrate.RelationName) []pgmigrate.CreateFunction{}
		}
		c.lookups[key] = lookup
	}
	return lookup(call)
}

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
