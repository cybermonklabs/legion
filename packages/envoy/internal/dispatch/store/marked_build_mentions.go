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
// leave an owed build that no release declares, or none at all. MarkedBuildRefusals refuses, with
// no database, a later migration whose written target is an owed index; the store's test of later
// migrations reads the rest of what such a migration does from the catalog of a database on which
// each marked build is owed. ReleaseOrderRefusals, which runs with no database too, holds each
// change that a list of indexes no longer owed admits to the release after one that lists the
// index. Both read with the statement reader and PostgreSQL's lexer as pgmigrate transcribes it,
// never with libpg_query.

// listFirst is the route of a refusal that the list of indexes no longer owed lifts.
const listFirst = "list the index in no_longer_owed_indexes.txt (store.NoLongerOwedIndexes) first, in a release of its own"

// MarkedBuildRefusals is the written-target rule that keeps later migrations off a marked build's
// index, read with no database. For each migration of set after a build but the four landed drops
// (laterMigrationExceptions), where the build's index is owed before the migration runs
// (owedBefore), it refuses each drop, rename, alter index, reindex, cluster … using or using index
// whose written target is the index, since no database where the build is owed holds it; and,
// since no check can read what it names, a text the statement reader cannot read, SQL it cannot
// read (pgmigrate.DynamicSQL), an execute template's placeholder for a whole constraint or where a
// relation or an index is named, and a call it cannot follow. It reads each do body, the body of
// each function the migration defines and of each function it calls that an earlier migration
// defines (pgmigrate.DefinedBelow, followed by pgmigrate.FollowCalls). Each refusal names the
// migration and its line, and the index.
func MarkedBuildRefusals(set []pgmigrate.Migration, retired, noLongerOwed []string) []string {
	ordered := inVersionOrder(set)
	builds := markedBuildsOf(ordered)
	calls := newCallLookup(ordered)
	var refusals []string
	for _, m := range ordered {
		if laterMigrationExceptions[m.Version] {
			continue
		}
		owed := slices.DeleteFunc(slices.Clone(builds), func(b *markedBuild) bool { return !owedBefore(ordered, b, m.Version, retired, noLongerOwed) })
		if len(owed) == 0 {
			continue
		}
		refuse := func(line int, text func(b *markedBuild) string) {
			for _, b := range owed {
				if text := text(b); text != "" {
					refusals = append(refusals, fmt.Sprintf("%s line %d: %s", m.Name, line, text))
				}
			}
		}
		cannotTell := func(line int, why string) {
			refuse(line, func(b *markedBuild) string {
				return fmt.Sprintf("%s, so no check can tell whether it changes the index %s", why, b.described())
			})
		}
		judge := func(line int, st pgmigrate.Statement) {
			if why := unreadTarget(st); why != "" {
				cannotTell(line, why)
			}
			for _, target := range writtenIndexTargets(st) {
				refuse(line, func(b *markedBuild) string { return writtenTargetRefusal(target, b) })
			}
		}
		reading := readLater(m.SQL)
		for _, piece := range reading.pieces {
			if piece.err != nil {
				cannotTell(piece.line, fmt.Sprintf("the statement reader cannot read it (%v)", piece.err))
			}
			followed, err := calls.follow(piece.calls, m.Version)
			if err != nil {
				cannotTell(piece.line, fmt.Sprintf("a call it makes cannot be followed (%v)", err))
			}
			for _, st := range followed {
				judge(piece.line, st)
			}
		}
		for _, st := range reading.statements {
			judge(st.line, st.statement)
		}
		for _, target := range reading.targets {
			refuse(target.line, func(b *markedBuild) string { return writtenTargetRefusal(target, b) })
		}
	}
	return withoutRepeats(refusals)
}

// writtenTargetRefusal is the refusal of target where it names b's index, or "".
func writtenTargetRefusal(target indexTarget, b *markedBuild) string {
	if !b.named(target.name) {
		return ""
	}
	return fmt.Sprintf("%s the index %s, which is owed, so no database where its build is owed holds it, and a later migration changes it only by its retirement (store.RetiredIndexes) or once it is no longer owed; %s",
		target.what, b.described(), listFirst)
}

// unreadTarget is why no check can read what st names, or "": SQL the statement reader cannot read,
// an execute template's placeholder for a whole constraint, which may reference or build any key,
// or a placeholder where a relation or an index is named.
func unreadTarget(st pgmigrate.Statement) string {
	switch st.(type) {
	case pgmigrate.DynamicSQL:
		return "it runs SQL that the statement reader cannot read (pgmigrate.DynamicSQL)"
	case pgmigrate.PlaceholderConstraint:
		return "an execute template's placeholder stands for a whole constraint (pgmigrate.PlaceholderConstraint)"
	}
	if slices.ContainsFunc(pgmigrate.Touches(st), func(t pgmigrate.Touch) bool { return t.Any }) {
		return "a placeholder of an execute template names a relation or an index it changes"
	}
	return ""
}

// owedBefore says whether b's index is owed before the migration of version runs, in ordered, a set
// in version order: b's migration comes before it, neither retired nor noLongerOwed lists the index,
// and no migration between the two drops it (indexReadings).
func owedBefore(ordered []pgmigrate.Migration, b *markedBuild, version int, retired, noLongerOwed []string) bool {
	if b.Version >= version || slices.Contains(retired, b.index) || slices.Contains(noLongerOwed, b.index) {
		return false
	}
	return !slices.ContainsFunc(ordered, func(m pgmigrate.Migration) bool {
		return m.Version > b.Version && m.Version < version && slices.ContainsFunc(indexReadings.get(m.SQL, readIndexes).drops, b.named)
	})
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
// statement that dropped it; and a drop, rename, alter index or reindex whose written target is the
// index. It reads every migration after the build but the four landed drops
// (laterMigrationExceptions), its do bodies, the bodies of the functions it defines and of each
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
	refuse := func(at string, b *markedBuild, text string) {
		if !slices.Contains(releasedNoLongerOwed, b.index) {
			refusals = append(refusals, at+": "+text+"; "+releaseFirst)
		}
	}
	for _, m := range ordered {
		if laterMigrationExceptions[m.Version] {
			continue
		}
		before := slices.DeleteFunc(slices.Clone(builds), func(b *markedBuild) bool { return b.Version >= m.Version })
		if len(before) == 0 {
			continue
		}
		reading := readLater(m.SQL)
		for _, st := range reading.statements {
			at := fmt.Sprintf("%s line %d", m.Name, st.line)
			for _, b := range before {
				if text, ok := releaseOrderForm(st.statement, b, dropped); ok {
					refuse(at, b, text)
				}
			}
		}
		for _, piece := range reading.pieces {
			followed, _ := calls.follow(piece.calls, m.Version)
			for _, followed := range followed {
				at := fmt.Sprintf("%s line %d", m.Name, piece.line)
				for _, b := range before {
					if text, ok := releaseOrderForm(followed, b, dropped); ok {
						refuse(at, b, "the body of a function it calls: "+text)
					}
				}
			}
		}
		for _, target := range reading.targets {
			for _, b := range before {
				if b.named(target.name) {
					refuse(fmt.Sprintf("%s line %d", m.Name, target.line), b, target.what+" the index "+b.described())
				}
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
			return fmt.Sprintf("it renames or moves %s, the table of the index %s", relationText(s.Relation), b.described()), true
		case dropped[b] && s.To.Same(b.table):
			return remade(s.To, b), true
		}
	case pgmigrate.RenameColumn:
		if s.Table.Same(b.table) && b.columns[s.From] {
			return fmt.Sprintf("it renames the column %s of %s, which the index %s names", s.From, relationText(s.Table), b.described()), true
		}
	case pgmigrate.TableStatement:
		if s.DropsColumn && s.Table.Same(b.table) && b.columns[s.Column] {
			return fmt.Sprintf("it drops the column %s of %s, which the index %s names", s.Column, relationText(s.Table), b.described()), true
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
	return fmt.Sprintf("it makes a table %s again after a statement dropped it, and the index %s would then be owed on a table no build declared it for", relationText(table), b.described())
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
// its table's: its key's and include list's columns and its predicate's, with whatever function,
// operator class or keyword stands among them, so a column it names is never left out.
type markedBuild struct {
	OwableIndex
	table   pgmigrate.RelationName // as the statement reader keeps a name: public reads as empty
	index   string                 // the index as the lists name it: its table's schema, a dot and its name
	columns map[string]bool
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
		index, ok := indexBuildOf(m)
		if !ok {
			continue
		}
		table := pgmigrate.RelationName{Name: index.Table}
		if index.Schema != migrationSchema {
			table.Schema = index.Schema
		}
		builds = append(builds, &markedBuild{OwableIndex: index, table: table, index: index.qualified(), columns: namesAfterTable(m.SQL)})
	}
	return builds
}

// namesAfterTable is each name a build's statement writes after the table its on names.
func namesAfterTable(sql string) map[string]bool {
	names := map[string]bool{}
	tokens, err := pgmigrate.SignificantTokens(sql)
	if err != nil {
		return names
	}
	on := slices.IndexFunc(tokens, func(t pgmigrate.Token) bool { return t.Kind == pgmigrate.TokenWord && t.Value == "on" })
	if on < 0 {
		return names
	}
	i := on + 1
	if isWord(tokens, i, "only") {
		i++
	}
	_, i, _ = nameAt(tokens, i)
	for _, t := range tokens[i:] {
		if t.Kind == pgmigrate.TokenWord || t.Kind == pgmigrate.TokenQuotedIdentifier {
			names[t.Value] = true
		}
	}
	return names
}

// laterReading is what the rules read of a migration's text: each statement it runs, its do bodies'
// and the bodies' of the functions it defines included, with the line of the migration it stands
// on; each top-level statement's line and the names it calls; and each index name written as the
// target of a cluster or a using index, which the statement reader does not keep. A top-level
// statement the reader cannot read gives nothing: the guard and CI refuse it at any size.
type laterReading struct {
	statements []laterStatement
	pieces     []laterPiece
	targets    []indexTarget
}

type laterStatement struct {
	line      int
	statement pgmigrate.Statement
}

// laterPiece is a top-level statement of a migration: its line, its text, the names it calls, and
// the name of each function or procedure it defines, none where the statement reader cannot read a
// statement of the migration, since PostgreSQL refuses the whole text then.
type laterPiece struct {
	line    int
	text    string
	calls   []pgmigrate.RelationName
	err     error // why the statement reader cannot read it
	defines []string
}

// indexTarget is an index a statement writes as its target, the line it stands on, and what the
// statement does to it.
type indexTarget struct {
	line int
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
		reading.pieces = []laterPiece{{line: 1, text: sql, err: err}}
		return reading
	}
	starts := pieceStarts(sql, read.Pieces)
	unread := slices.ContainsFunc(read.Pieces, func(p pgmigrate.Piece) bool { return p.Err != nil })
	for i, piece := range read.Pieces {
		line := lineAt(sql, starts[i])
		later := laterPiece{line: line, text: piece.Text, calls: piece.Calls, err: piece.Err}
		for _, placed := range piece.Placed {
			at := line
			if placed.At >= 0 {
				at = lineAt(sql, starts[i]+placed.At)
			}
			reading.statements = append(reading.statements, laterStatement{line: at, statement: placed.Statement})
			if f, ok := placed.Statement.(pgmigrate.CreateFunction); ok && f.Name.Known() && !unread {
				later.defines = append(later.defines, f.Name.Name)
			}
		}
		reading.pieces = append(reading.pieces, later)
		if piece.Err != nil {
			continue
		}
		_ = eachText(piece.Text, func(tokens []pgmigrate.Token) {
			for _, target := range tokenIndexTargets(tokens) {
				target.line = line
				reading.targets = append(reading.targets, target)
			}
		})
	}
	return reading
}

// pieceStarts is the byte offset in sql of each of pieces, which pgmigrate.ReadPieces cut from it
// in order: between two pieces stand only space, comments and semicolons.
func pieceStarts(sql string, pieces []pgmigrate.Piece) []int {
	blank := pgmigrate.WithoutComments(sql)
	starts := make([]int, len(pieces))
	at := 0
	for i, piece := range pieces {
		for at < len(blank) && strings.IndexByte(" \t\r\n\f\v;", blank[at]) >= 0 {
			at++
		}
		starts[i] = at
		at += len(piece.Text)
	}
	return starts
}

// lineAt is the line of sql, counted from 1, that byte offset stands on.
func lineAt(sql string, offset int) int {
	return 1 + strings.Count(sql[:offset], "\n")
}

// writtenIndexTargets is each index st writes as its target where st is a drop, a rename, an alter
// index or a reindex of indexes named in its text. A rename of any relation counts, since the
// statement reader keeps no kind of the relation it renames.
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
		if s.Kind == pgmigrate.TableAlterIndexSet {
			return []indexTarget{{name: s.Table, what: "it alters"}}
		}
	case pgmigrate.ReindexIndex:
		return []indexTarget{{name: s.Index, what: "it reindexes"}}
	}
	return nil
}

// tokenIndexTargets is each index tokens write as the target of a using index (a constraint's or a
// replica identity's), of a cluster … using, of the older cluster <index> on, or of an alter
// table's cluster on.
func tokenIndexTargets(tokens []pgmigrate.Token) []indexTarget {
	var targets []indexTarget
	add := func(i int, what string) {
		if name, _, ok := nameAt(tokens, i); ok {
			targets = append(targets, indexTarget{name: name, what: what})
		}
	}
	for i := range tokens {
		switch {
		case isWord(tokens, i, "using") && isWord(tokens, i+1, "index") && !isWord(tokens, i+2, "tablespace"):
			add(i+2, "a constraint or a replica identity takes")
		case isWord(tokens, i, "cluster") && isWord(tokens, i+1, "on"):
			add(i+2, "it clusters its table on")
		case isWord(tokens, i, "cluster"):
			j := i + 1
			switch {
			case isWord(tokens, j, "verbose"):
				j++
			case isPunct(tokens, j, "("):
				j = closingParen(tokens, j) + 1
			}
			_, next, ok := nameAt(tokens, j)
			switch {
			case ok && isWord(tokens, next, "using"):
				add(next+1, "it clusters its table on")
			case ok && isWord(tokens, next, "on"):
				add(j, "it clusters its table on")
			}
		}
	}
	return targets
}

// eachText calls visit with the significant tokens of sql and of each do body, function body,
// execute string and execute format template in it, at any depth. A text the lexer refuses is an
// error.
func eachText(sql string, visit func(tokens []pgmigrate.Token)) error {
	tokens, err := pgmigrate.SignificantTokens(sql)
	if err != nil {
		return err
	}
	visit(tokens)
	for i := range tokens {
		if body, ok := sqlLiteral(tokens, i); ok {
			if err := eachText(body, visit); err != nil {
				return err
			}
		}
	}
	return nil
}

// sqlLiteral is the value of tokens[i] where it is a string literal whose value is SQL that
// PostgreSQL runs: a do body, a function body, an execute's literal or an execute format's
// template. An E'…' literal, whose escapes the lexer does not decode, is none.
func sqlLiteral(tokens []pgmigrate.Token, i int) (string, bool) {
	t := tokens[i]
	if t.Kind != pgmigrate.TokenLiteral {
		return "", false
	}
	switch {
	case isWord(tokens, i-1, "as"), isWord(tokens, i-1, "do"), isWord(tokens, i-1, "execute"):
	case isWord(tokens, i-3, "do") && isWord(tokens, i-2, "language"):
	case isPunct(tokens, i-1, "(") && isWord(tokens, i-2, "format") &&
		(isWord(tokens, i-3, "execute") || isPunct(tokens, i-3, ".") && isWord(tokens, i-5, "execute")):
	default:
		return "", false
	}
	switch text := t.Text; {
	case strings.HasPrefix(text, "$"):
		tag := text[:strings.IndexByte(text[1:], '$')+2]
		return text[len(tag) : len(text)-len(tag)], true
	case strings.HasPrefix(text, "'"):
		return strings.ReplaceAll(text[1:len(text)-1], "''", "'"), true
	}
	return "", false
}

func isWord(tokens []pgmigrate.Token, i int, word string) bool {
	return i >= 0 && i < len(tokens) && tokens[i].Kind == pgmigrate.TokenWord && tokens[i].Value == word
}

func isPunct(tokens []pgmigrate.Token, i int, mark string) bool {
	return i >= 0 && i < len(tokens) && tokens[i].Kind == pgmigrate.TokenOther && tokens[i].Text == mark
}

// isName says whether tokens[i] is a word or a quoted identifier.
func isName(tokens []pgmigrate.Token, i int) bool {
	return i >= 0 && i < len(tokens) && (tokens[i].Kind == pgmigrate.TokenWord || tokens[i].Kind == pgmigrate.TokenQuotedIdentifier)
}

// nameAt reads the name of one or two parts at tokens[i] as the statement reader keeps one, a
// schema written public read as empty, and where it ends.
func nameAt(tokens []pgmigrate.Token, i int) (pgmigrate.RelationName, int, bool) {
	if !isName(tokens, i) {
		return pgmigrate.RelationName{}, i, false
	}
	name := pgmigrate.RelationName{Name: tokens[i].Value}
	if isPunct(tokens, i+1, ".") && isName(tokens, i+2) {
		name = pgmigrate.RelationName{Schema: tokens[i].Value, Name: tokens[i+2].Value}
		i += 2
		if name.Schema == migrationSchema {
			name.Schema = ""
		}
	}
	return name, i + 1, true
}

// closingParen is the index of the parenthesis that closes the one at tokens[open], or the last
// token's where none does.
func closingParen(tokens []pgmigrate.Token, open int) int {
	depth := 0
	for k := open; k < len(tokens); k++ {
		switch {
		case isPunct(tokens, k, "("):
			depth++
		case isPunct(tokens, k, ")"):
			if depth--; depth == 0 {
				return k
			}
		}
	}
	return len(tokens) - 1
}

// callLookup finds, for a call of a migration, the functions the migrations before it define, as
// pgmigrate.DefinedBelow finds them in the set. It gives DefinedBelow only the top-level statements
// that define a function of the called name, each as a migration of its own with its migration's
// version and name: DefinedBelow reads the text of each migration it is given, and the rest define
// nothing it could answer for that name.
type callLookup struct {
	definers map[string][]pgmigrate.Migration // each function's name, and the statements that define one of it, in version order
	lookups  map[lookupKey]func(pgmigrate.RelationName) []pgmigrate.CreateFunction
	bodies   pgmigrate.FunctionBodies
}

// lookupKey is a called name and how many of its definers stand below the calling migration.
type lookupKey struct {
	name  string
	below int
}

func newCallLookup(ordered []pgmigrate.Migration) *callLookup {
	c := &callLookup{definers: map[string][]pgmigrate.Migration{}, lookups: map[lookupKey]func(pgmigrate.RelationName) []pgmigrate.CreateFunction{}}
	for _, m := range ordered {
		if m.Baseline != nil {
			continue
		}
		for _, piece := range readLater(m.SQL).pieces {
			for _, name := range piece.defines {
				c.definers[name] = append(c.definers[name], pgmigrate.Migration{Version: m.Version, Name: m.Name, SQL: piece.text})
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

func relationText(n pgmigrate.RelationName) string {
	if n.Schema != "" {
		return n.Schema + "." + n.Name
	}
	return n.Name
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
