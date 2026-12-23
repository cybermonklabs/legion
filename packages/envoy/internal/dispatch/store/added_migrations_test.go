package store

import (
	"cmp"
	"context"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// This file holds the rule CI holds each migration a change adds to Dispatch's store before the
// merge (store/README.md, "Migration guardrails"). A database migrated from the change's base by
// the runner, with a row in every table (seedEveryTable), applies the added migrations through
// the runner and its guard at the store's real bound, so every form the guard refuses at any size
// and every text its list admits stand as the guard holds them. The runner applies each added
// migration one top-level statement at a time (Store.statementCheck), and addedRule reads the
// catalog right before and right after each: PostgreSQL resolves every name and every fact the
// rule judges, and the statement reader only says what kind of statement each is.

// largeTableReviewed opens the rule's waiver: a -- comment of it, with a reason after it, between
// the end of the statement before and a statement's first token admits a form of that statement
// that has no cheap route.
const largeTableReviewed = "-- pgmigrate:large-table-reviewed"

// The routes the rule's refusals give.
const (
	markedBuildRoute  = "an added migration builds no index of a table of its base without `concurrently`: write a marked build in a migration of its own, whose first line is `-- pgmigrate:non-transactional`"
	uniqueBuildRoute  = "an added migration builds no unique index of a table of its base without `concurrently` and no waiver: write a marked unique build whose index holds the key, with no constraint (drop the constraint first if it exists), in a migration of its own whose first line is `-- pgmigrate:non-transactional`; or merge it only with a " + largeTableReviewed + " <reason> line right before the statement, whose reason says that the table stays below the bound in production, after the statement for a rewrite, or, for a table above the bound before the statement, that the release accepts the guard's refusal, which the guard gives at the step on a table above its bound"
	reindexBuildRoute = "an added migration rebuilds no index of a table of its base without `concurrently`: write a marked build of the same definition under a new name, in a migration of its own whose first line is `-- pgmigrate:non-transactional`, and retire the old index (store.RetiredIndexes)"
	reviewedRoute     = "this form has no cheap route, and the guard refuses it at the step on a table above its bound: merge it only with a " + largeTableReviewed + " <reason> line right before the statement, whose reason says that the table stays below the bound in production, after the statement for a rewrite, or, for a table above the bound before the statement, that the release accepts the guard's refusal"
	functionRoute     = "PostgreSQL runs that function inside the statement, and again wherever it runs the expression the statement stores, where the guard's measure of the table before the statement cannot see what the function writes: merge it only with a " + largeTableReviewed + " <reason> line right before the statement, whose reason says that the reviewer read the function and that the table stays below the bound in production through the statement, or, for a table above the bound before the statement, that the release accepts the guard's refusal"
	definitionsRoute  = "it builds indexes from the definitions the catalog holds and runs each function they name, with its parameters' defaults and a SQL function's body, which PostgreSQL inlines, inside the statement, where the guard's measure of the table before the statement cannot see what that function writes: merge it only with a " + largeTableReviewed + " <reason> line right before the statement, whose reason says that the reviewer read each function the definitions name and that the table stays below the bound in production through the statement, or, for a table above the bound before the statement, that the release accepts the guard's refusal"
)

// addedRule is the rule over one database, the Store.statementCheck of a run of head's added
// migrations. base holds the oid of each relation the database held before the change; marked
// holds each table the change created that a statement filled from a relation of the base (fill).
// It keeps each refusal as a line naming the migration, the statement's form and the route, and the
// time its catalog reads took; unpinned says that a statement of the run moved a pinned setting,
// which the rule refused.
type addedRule struct {
	admitted pgmigrate.AdmittedTexts
	bound    int64
	base     map[int64]bool
	marked   map[int64]bool
	readings map[int]addedReading
	piece    *pieceCheck
	refusals []string
	reads    time.Duration
	unpinned bool
}

// addedReading is a migration's text as the rule reads it: its top-level statements, each as the
// runner applies it (pgmigrate.ReadPieces, at pgmigrate.StatementTexts' boundaries), the text
// before each since the end of the statement before, and the entry of the store's list that names
// it, where one does.
type addedReading struct {
	pieces []pgmigrate.Piece
	gaps   []string
	listed bool
	landed bool
}

// judged is a statement the rule judges by its kind: a top-level statement under the waiver that
// stands before it, or a statement of a new entry's do body that pgmigrate.BodyDDL lifts, under the
// waiver the entry's reason stands as.
type judged struct {
	statement pgmigrate.Statement
	waived    bool
}

// pieceCheck is what the rule read right before a top-level statement: the statements it judges,
// the catalog, what the transaction had done to each relation (activity), whether the waiver
// stands before it, whether the rule refused it already, and the tables whose new file, or new
// index storage, after it is a rewrite whatever rows they hold.
type pieceCheck struct {
	migration pgmigrate.Migration
	index     int
	piece     pgmigrate.Piece
	judged    []judged
	waived    bool
	refused   bool
	before    ruleSnapshot
	activity  activity
	rewrites  []rewriteCheck
}

// rewriteCheck is a table whose tree, after a statement of a rewrite form, holds a new file only
// where the statement rewrote it: the form as a refusal names it, the column an added column's
// statement adds, whose default the rule reads, "" for none, and whether index storage the tree did
// not hold before is a rebuild too, as for a type change, which rebuilds each index of its column
// under a new oid, but not for an added column, whose inline key builds an index of its own.
type rewriteCheck struct {
	table   int64
	form    string
	column  string
	indexes bool
}

// activity is what the transaction had done to each table at a moment: its count of sequential
// and index scans and its count of rows inserted, updated and deleted (pg_stat_xact_user_tables),
// and the value of each pinned setting (pinnedSettings) then.
type activity struct {
	scans    map[int64]int64
	writes   map[int64]int64
	settings map[string]string
}

// ruleRelation is a table or an index of public as the catalog holds it at a moment: its name, its
// relkind (r, p, i or I), its file (relfilenode), an index's table and the key it is ("unique",
// "primary key", "exclusion", or "" for none), the tables it is a partition or an inheritance child
// of, and whether the table holds a row of its own and whether it or a member of its tree does.
type ruleRelation struct {
	name     string
	kind     string
	filenode int64
	table    int64
	key      string
	parents  []int64
	own      bool
	tree     bool
}

// ruleSnapshot is the catalog at a moment: each relation by oid, the children of each, and each
// stored expression or column that depends on a counted function (tiedObjects), by a key that
// changes with the object, to what it is and what it depends on.
type ruleSnapshot struct {
	rels     map[int64]*ruleRelation
	children map[int64][]int64
	tied     map[string]string
}

// newAddedRule reads the relations of public that store's database holds, the change's base, for a
// run of the change's added migrations.
func newAddedRule(ctx context.Context, store *Store) (*addedRule, error) {
	r := &addedRule{admitted: store.admittedTexts(), bound: store.LargeTableBytes(), base: map[int64]bool{}, marked: map[int64]bool{}, readings: map[int]addedReading{}}
	snapshot, err := readRelations(ctx, store.Pool)
	if err != nil {
		return nil, err
	}
	for oid := range snapshot.rels {
		r.base[oid] = true
	}
	return r, nil
}

// reading is m's reading, read once.
func (r *addedRule) reading(m pgmigrate.Migration) addedReading {
	if reading, ok := r.readings[m.Version]; ok {
		return reading
	}
	var reading addedReading
	if read, err := pgmigrate.ReadPieces(m.SQL); err == nil {
		reading.pieces = read.Pieces
		reading.gaps = pieceGaps(m.SQL, read.Pieces)
	}
	if entry, ok := r.admitted.Entry(m); ok {
		reading.listed, reading.landed = true, entry.Landed
	}
	r.readings[m.Version] = reading
	return reading
}

// pieceGaps is the text of sql before each of pieces since the end of the piece before: the
// semicolon that ends it, and the space and comments after it, a waiver's among them.
func pieceGaps(sql string, pieces []pgmigrate.Piece) []string {
	gaps := make([]string, len(pieces))
	from := 0
	for i, piece := range pieces {
		gaps[i] = sql[from:piece.Start]
		from = piece.End
	}
	return gaps
}

// blockCommentLength is the length of the block comment text begins with, nested ones included.
func blockCommentLength(text string) int {
	depth := 0
	for i := 0; i < len(text); i++ {
		switch {
		case strings.HasPrefix(text[i:], "/*"):
			depth++
			i++
		case strings.HasPrefix(text[i:], "*/"):
			depth--
			i++
			if depth == 0 {
				return i + 1
			}
		}
	}
	return len(text)
}

// waived says whether gap, space and comments, holds a largeTableReviewed line comment with a
// reason after it. A -- squawk-ignore comment, or any other, is no waiver.
func waived(gap string) bool {
	for at := 0; at < len(gap); {
		switch {
		case strings.HasPrefix(gap[at:], "--"):
			end := strings.IndexByte(gap[at:], '\n')
			if end < 0 {
				end = len(gap) - at
			}
			reason, ok := strings.CutPrefix(gap[at:at+end], largeTableReviewed)
			if ok && strings.TrimLeft(reason, " \t") != reason && strings.TrimSpace(reason) != "" {
				return true
			}
			at += end
		case strings.HasPrefix(gap[at:], "/*"):
			at += blockCommentLength(gap[at:])
		default:
			at++
		}
	}
	return false
}

// before reads the catalog right before piece of m and judges each statement it holds by its
// kind, on the relation PostgreSQL resolves its written name to now. A landed entry of the list is
// not judged. Its last read is what the transaction did to each relation (activity), so none of
// the rule's own reads falls between it and the statement.
func (r *addedRule) before(ctx context.Context, q pgmigrate.Querier, m pgmigrate.Migration, piece int) error {
	start := time.Now()
	defer func() { r.reads += time.Since(start) }()
	r.piece = nil
	reading := r.reading(m)
	if reading.landed || piece >= len(reading.pieces) || reading.pieces[piece].Err != nil {
		return nil
	}
	check := &pieceCheck{migration: m, index: piece, piece: reading.pieces[piece], waived: waived(reading.gaps[piece])}
	lifted := false
	for _, placed := range check.piece.Placed {
		switch {
		case !placed.InBody:
			check.judged = append(check.judged, judged{statement: placed.Statement, waived: check.waived})
		case reading.listed && pgmigrate.BodyDDL(placed):
			check.judged = append(check.judged, judged{statement: placed.Statement, waived: true})
			lifted = true
		}
	}
	check.waived = check.waived || lifted
	snapshot, err := readSnapshot(ctx, q)
	if err != nil {
		return err
	}
	check.before = snapshot
	for _, j := range check.judged {
		refusal, rewrites, err := r.judgeKind(ctx, q, m, j, snapshot)
		if err != nil {
			return err
		}
		check.rewrites = append(check.rewrites, rewrites...)
		if refusal != "" && !check.refused {
			r.refusals = append(r.refusals, refusal)
			check.refused = true
		}
	}
	if check.activity, err = readActivity(ctx, q); err != nil {
		return err
	}
	if moved := movedSetting(activity{}, check.activity); moved != "" && !r.unpinned {
		return fmt.Errorf("on the connection %s applies through, %s, so the rule cannot see what its statements read: give the test server and each connection of the run the pinned settings", m.Name, moved)
	}
	r.piece = check
	return nil
}

// after reads the catalog right after the piece before read, on the piece's own transaction, first
// what the transaction did to each table and the pinned settings, marks each table the piece wrote
// as the base's where it read a relation of the base (fill), and refuses a piece after which a
// pinned setting differs from its pin. Where its kind left it unrefused, it judges what the piece
// did to the catalog: a new index that is not unique on a relation of the base, waived or not, and
// every other effect where no waiver stands before it (judgeEffect).
func (r *addedRule) after(ctx context.Context, q pgmigrate.Querier, m pgmigrate.Migration, piece int) error {
	check := r.piece
	if check == nil || check.migration.Version != m.Version || check.index != piece {
		return nil
	}
	r.piece = nil
	start := time.Now()
	defer func() { r.reads += time.Since(start) }()
	now, err := readActivity(ctx, q)
	if err != nil {
		return err
	}
	snapshot, err := readSnapshot(ctx, q)
	if err != nil {
		return err
	}
	reach := reachOf(ctx, q, check.piece)
	moved, unpinned := movedSetting(check.activity, now), movedSetting(activity{}, now) != ""
	if err := r.fill(ctx, q, check, now, snapshot, unpinned, reach); err != nil {
		return err
	}
	r.adopt(snapshot)
	r.unpinned = r.unpinned || unpinned
	if check.refused {
		return nil
	}
	if moved != "" {
		r.refusals = append(r.refusals, fmt.Sprintf("%s runs %s, after which %s to read the relations each statement scans; no waiver admits it: leave it as the server sets it",
			m.Name, pieceForm(check.piece), moved))
		return nil
	}
	if deeper := deeperTrees(check.before, snapshot); deeper != "" {
		r.refusals = append(r.refusals, fmt.Sprintf("%s runs %s, after which %s is a partition of a partition, a partition tree deeper than one level, %s; no waiver admits it: %s",
			m.Name, pieceForm(check.piece), deeper, "which the guard and CI refuse at any size", fixNestedPartition))
		return nil
	}
	if refusal := r.newIndexRefusal(check, snapshot, false); refusal != "" {
		r.refusals = append(r.refusals, refusal)
		return nil
	}
	if check.waived {
		return nil
	}
	refusal, err := r.judgeEffect(ctx, q, check, now, snapshot, reach)
	if refusal != "" {
		r.refusals = append(r.refusals, refusal)
	}
	return err
}

// deeperTrees names a table that after holds below a partition of a partitioned table, at depth
// two or more of a partition tree, and before did not, or "".
func deeperTrees(before, after ruleSnapshot) string {
	for _, oid := range slices.Sorted(maps.Keys(after.rels)) {
		if partitionDepth(after, oid) > 1 && partitionDepth(before, oid) <= 1 {
			return after.rels[oid].name
		}
	}
	return ""
}

// partitionDepth is how many partitioned tables stand above the table oid in snapshot's partition
// tree, through each partitioned parent: 1 for a partition of a root.
func partitionDepth(snapshot ruleSnapshot, oid int64) int {
	depth := 0
	for rel := snapshot.rels[oid]; rel != nil && rel.table == 0; depth++ {
		var parent *ruleRelation
		for _, p := range rel.parents {
			if up := snapshot.rels[p]; up != nil && up.kind == "p" {
				parent = up
			}
		}
		if parent == nil {
			return depth
		}
		rel = parent
	}
	return depth
}

// adopt marks as the base's each table that a relation of the base, or a table marked so, is a
// partition or an inheritance child of in snapshot, at any depth: a table counts as the base's
// from the attach or inherit on, a detach included.
func (r *addedRule) adopt(snapshot ruleSnapshot) {
	for oid, rel := range snapshot.rels {
		if rel.table != 0 || !r.base[oid] && !r.marked[oid] {
			continue
		}
		for up := slices.Clone(rel.parents); len(up) > 0; up = up[1:] {
			if !r.marked[up[0]] {
				r.marked[up[0]] = true
				if parent := snapshot.rels[up[0]]; parent != nil {
					up = append(up, parent.parents...)
				}
			}
		}
	}
}

// fill marks as the base's each table that check's piece writes, where the piece read a relation
// that counted as the base's right before it (its count of scans grew, every partition and child
// being scanned with pruning off), so a fill whose filter the seeded row does not meet counts too,
// or where a pinned setting moved (moved), since its counts then need not move. A written target
// counts by the name PostgreSQL resolves it to, a view's tables for an updatable view, at top
// level, in a do body the piece runs or in the body of a function it calls as the catalog holds
// that function at the statement (reachOf). Where the piece holds a write or a call the rule cannot
// resolve, every table the change created counts, since any of them may be the one it filled.
func (r *addedRule) fill(ctx context.Context, q pgmigrate.Querier, check *pieceCheck, now activity, snapshot ruleSnapshot, moved bool, reach func() (pieceReach, error)) error {
	read := moved
	for oid, count := range now.scans {
		read = read || count > check.activity.scans[oid] && r.counts(check.before, oid)
	}
	if !read {
		return nil
	}
	reached, err := reach()
	if err != nil {
		return err
	}
	if reached.unresolved != "" {
		for oid, rel := range snapshot.rels {
			if (rel.kind == "r" || rel.kind == "p") && !r.base[oid] {
				r.marked[oid] = true
			}
		}
		return nil
	}
	for _, statement := range reached.statements {
		var written []pgmigrate.RelationName
		switch s := statement.(type) {
		case pgmigrate.DML:
			written = s.Writes
		case pgmigrate.CreateTable:
			written = []pgmigrate.RelationName{s.Table}
		}
		for _, name := range written {
			oid, err := resolve(ctx, q, name)
			if err != nil {
				return err
			}
			tables, err := viewTables(ctx, q, oid)
			if err != nil {
				return err
			}
			for _, table := range tables {
				r.marked[table] = true
			}
		}
	}
	return nil
}

// pieceReach is what a piece runs as the reader and the catalog read it at its statement: each
// statement it runs, at top level, in a do body or in the body of a function it calls, as the
// catalog then holds that function (catalogDefine), and why it holds a write or a call the rule
// cannot resolve, "" where it holds none: a write into a table an execute template leaves to its
// arguments, an execute of SQL the reader does not read, a call of a pg_catalog function that runs
// a query it is given, or a call pgmigrate.FollowCalls cannot follow.
type pieceReach struct {
	statements []pgmigrate.Statement
	unresolved string
}

// reachOf reads piece's reach on q the first time the func it returns is called, and answers that
// reading at each call.
func reachOf(ctx context.Context, q pgmigrate.Querier, piece pgmigrate.Piece) func() (pieceReach, error) {
	var reached pieceReach
	var err error
	read := false
	return func() (pieceReach, error) {
		if !read {
			read = true
			reached, err = readReach(ctx, q, piece)
		}
		return reached, err
	}
}

// readReach reads piece's reach (pieceReach) on q.
func readReach(ctx context.Context, q pgmigrate.Querier, piece pgmigrate.Piece) (pieceReach, error) {
	var reached pieceReach
	unresolved := func(why string) {
		if reached.unresolved == "" {
			reached.unresolved = why
		}
	}
	for _, placed := range piece.Placed {
		reached.statements = append(reached.statements, placed.Statement)
	}
	queries := pgmigrate.QueryFunctions()
	for _, call := range piece.Calls {
		if (call.Schema == "" || call.Schema == "pg_catalog") && slices.Contains(queries, call.Name) {
			unresolved("a call of " + call.String() + ", which runs a query it is given")
		}
	}
	var failed error
	followed, err := pgmigrate.FollowCalls(piece.Calls, catalogDefine(ctx, q, &failed))
	if failed != nil {
		return reached, failed
	}
	if err != nil {
		unresolved(err.Error())
	}
	for _, f := range followed {
		reached.statements = append(reached.statements, f.Statement)
	}
	for _, statement := range reached.statements {
		switch s := statement.(type) {
		case pgmigrate.DML:
			for _, name := range s.Writes {
				if name.Placeholder != "" {
					unresolved("a write into a table an execute template leaves to its argument (" + name.Placeholder + ")")
				}
			}
		case pgmigrate.DynamicSQL:
			unresolved("an execute of SQL the reader does not read")
		}
	}
	return reached, nil
}

// catalogDefine is pgmigrate.FollowCalls' lookup over the catalog q reads now: every overload of a
// called name of public that no extension owns, as PostgreSQL writes it (catalogDefinitionsQuery,
// catalogFunction), read once for each name. A read that fails is kept in failed, and every later
// lookup then finds nothing.
func catalogDefine(ctx context.Context, q pgmigrate.Querier, failed *error) func(pgmigrate.RelationName) []pgmigrate.CreateFunction {
	read := map[string][]pgmigrate.CreateFunction{}
	return func(call pgmigrate.RelationName) []pgmigrate.CreateFunction {
		if !inPublic(call) || *failed != nil {
			return nil
		}
		if found, ok := read[call.Name]; ok {
			return found
		}
		rows, err := q.Query(ctx, catalogDefinitionsQuery, []string{call.Name})
		if err != nil {
			*failed = fmt.Errorf("read the definitions of %s: %w", call.Name, err)
			return nil
		}
		var found []pgmigrate.CreateFunction
		var name, oid, text string
		if _, err := pgx.ForEachRow(rows, []any{&name, &oid, &text}, func() error {
			found = append(found, catalogFunction(name, oid, text))
			return nil
		}); err != nil {
			*failed = fmt.Errorf("read the definitions of %s: %w", call.Name, err)
			return nil
		}
		read[call.Name] = found
		return found
	}
}

// counts says whether the relation oid counts as the base's in snapshot: its oid, or one of a
// table it is a partition or an inheritance child of, at any depth, was the base's or a table the
// change filled from it, or so was a member of its tree, or a member of its tree holds a row. An
// index counts with its table.
func (r *addedRule) counts(snapshot ruleSnapshot, oid int64) bool {
	rel := snapshot.rels[oid]
	if rel == nil {
		return false
	}
	if rel.table != 0 {
		oid, rel = rel.table, snapshot.rels[rel.table]
		if rel == nil {
			return false
		}
	}
	if rel.tree {
		return true
	}
	for _, next := range []func(int64) []int64{
		func(o int64) []int64 {
			if parent := snapshot.rels[o]; parent != nil {
				return parent.parents
			}
			return nil
		},
		func(o int64) []int64 { return snapshot.children[o] },
	} {
		seen := map[int64]bool{}
		for walk := []int64{oid}; len(walk) > 0; walk = walk[1:] {
			o := walk[0]
			if seen[o] {
				continue
			}
			seen[o] = true
			if r.base[o] || r.marked[o] {
				return true
			}
			walk = append(walk, next(o)...)
		}
	}
	return false
}

// where names the relation oid in snapshot as a refusal does: its name, and whether it counts as
// the base's.
func (r *addedRule) where(snapshot ruleSnapshot, oid int64) string {
	name := "a relation the catalog does not hold"
	if rel := snapshot.rels[oid]; rel != nil {
		name = rel.name
	}
	if r.counts(snapshot, oid) {
		return name + ", a relation of its base"
	}
	return name + ", a table the change creates that holds no row"
}

// judgeKind judges j, a statement of m, by its kind on the relation its written name resolves to
// in snapshot: a build of an index that is not unique without concurrently, other than on only a
// partitioned table, and a reindex, of a relation of the base are refused, waived or not; a unique
// key, a primary-key or exclusion constraint and an index's alter on a relation of the base, and a
// cluster, a table rewrite form, an attach, a partition of and a reindex on any table, pass only
// with the waiver, and so does a type change the guard counts as a rewrite form (typeChangeWhy). A
// marked build passes. It answers the refusal, or "", and the tables of an added column and of a
// type change the guard admits, which judgeEffect judges by what PostgreSQL did to them.
func (r *addedRule) judgeKind(ctx context.Context, q pgmigrate.Querier, m pgmigrate.Migration, j judged, snapshot ruleSnapshot) (string, []rewriteCheck, error) {
	at := func(n pgmigrate.RelationName) (int64, bool, error) {
		oid, err := resolve(ctx, q, n)
		return oid, oid != 0 && r.counts(snapshot, oid), err
	}
	switch s := j.statement.(type) {
	case pgmigrate.IndexBuildStatement:
		if s.Concurrent && m.NonTransactional {
			return "", nil, nil
		}
		oid, base, err := at(s.Table)
		if err != nil || !base {
			return "", nil, err
		}
		onOnly := s.Only && snapshot.rels[oid].kind == "p"
		switch {
		case !s.Unique && !onOnly:
			return fmt.Sprintf("%s runs %s, which no waiver admits: %s", m.Name, buildForm(s, r.where(snapshot, oid)), markedBuildRoute), nil, nil
		case s.Unique && !j.waived:
			return fmt.Sprintf("%s runs %s: %s", m.Name, buildForm(s, r.where(snapshot, oid)), uniqueBuildRoute), nil, nil
		}
	case pgmigrate.AddIndexConstraint:
		oid, base, err := at(s.Table)
		if err != nil || !base || j.waived {
			return "", nil, err
		}
		route := reviewedRoute
		if s.Kind == pgmigrate.ConstraintUnique {
			route = uniqueBuildRoute
		}
		return fmt.Sprintf("%s adds a %s constraint%s to %s: %s", m.Name, s.Kind, prefixed(" ", s.Name), r.where(snapshot, oid), route), nil, nil
	case pgmigrate.AddColumn:
		oid, base, err := at(s.Table)
		if err != nil || j.waived {
			return "", nil, err
		}
		switch {
		case base && s.Column.Unique:
			return fmt.Sprintf("%s adds the column %s with an inline unique to %s: %s", m.Name, s.Column.Name, r.where(snapshot, oid), uniqueBuildRoute), nil, nil
		case base && s.Column.PrimaryKey:
			return fmt.Sprintf("%s adds the column %s as a primary key to %s: %s", m.Name, s.Column.Name, r.where(snapshot, oid), reviewedRoute), nil, nil
		case columnRewriteForm(s.Column) != "":
			return fmt.Sprintf("%s adds the column %s %s to %s, which rewrites the table: %s", m.Name, s.Column.Name, columnRewriteForm(s.Column), s.Table.String(), reviewedRoute), nil, nil
		}
		if oid != 0 {
			return "", []rewriteCheck{{table: oid, column: s.Column.Name}}, nil
		}
	case pgmigrate.ReindexTable:
		oid, base, err := at(s.Table)
		switch {
		case err != nil:
			return "", nil, err
		case base:
			return fmt.Sprintf("%s runs reindex table on %s, which no waiver admits: %s", m.Name, r.where(snapshot, oid), reindexBuildRoute), nil, nil
		case !j.waived:
			return fmt.Sprintf("%s runs reindex table on %s: %s", m.Name, r.where(snapshot, oid), definitionsRoute), nil, nil
		}
	case pgmigrate.ReindexIndex:
		oid, base, err := at(s.Index)
		switch {
		case err != nil:
			return "", nil, err
		case base:
			return fmt.Sprintf("%s runs reindex index %s of %s, which no waiver admits: %s", m.Name, s.Index.String(), r.where(snapshot, snapshot.rels[oid].table), reindexBuildRoute), nil, nil
		case !j.waived:
			return fmt.Sprintf("%s runs reindex index %s: %s", m.Name, s.Index.String(), definitionsRoute), nil, nil
		}
	case pgmigrate.AlterIndexOther:
		oid, base, err := at(s.Index)
		if err != nil || !base || j.waived {
			return "", nil, err
		}
		return fmt.Sprintf("%s runs alter index %s of %s: %s", m.Name, s.Index.String(), r.where(snapshot, snapshot.rels[oid].table), reviewedRoute), nil, nil
	case pgmigrate.ClusterTable:
		if !j.waived {
			return fmt.Sprintf("%s runs cluster on %s: %s", m.Name, s.Table.String(), reviewedRoute), nil, nil
		}
	case pgmigrate.TableRewrite:
		if !j.waived {
			return fmt.Sprintf("%s runs %s on %s: %s", m.Name, s.Kind, s.Table.String(), reviewedRoute), nil, nil
		}
	case pgmigrate.AlterColumnType:
		oid, err := resolve(ctx, q, s.Table)
		if err != nil || oid == 0 || j.waived {
			return "", nil, err
		}
		form := fmt.Sprintf("alter column %s type %s on %s", s.Column, s.Type, s.Table.String())
		why, err := typeChangeWhy(ctx, q, s)
		if err != nil {
			return "", nil, err
		}
		if why != "" {
			return fmt.Sprintf("%s runs %s, which the guard counts as a rewrite form at the statement (%s): %s", m.Name, form, why, reviewedRoute), nil, nil
		}
		return "", []rewriteCheck{{table: oid, form: form, indexes: true}}, nil
	case pgmigrate.AttachPartition:
		if !j.waived {
			return fmt.Sprintf("%s attaches to %s the partition %s: %s", m.Name, s.Table.String(), s.Partition.String(), definitionsRoute), nil, nil
		}
	case pgmigrate.CreateTable:
		if s.PartitionOf != (pgmigrate.RelationName{}) && !j.waived {
			return fmt.Sprintf("%s creates %s as a partition of %s: %s", m.Name, s.Table.String(), s.PartitionOf.String(), definitionsRoute), nil, nil
		}
	}
	return "", nil, nil
}

// typeChangeWhy is why the guard counts s, a type change, as a rewrite form right now, whatever the
// table's size: its entry's reason the statement's text gives (alterColumnTypeCheck), else its
// condition, which the guard's own measure (stepVerdict) reads from the catalog, at any size; "" where
// the guard admits it. A change the guard refuses there can leave the table and its indexes as they
// were, as a new collation of an unindexed column does, so no effect after it shows one.
func typeChangeWhy(ctx context.Context, q pgmigrate.Querier, s pgmigrate.AlterColumnType) (string, error) {
	entry := alterColumnTypeCheck(s)
	if entry.condition == "" {
		return entry.why, nil
	}
	var why *string
	verdict := stepVerdict(measure{relation: s.Table.Name, tree: true, condition: entry.condition, anySize: true}, 0)
	if err := q.QueryRow(ctx, "select "+verdict+"->>'why'").Scan(&why); err != nil {
		return "", fmt.Errorf("read the guard's condition of the type change of %s.%s: %w", s.Table.String(), s.Column, err)
	}
	if why == nil {
		return "", nil
	}
	return *why, nil
}

// columnRewriteForm is the rewrite form the reader's text gives an added column, whatever the
// table holds: identity, stored generated, or of a serial type; "" for none. A volatile default
// or a constrained domain, the column's or its domain's, the catalog shows instead (judgeEffect),
// and a virtual generated column rewrites nothing.
func columnRewriteForm(column pgmigrate.AddedColumn) string {
	switch {
	case column.Identity:
		return "as an identity"
	case column.StoredGenerated:
		return "stored generated"
	case pgmigrate.IsSerialType(column.Type):
		return "of the serial type " + column.Type
	}
	return ""
}

// judgeEffect judges what check's piece did to the catalog, snapshot after it, where no waiver
// stands before it; each of these needs the waiver. A table of an added column or of a type change
// whose tree holds, after it, a new file or a new index's storage (rewritten), whatever rows it
// holds, and an added column whose default calls a pg_catalog function that runs a query or reads
// a relation it is given (pgmigrate.QueryFunctions), which counts as volatile, are rewrites. So is
// a table that holds a row before and after it and has a new file, but for one a truncate emptied
// wherever the piece ran it (emptied). A new unique, primary-key or exclusion index of a relation
// of the base needs the waiver too (newIndexRefusal), and so does a new stored expression or column
// that depends on a counted function (tiedObjects), the expression or predicate of a marked build
// the step recorded owed among them (owedBuildTies).
func (r *addedRule) judgeEffect(ctx context.Context, q pgmigrate.Querier, check *pieceCheck, now activity, snapshot ruleSnapshot, reach func() (pieceReach, error)) (string, error) {
	form, name := pieceForm(check.piece), check.migration.Name
	for _, rewrite := range check.rewrites {
		what := cmp.Or(rewrite.form, form)
		if how := rewritten(check.before, snapshot, rewrite.table, rewrite.indexes); how != "" {
			return fmt.Sprintf("%s runs %s, after which %s: %s", name, what, how, reviewedRoute), nil
		}
		if rewrite.column == "" {
			continue
		}
		call, err := defaultQueryCall(ctx, q, rewrite.table, rewrite.column)
		if err != nil {
			return "", err
		}
		if call != "" {
			return fmt.Sprintf("%s runs %s, whose default calls %s, a pg_catalog function that runs a query or reads a relation it is given, which counts as volatile, so the column rewrites the table: %s", name, what, call, reviewedRoute), nil
		}
	}
	var emptied map[int64]bool
	for _, oid := range slices.Sorted(maps.Keys(check.before.rels)) {
		before, after := check.before.rels[oid], snapshot.rels[oid]
		if before.kind != "r" || after == nil || !before.own || !after.own || !newFile(check.before, snapshot, oid) {
			continue
		}
		if emptied == nil {
			var err error
			if emptied, err = emptiedTables(ctx, q, check, now, reach); err != nil {
				return "", err
			}
		}
		if !emptied[oid] {
			return fmt.Sprintf("%s runs %s, after which %s, which held a row before it and holds one after it, has a new file, so it rewrote the table: %s", name, form, after.name, reviewedRoute), nil
		}
	}
	if refusal := r.newIndexRefusal(check, snapshot, true); refusal != "" {
		return refusal, nil
	}
	tied, err := owedBuildTies(ctx, q, check)
	if err != nil {
		return "", err
	}
	if tied == nil {
		tied = snapshot.tied
	}
	for _, key := range slices.Sorted(maps.Keys(tied)) {
		if _, held := check.before.tied[key]; !held {
			return fmt.Sprintf("%s runs %s, after which %s, which PostgreSQL ties to a function outside pg_catalog or to one that runs a query or reads a relation given to it: %s", name, form, tied[key], functionRoute), nil
		}
	}
	return "", nil
}

// newFile says whether the relation oid has, in after, another file than it had in before.
func newFile(before, after ruleSnapshot, oid int64) bool {
	was, is := before.rels[oid], after.rels[oid]
	return was != nil && is != nil && was.filenode != is.filenode && is.filenode != 0
}

// rewritten says how PostgreSQL rewrote the table oid or a member of its tree, as before holds the
// tree, between before and after: a table of the tree in a new file, or, where indexes, an index of
// one in storage that no index of the tree had before; "" where it did neither.
func rewritten(before, after ruleSnapshot, oid int64, indexes bool) string {
	tree := []int64{oid}
	for i := 0; i < len(tree); i++ {
		tree = append(tree, before.children[tree[i]]...)
	}
	for _, table := range tree {
		if newFile(before, after, table) {
			return "PostgreSQL holds " + after.rels[table].name + " in a new file, so it rewrote the table"
		}
	}
	if !indexes {
		return ""
	}
	stored := map[int64]bool{}
	for _, rel := range before.rels {
		if rel.kind == "i" && slices.Contains(tree, rel.table) {
			stored[rel.filenode] = true
		}
	}
	for _, index := range slices.Sorted(maps.Keys(after.rels)) {
		rel := after.rels[index]
		if rel.kind == "i" && slices.Contains(tree, rel.table) && !stored[rel.filenode] {
			return "PostgreSQL holds the index " + rel.name + " of " + after.rels[rel.table].name + " in new storage, so it rebuilt the index"
		}
	}
	return ""
}

// defaultQueryCall is the first function of pgmigrate.QueryFunctions that the default of the
// column of table, as PostgreSQL stores it (the funcid and opfuncid of pg_attrdef.adbin, since
// pg_depend records no dependency on a pg_catalog function), calls, or "".
func defaultQueryCall(ctx context.Context, q pgmigrate.Querier, table int64, column string) (string, error) {
	var calls []string
	err := q.QueryRow(ctx, `select array(select p.proname::text
		from pg_attribute a
		join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
		cross join lateral regexp_matches(d.adbin::text, ':(funcid|opfuncid) ([0-9]+)', 'g') as m(match)
		join pg_proc p on p.oid = (m.match)[2]::oid
		where a.attrelid = $1 and a.attname = $2 and p.pronamespace = 'pg_catalog'::regnamespace and p.proname = any($3::text[])
		order by 1)`, table, column, pgmigrate.QueryFunctions()).Scan(&calls)
	if err != nil || len(calls) == 0 {
		return "", err
	}
	return "pg_catalog." + calls[0], nil
}

// emptiedTables is each table a truncate empties that check's piece runs, at top level, in a body
// or in a function it calls (its reach), or that a trigger function the catalog holds on a table
// the piece wrote runs, with each function it calls; the written tables are those whose count of
// rows written in the transaction (pg_stat_xact_user_tables) the piece moved. A body the rule cannot
// follow empties nothing.
func emptiedTables(ctx context.Context, q pgmigrate.Querier, check *pieceCheck, now activity, reach func() (pieceReach, error)) (map[int64]bool, error) {
	reached, err := reach()
	if err != nil {
		return nil, err
	}
	statements := reached.statements
	var written []int64
	for oid, count := range now.writes {
		if count != check.activity.writes[oid] {
			written = append(written, oid)
		}
	}
	if len(written) > 0 {
		var names []string
		if err := q.QueryRow(ctx, `select array(select distinct p.proname::text
			from pg_trigger g join pg_proc p on p.oid = g.tgfoid
			where not g.tgisinternal and g.tgrelid::int8 = any($1::int8[]) and p.pronamespace = 'public'::regnamespace)`, written).Scan(&names); err != nil {
			return nil, fmt.Errorf("read the trigger functions of the tables %s wrote: %w", check.migration.Name, err)
		}
		calls := make([]pgmigrate.RelationName, len(names))
		for i, name := range names {
			calls[i] = pgmigrate.RelationName{Name: name}
		}
		var failed error
		followed, err := pgmigrate.FollowCalls(calls, catalogDefine(ctx, q, &failed))
		if failed != nil {
			return nil, failed
		}
		if err == nil {
			for _, f := range followed {
				statements = append(statements, f.Statement)
			}
		}
	}
	emptied := map[int64]bool{}
	for _, statement := range statements {
		if s, ok := statement.(pgmigrate.Truncate); ok {
			oid, err := resolve(ctx, q, s.Table)
			if err != nil {
				return nil, err
			}
			emptied[oid] = true
		}
	}
	return emptied, nil
}

// newIndexRefusal refuses check's piece where a relation of the base holds, after it, an index with
// storage that it did not hold before: where unique is false, one that is no key, which no waiver
// admits, as a plain build of a table of the base; where unique is true, a unique, primary-key or
// exclusion one, which needs the waiver. An attach, a partition of and a type change, which build a
// table's indexes from the definitions the catalog holds, are judged by their kind and their
// rewrite instead.
func (r *addedRule) newIndexRefusal(check *pieceCheck, snapshot ruleSnapshot, unique bool) string {
	for _, placed := range check.piece.Placed {
		switch s := placed.Statement.(type) {
		case pgmigrate.AttachPartition, pgmigrate.AlterColumnType:
			return ""
		case pgmigrate.CreateTable:
			if s.PartitionOf != (pgmigrate.RelationName{}) {
				return ""
			}
		}
	}
	for _, oid := range slices.Sorted(maps.Keys(snapshot.rels)) {
		rel := snapshot.rels[oid]
		if rel.kind != "i" || check.before.rels[oid] != nil || (rel.key != "") != unique || !r.counts(snapshot, rel.table) {
			continue
		}
		switch rel.key {
		case "":
			return fmt.Sprintf("%s runs %s, after which %s, holds the new index %s, which no waiver admits: %s", check.migration.Name, pieceForm(check.piece), r.where(snapshot, rel.table), rel.name, markedBuildRoute)
		case "unique":
			return fmt.Sprintf("%s runs %s, after which %s, holds the new unique index %s: %s", check.migration.Name, pieceForm(check.piece), r.where(snapshot, rel.table), rel.name, uniqueBuildRoute)
		default:
			return fmt.Sprintf("%s runs %s, after which %s, holds the new %s index %s: %s", check.migration.Name, pieceForm(check.piece), r.where(snapshot, rel.table), rel.key, rel.name, reviewedRoute)
		}
	}
	return ""
}

// owedBuildTies is what tiedObjects reads with the index of check's piece built, where the piece is
// a marked build that the step recorded owed, so the catalog holds no index of its name after it:
// the build without concurrently in a transaction the rule rolls back, so the expression and
// predicate it would store are judged as where the step builds it. Nil for any other piece.
func owedBuildTies(ctx context.Context, q pgmigrate.Querier, check *pieceCheck) (map[string]string, error) {
	if !check.migration.NonTransactional {
		return nil, nil
	}
	var build *pgmigrate.IndexBuildStatement
	for _, placed := range check.piece.Placed {
		if s, ok := placed.Statement.(pgmigrate.IndexBuildStatement); ok && !placed.InBody && s.Concurrent {
			build = &s
		}
	}
	if build == nil {
		return nil, nil
	}
	if oid, err := resolve(ctx, q, build.Index); err != nil || oid != 0 {
		return nil, err
	}
	conn, ok := q.(interface {
		Begin(context.Context) (pgx.Tx, error)
	})
	if !ok {
		return nil, fmt.Errorf("%s's marked build runs on a connection that opens no transaction, where the rule would build its index to read what it stores", check.migration.Name)
	}
	text, err := withoutConcurrently(check.piece.Text)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", check.migration.Name, err)
	}
	trial, err := conn.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin the trial build of %s: %w", build.Index.String(), err)
	}
	defer func() { _ = trial.Rollback(ctx) }()
	if _, err := trial.Exec(ctx, text); err != nil {
		return nil, fmt.Errorf("build %s without concurrently, in a transaction the rule rolls back, to read what its expression and predicate depend on: %w", build.Index.String(), err)
	}
	return readTied(ctx, trial)
}

// withoutConcurrently is text, a marked build, with its first concurrently left out, its tokens
// joined by spaces.
func withoutConcurrently(text string) (string, error) {
	tokens, err := pgmigrate.SignificantTokens(text)
	if err != nil {
		return "", err
	}
	texts := make([]string, 0, len(tokens))
	cut := false
	for _, token := range tokens {
		if !cut && token.Kind == pgmigrate.TokenWord && token.Value == "concurrently" {
			cut = true
			continue
		}
		texts = append(texts, token.Text)
	}
	return strings.Join(texts, " "), nil
}

// markedBuildBytes is the size the step compares with the bound for a marked build of table: one
// above the bound for a table that counts as the base's, so its build is recorded owed as on a
// deployed database, and its real size otherwise (tableBytes).
func (r *addedRule) markedBuildBytes(ctx context.Context, q pgmigrate.Querier, table string) (int64, error) {
	start := time.Now()
	defer func() { r.reads += time.Since(start) }()
	snapshot, err := readRelations(ctx, q)
	if err != nil {
		return 0, err
	}
	var oid *int64
	if err := q.QueryRow(ctx, "select to_regclass($1)::oid::int8", table).Scan(&oid); err != nil {
		return 0, fmt.Errorf("resolve %s: %w", table, err)
	}
	if oid != nil && r.counts(snapshot, *oid) {
		return r.bound + 1, nil
	}
	return tableBytes(ctx, q, table)
}

// resolve is the oid of the relation of public that n names now, or 0 where it names none, names
// another schema's or is a placeholder.
func resolve(ctx context.Context, q pgmigrate.Querier, n pgmigrate.RelationName) (int64, error) {
	if !n.Known() || n.Schema != "" {
		return 0, nil
	}
	var oid *int64
	if err := q.QueryRow(ctx, "select to_regclass($1)::oid::int8", pgx.Identifier{"public", n.Name}.Sanitize()).Scan(&oid); err != nil {
		return 0, fmt.Errorf("resolve %s: %w", n.Name, err)
	}
	if oid == nil {
		return 0, nil
	}
	return *oid, nil
}

// readRelations reads each table and index of public, with whether each table holds a row.
func readRelations(ctx context.Context, q pgmigrate.Querier) (ruleSnapshot, error) {
	snapshot := ruleSnapshot{rels: map[int64]*ruleRelation{}, children: map[int64][]int64{}}
	rows, err := q.Query(ctx, `select c.oid::int8, c.relname::text, c.relkind::text, c.relfilenode::int8, coalesce(x.indrelid::int8, 0),
			array(select h.inhparent::int8 from pg_inherits h where h.inhrelid = c.oid order by h.inhseqno),
			case when x.indisprimary then 'primary key' when x.indisexclusion then 'exclusion' when x.indisunique then 'unique' else '' end
		from pg_class c
		join pg_namespace n on n.oid = c.relnamespace
		left join pg_index x on x.indexrelid = c.oid
		where n.nspname = 'public' and c.relkind in ('r', 'p', 'i', 'I')`)
	if err != nil {
		return snapshot, fmt.Errorf("read the relations of public: %w", err)
	}
	var oid int64
	rel := ruleRelation{}
	if _, err := pgx.ForEachRow(rows, []any{&oid, &rel.name, &rel.kind, &rel.filenode, &rel.table, &rel.parents, &rel.key}, func() error {
		read := rel
		read.parents = slices.Clone(rel.parents)
		snapshot.rels[oid] = &read
		for _, parent := range read.parents {
			snapshot.children[parent] = append(snapshot.children[parent], oid)
		}
		return nil
	}); err != nil {
		return snapshot, fmt.Errorf("read the relations of public: %w", err)
	}
	var probes []string
	for _, oid := range slices.Sorted(maps.Keys(snapshot.rels)) {
		if rel := snapshot.rels[oid]; rel.kind == "r" || rel.kind == "p" {
			name := pgx.Identifier{"public", rel.name}.Sanitize()
			probes = append(probes, fmt.Sprintf("select %d::int8, exists (select from only %s), exists (select from %s)", oid, name, name))
		}
	}
	if len(probes) == 0 {
		return snapshot, nil
	}
	return snapshot, probeRows(ctx, q, strings.Join(probes, " union all "), snapshot)
}

// probeRows runs probes, which answer for each table whether it holds a row of its own and whether
// a member of its tree does, into snapshot.
func probeRows(ctx context.Context, q pgmigrate.Querier, probes string, snapshot ruleSnapshot) error {
	rows, err := q.Query(ctx, probes)
	if err != nil {
		return fmt.Errorf("read which tables hold a row: %w", err)
	}
	var oid int64
	var own, tree bool
	if _, err := pgx.ForEachRow(rows, []any{&oid, &own, &tree}, func() error {
		snapshot.rels[oid].own, snapshot.rels[oid].tree = own, tree
		return nil
	}); err != nil {
		return fmt.Errorf("read which tables hold a row: %w", err)
	}
	return nil
}

// viewTables is the tables of public that writing into the relation oid writes: a view's, through
// each view below it, or oid itself; none for 0.
func viewTables(ctx context.Context, q pgmigrate.Querier, oid int64) ([]int64, error) {
	if oid == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `with recursive below(oid) as (
			select $1::oid
			union
			select d.refobjid from below b
			join pg_class v on v.oid = b.oid and v.relkind = 'v'
			join pg_rewrite w on w.ev_class = v.oid
			join pg_depend d on d.classid = 'pg_rewrite'::regclass and d.objid = w.oid and d.refclassid = 'pg_class'::regclass and d.refobjid <> v.oid
		)
		select b.oid::int8 from below b join pg_class c on c.oid = b.oid where c.relkind in ('r', 'p')`, oid)
	if err != nil {
		return nil, fmt.Errorf("read the tables below the relation %d: %w", oid, err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("read the tables below the relation %d: %w", oid, err)
	}
	return tables, nil
}

// readSnapshot reads the relations of public (readRelations) and each stored expression or column
// that depends on a counted function (readTied).
func readSnapshot(ctx context.Context, q pgmigrate.Querier) (ruleSnapshot, error) {
	snapshot, err := readRelations(ctx, q)
	if err != nil {
		return snapshot, err
	}
	snapshot.tied, err = readTied(ctx, q)
	return snapshot, err
}

// readTied reads each stored expression or column that depends on a counted function
// (tiedObjects), by its key, to what it is and what it depends on.
func readTied(ctx context.Context, q pgmigrate.Querier) (map[string]string, error) {
	tied := map[string]string{}
	rows, err := q.Query(ctx, tiedObjects, pgmigrate.QueryFunctions())
	if err != nil {
		return nil, fmt.Errorf("read what the stored expressions depend on: %w", err)
	}
	var key, what, on string
	if _, err := pgx.ForEachRow(rows, []any{&key, &what, &on}, func() error {
		if _, ok := tied[key]; !ok {
			tied[key] = what + " depends on " + on
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read what the stored expressions depend on: %w", err)
	}
	return tied, nil
}

// tiedObjects reads, for each default, constraint (an exclusion constraint's operators among its
// dependencies), index (its expressions, predicate and exclusion elements), partition key and
// column of a table of public, each counted object it depends on (pg_depend): a function outside
// pg_catalog, or one of pgmigrate.QueryFunctions ($1), other than nextval, currval and setval; a
// function whose parameter default depends on a counted object; an operator or a cast whose
// function is counted; and a domain whose default or a constraint depends on a counted object, or
// whose base type is such a domain. Its key changes with the object: a default's, constraint's or
// index's oid, a partitioned table's, and a column's table, number and type.
const tiedObjects = `with recursive edge(from_class, from_obj, to_class, to_obj) as (
		select d.refclassid, d.refobjid, d.classid, d.objid
		from pg_depend d join pg_type t on d.classid = 'pg_type'::regclass and t.oid = d.objid and t.typtype = 'd'
		where d.refclassid in ('pg_proc'::regclass, 'pg_operator'::regclass, 'pg_type'::regclass, 'pg_cast'::regclass)
		union all
		select d.refclassid, d.refobjid, d.classid, d.objid
		from pg_depend d
		where d.classid = 'pg_proc'::regclass
			and d.refclassid in ('pg_proc'::regclass, 'pg_operator'::regclass, 'pg_type'::regclass, 'pg_cast'::regclass)
		union all
		select d.refclassid, d.refobjid, 'pg_type'::regclass, c.contypid
		from pg_constraint c join pg_depend d on d.classid = 'pg_constraint'::regclass and d.objid = c.oid
		where c.contypid <> 0
		union all
		select 'pg_proc'::regclass, o.oprcode, 'pg_operator'::regclass, o.oid
		from pg_operator o where o.oprcode <> 0
		union all
		select 'pg_proc'::regclass, c.castfunc, 'pg_cast'::regclass, c.oid
		from pg_cast c where c.castfunc <> 0
	), counted(cls, obj) as (
		select 'pg_proc'::regclass, p.oid
		from pg_proc p join pg_namespace n on n.oid = p.pronamespace
		where case when n.nspname = 'pg_catalog' then p.proname = any($1::text[]) else true end
			and not (n.nspname = 'pg_catalog' and p.proname in ('nextval', 'currval', 'setval'))
		union
		select e.to_class, e.to_obj from edge e join counted c on c.cls = e.from_class and c.obj = e.from_obj
	), stored(key, what, ref_class, ref_obj) as (
		select 'default ' || ad.oid, pg_describe_object('pg_attrdef'::regclass, ad.oid, 0), d.refclassid, d.refobjid
		from pg_attrdef ad
		join pg_class c on c.oid = ad.adrelid join pg_namespace n on n.oid = c.relnamespace and n.nspname = 'public'
		join pg_depend d on d.classid = 'pg_attrdef'::regclass and d.objid = ad.oid
		union all
		select 'constraint ' || co.oid, pg_describe_object('pg_constraint'::regclass, co.oid, 0), d.refclassid, d.refobjid
		from pg_constraint co
		join pg_class c on c.oid = co.conrelid join pg_namespace n on n.oid = c.relnamespace and n.nspname = 'public'
		join pg_depend d on d.classid = 'pg_constraint'::regclass and d.objid = co.oid
		union all
		select 'index ' || x.indexrelid, pg_describe_object('pg_class'::regclass, x.indexrelid, 0), d.refclassid, d.refobjid
		from pg_index x
		join pg_class c on c.oid = x.indexrelid join pg_namespace n on n.oid = c.relnamespace and n.nspname = 'public'
		join pg_depend d on d.classid = 'pg_class'::regclass and d.objid = x.indexrelid
		union all
		select 'partition key ' || pt.partrelid, 'the partition key of ' || pg_describe_object('pg_class'::regclass, pt.partrelid, 0), d.refclassid, d.refobjid
		from pg_partitioned_table pt
		join pg_class c on c.oid = pt.partrelid join pg_namespace n on n.oid = c.relnamespace and n.nspname = 'public'
		join pg_depend d on d.classid = 'pg_class'::regclass and d.objid = pt.partrelid and d.objsubid = 0
		union all
		select 'column ' || a.attrelid || '.' || a.attnum || ' ' || a.atttypid, pg_describe_object('pg_class'::regclass, a.attrelid, a.attnum), 'pg_type'::regclass, a.atttypid
		from pg_attribute a
		join pg_class c on c.oid = a.attrelid and c.relkind in ('r', 'p') join pg_namespace n on n.oid = c.relnamespace and n.nspname = 'public'
		where a.attnum > 0 and not a.attisdropped
	)
	select s.key, s.what, pg_describe_object(s.ref_class, s.ref_obj, 0)
	from stored s join counted c on c.cls = s.ref_class and c.obj = s.ref_obj
	order by s.key`

// readActivity reads what the transaction q runs in has done to each table, each table's count of
// sequential and index scans and of rows written, and the value of each pinned setting. It reads no
// relation of public.
func readActivity(ctx context.Context, q pgmigrate.Querier) (activity, error) {
	read := activity{scans: map[int64]int64{}, writes: map[int64]int64{}, settings: map[string]string{}}
	names := make([]string, len(pinnedSettings))
	for i, pinned := range pinnedSettings {
		names[i] = pinned.name
	}
	rows, err := q.Query(ctx, "select name::text, setting::text from pg_settings where name = any($1::text[])", names)
	if err != nil {
		return read, fmt.Errorf("read the pinned settings: %w", err)
	}
	var name, setting string
	if _, err := pgx.ForEachRow(rows, []any{&name, &setting}, func() error {
		read.settings[name] = setting
		return nil
	}); err != nil {
		return read, fmt.Errorf("read the pinned settings: %w", err)
	}
	rows, err = q.Query(ctx, `select relid::int8, coalesce(seq_scan, 0) + coalesce(idx_scan, 0), n_tup_ins + n_tup_upd + n_tup_del
		from pg_stat_xact_user_tables`)
	if err != nil {
		return read, fmt.Errorf("read the scans of the transaction: %w", err)
	}
	var oid, scans, writes int64
	if _, err := pgx.ForEachRow(rows, []any{&oid, &scans, &writes}, func() error {
		read.scans[oid], read.writes[oid] = scans, writes
		return nil
	}); err != nil {
		return read, fmt.Errorf("read the scans of the transaction: %w", err)
	}
	return read, nil
}

// movedSetting says which pinned setting after holds at another value than its pin and than before
// held, as a refusal says it, or "" where none does: the zero before asks whether any setting
// differs from its pin.
func movedSetting(before, after activity) string {
	for _, pinned := range pinnedSettings {
		if value := after.settings[pinned.name]; value != pinned.value && value != before.settings[pinned.name] {
			return fmt.Sprintf("%s is %q where CI pins it to %s", pinned.name, value, pinned.value)
		}
	}
	return ""
}

// buildForm writes s as a refusal names it, on table: create [unique] index [name] on [only] table.
func buildForm(s pgmigrate.IndexBuildStatement, table string) string {
	form := "create index"
	if s.Unique {
		form = "create unique index"
	}
	if s.Index.Known() || s.Index.Placeholder != "" {
		form += " " + s.Index.String()
	}
	if s.Only {
		return form + " on only " + table
	}
	return form + " on " + table
}

// pieceForm names a piece in a refusal: its first top-level statement's kind and written target
// where the rule judges its kind, else the start of its text.
func pieceForm(piece pgmigrate.Piece) string {
	for _, placed := range piece.Placed {
		if s, ok := placed.Statement.(pgmigrate.IndexBuildStatement); ok && !placed.InBody {
			return buildForm(s, s.Table.String())
		}
	}
	text := strings.Join(strings.Fields(piece.Text), " ")
	if len(text) > 80 {
		text = text[:80] + "…"
	}
	return strconv.Quote(text)
}

// prefixed is s after prefix, or "" where s is empty.
func prefixed(prefix, s string) string {
	if s == "" {
		return ""
	}
	return prefix + s
}

// addedRun is what runAdded found: each refusal, in the order found, once, and the time the
// migrations took to apply and the part of it the rule's catalog reads took.
type addedRun struct {
	refusals []string
	apply    time.Duration
	reads    time.Duration
}

// runAdded applies to store's database each migration of head it has not recorded, the change's
// added migrations, under addedRule. One run applies them all, so the guard reads them together
// first, as at the step, at the store's real bound. Each *LargeTableRefusal the guard or its
// measure gives is a refusal; where the run stopped at one, each added migration it neither
// refused nor applied is then applied alone, so the rule judges every migration it can, and one
// that then fails to apply is a refusal too.
func runAdded(t *testing.T, ctx context.Context, store *Store, head []pgmigrate.Migration) addedRun {
	t.Helper()
	recorded := map[int]bool{}
	for _, version := range recordedVersions(t, store) {
		recorded[version] = true
	}
	var added []pgmigrate.Migration
	for _, migration := range head {
		if !recorded[migration.Version] {
			added = append(added, migration)
		}
	}
	rule, err := newAddedRule(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	store.statementCheck, store.markedBuildBytes = rule, rule.markedBuildBytes
	start := time.Now()
	refused := map[string]bool{}
	var guardRefusals []string
	note := func(err error) bool {
		refusals := largeTableRefusals(err)
		for _, refusal := range refusals {
			refused[refusal.Migration] = true
			guardRefusals = append(guardRefusals, refusal.Error())
		}
		return len(refusals) > 0
	}
	if err := store.applyPending(ctx, head, func(version int) bool { return !recorded[version] }); err != nil {
		noted := note(err)
		var failures []string
		applied := recordedVersions(t, store)
		for _, migration := range added {
			if refused[migration.Name] || slices.Contains(applied, migration.Version) {
				continue
			}
			if err := store.applyPending(ctx, head, func(version int) bool { return version == migration.Version }); err != nil && !note(err) {
				failures = append(failures, fmt.Sprintf("%s does not apply over the database migrated from the base with the added migrations before it that apply: %v", migration.Name, err))
			}
		}
		if !noted && len(failures) == 0 {
			failures = append(failures, fmt.Sprintf("the added migrations do not apply over the database migrated from the base: %v", err))
		}
		rule.refusals = append(rule.refusals, failures...)
	}
	run := addedRun{apply: time.Since(start), reads: rule.reads}
	for _, refusal := range slices.Concat(guardRefusals, rule.refusals) {
		if !slices.Contains(run.refusals, refusal) {
			run.refusals = append(run.refusals, refusal)
		}
	}
	return run
}

// largeTableRefusals is each *LargeTableRefusal err holds, through every wrap and join.
func largeTableRefusals(err error) []*LargeTableRefusal {
	if refusal, ok := err.(*LargeTableRefusal); ok {
		return []*LargeTableRefusal{refusal}
	}
	var refusals []*LargeTableRefusal
	switch wrapped := err.(type) {
	case interface{ Unwrap() []error }:
		for _, each := range wrapped.Unwrap() {
			refusals = append(refusals, largeTableRefusals(each)...)
		}
	case interface{ Unwrap() error }:
		refusals = largeTableRefusals(wrapped.Unwrap())
	}
	return refusals
}

// seededBase is a database of the test's own, migrated by the runner through base's migrations,
// under admitted (nil for AdmittedAnySize), with a row in every table (migrateAndSeed), and a store
// on it. It answers the time the migrations took and the time the seed took.
func seededBase(t *testing.T, ctx context.Context, base fs.FS, admitted pgmigrate.AdmittedTexts) (*Store, time.Duration, time.Duration) {
	t.Helper()
	store := openEmptyTestStore(t)
	store.admitted = admitted
	_, migrated, seeded := migrateAndSeed(t, ctx, store, base)
	return store, migrated, seeded
}

// migrateAndSeed migrates store's database through base's migrations by the runner, with madeKeys
// reading which statement made each key, then writes a row into every table (seedEveryTable), and
// answers each key that holds its key for sure, by oid, with the statement that made it, and the
// time the migration and the seed took.
func migrateAndSeed(t *testing.T, ctx context.Context, store *Store, base fs.FS) (map[uint32]string, time.Duration, time.Duration) {
	t.Helper()
	start := time.Now()
	keys := &madeKeys{}
	store.statementCheck = keys
	if err := store.migrate(ctx, base); err != nil {
		t.Fatalf("migrate the database through the base: %v", err)
	}
	store.statementCheck = nil
	migrated := time.Since(start)
	made, err := keys.keys(ctx, store.Pool)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect to seed the database: %v", err)
	}
	start = time.Now()
	seeded := seedEveryTable(t.Logf)(ctx, conn)
	_ = conn.Close(ctx)
	if seeded != nil {
		t.Fatalf("seed the database migrated through the base: %v", seeded)
	}
	return made, migrated, time.Since(start)
}

// seededTemplate is a template database of this test binary: a set migrated by the runner from an
// empty database at the store's real bound and seeded (migrateAndSeed), closed to connections, each
// key of it that holds its key for sure, by oid, with the statement that made it (madeKeys; a
// file_copy clone keeps the oids), and the time its migration and its seed took. It is made once
// per binary for each set, by the first test that asks, and dropped with the template ladder's
// (migratedTemplates.dropAll), since the tests that copy it outlive the one that made it.
type seededTemplate struct {
	built    chan struct{}
	failed   bool
	name     string
	made     map[uint32]string
	migrated time.Duration
	seeded   time.Duration
}

// seededTemplates holds this binary's seeded templates by the set each holds.
var seededTemplates = struct {
	sync.Mutex
	sets map[string]*seededTemplate
}{sets: map[string]*seededTemplate{}}

// seededTemplateOf is the seeded template of set, which key names: the one an earlier test made,
// once its build ends, or one it makes on t's goroutine.
func seededTemplateOf(t *testing.T, key string, set fs.FS) seededTemplate {
	t.Helper()
	seededTemplates.Lock()
	if made, ok := seededTemplates.sets[key]; ok {
		seededTemplates.Unlock()
		testwait.Receive(t, "the build of the seeded template of "+key, made.built)
		if made.failed {
			t.Fatalf("the build of the seeded template of %s failed in the test that started it", key)
		}
		return *made
	}
	template := &seededTemplate{built: make(chan struct{}), failed: true, name: "dispatch_template_" + randomDatabaseSuffix(t)}
	seededTemplates.sets[key] = template
	seededTemplates.Unlock()
	defer close(template.built)
	admin := adminDatabaseURL(t)
	adminExec(t, admin, "create database "+template.name+" strategy file_copy")
	migratedTemplates.mu.Lock()
	migratedTemplates.made = append(migratedTemplates.made, template.name)
	migratedTemplates.mu.Unlock()
	adminExec(t, admin, testdb.WithoutJIT(template.name))
	ctx := context.Background()
	store, err := Open(ctx, databaseOn(admin, template.name))
	if err != nil {
		t.Fatalf("open the seeded template of %s: %v", key, err)
	}
	defer store.Pool.Close()
	template.made, template.migrated, template.seeded = migrateAndSeed(t, ctx, store, set)
	store.Pool.Close()
	adminExec(t, admin, "alter database "+template.name+" with allow_connections false")
	template.failed = false
	return *template
}

// seededChangeBaseTemplate is the seeded template of the change base (applyOrderSets), which the
// head's added migrations are applied over.
func seededChangeBaseTemplate(t *testing.T) seededTemplate {
	t.Helper()
	base, _, _, _ := applyOrderSets(t)
	return seededTemplateOf(t, "the change base", migrationSubset(t, base, func(int) bool { return true }))
}

// seededEmbeddedTemplate is the seeded template of the embedded set. Each marked build stands,
// since the runner built it on a small table, and index_build_declarations holds the step's rows.
func seededEmbeddedTemplate(t *testing.T) seededTemplate {
	t.Helper()
	return seededTemplateOf(t, "the embedded set", migrationFiles)
}

// TestAddedMigrationsPassTheRuleOverTheChangeBase holds the migrations the run's head adds to its
// change base to addedRule, over a copy of the change base's seeded template: the base and the head
// are those TestTheAddedAndMergedMigrationsAgreeInBothOrders compares (applyOrderSets). A head
// that adds no migration passes at once. The log gives the time of the base's migration, of the
// seed and of the rule's reads apart.
func TestAddedMigrationsPassTheRuleOverTheChangeBase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	baseSet, base, headSet, head := applyOrderSets(t)
	t.Logf("added migrations: base %s (%s); head %s (%s)", base, migrationSetDigest(t, baseSet), head, migrationSetDigest(t, headSet))
	baseMigrations, err := pgmigrate.LoadBuilt(baseSet, "migrations")
	if err != nil {
		t.Fatalf("load the base's set: %v", err)
	}
	headMigrations, err := pgmigrate.LoadBuilt(headSet, "migrations")
	if err != nil {
		t.Fatalf("load the head's set: %v", err)
	}
	inBase := map[int]bool{}
	for _, migration := range baseMigrations {
		inBase[migration.Version] = true
	}
	var added []string
	for _, migration := range headMigrations {
		if !inBase[migration.Version] {
			added = append(added, migration.Name)
		}
	}
	if len(added) == 0 {
		t.Log("added migrations: the head adds no migration to the base")
		return
	}
	t.Logf("added migrations: the head adds %d: %s", len(added), strings.Join(added, ", "))
	template := seededChangeBaseTemplate(t)
	store := openCountingCopy(t, adminDatabaseURL(t), template.name)
	run := runAdded(t, ctx, store, headMigrations)
	t.Logf("added migrations: the base's migration took %v, the seed %v, the added migrations %v, of which the rule's catalog reads %v", template.migrated, template.seeded, run.apply, run.reads)
	for _, refusal := range run.refusals {
		t.Error(refusal)
	}
}

// addedRow is one row of a test of addedRule: a head that adds added to its test's fixture base,
// under admitted, the store's list of landed texts (nil for AdmittedAnySize, empty for none), and
// the refusals it gives: none where refused is empty; else count of them (1 where count is 0, at
// least one where it is negative), whose lines together hold each of refused.
type addedRow struct {
	name     string
	added    map[string]string
	admitted pgmigrate.AdmittedTexts
	count    int
	refused  []string
}

// fixtureBase is a seeded database migrated through base, under admitted, for rows to copy: its
// name, its files, and the time its migration and its seed took.
type fixtureBase struct {
	name     string
	files    fstest.MapFS
	migrated time.Duration
	seeded   time.Duration
}

// newFixtureBase migrates and seeds base (seededBase) and closes every connection to it, since
// Postgres copies no database a session is connected to.
func newFixtureBase(t *testing.T, base fstest.MapFS, admitted pgmigrate.AdmittedTexts) fixtureBase {
	t.Helper()
	store, migrated, seeded := seededBase(t, context.Background(), base, admitted)
	name := store.Pool.Config().ConnConfig.Database
	store.Pool.Close()
	return fixtureBase{name: name, files: base, migrated: migrated, seeded: seeded}
}

// requireAddedRows runs each row over a copy of base, in parallel, and logs the time base's
// migration and seed took.
func requireAddedRows(t *testing.T, base fixtureBase, rows []addedRow) {
	t.Helper()
	t.Logf("added migrations: the fixture base's migration took %v, its seed %v", base.migrated, base.seeded)
	admin := adminDatabaseURL(t)
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireAddedRow(t, admin, base, row)
		})
	}
}

// requireAddedRow runs row over a copy of base and holds its refusals to row's.
func requireAddedRow(t *testing.T, admin url.URL, base fixtureBase, row addedRow) {
	t.Helper()
	store := openCountingCopy(t, admin, base.name)
	store.admitted = row.admitted
	head, err := pgmigrate.LoadBuilt(craftedSet(fsFiles(base.files), row.added), "migrations")
	if err != nil {
		t.Fatalf("load the head: %v", err)
	}
	run := runAdded(t, context.Background(), store, head)
	t.Logf("added migrations: applied in %v, of which the rule's catalog reads %v; refusals:\n%s", run.apply, run.reads, strings.Join(run.refusals, "\n"))
	count := row.count
	if count == 0 && len(row.refused) > 0 {
		count = 1
	}
	switch got := len(run.refusals); {
	case count < 0 && got == 0:
		t.Errorf("the rule refused nothing; want a refusal")
	case count >= 0 && got != count:
		t.Errorf("the rule gave %d refusals; want %d", got, count)
	}
	all := strings.Join(run.refusals, "\n")
	for _, want := range row.refused {
		if !strings.Contains(all, want) {
			t.Errorf("the refusals do not say %q", want)
		}
	}
}

// pinnedSetting is a setting each statement of a run of the target runs under, with its value: one
// that is a startup parameter of each connection the run applies through, the runner's own
// included, which a discard all or a reset keeps, or the server's own.
type pinnedSetting struct {
	name, value string
	startup     bool
}

// pinnedSettings hold the scans of each statement in the transaction's counts: partition pruning
// and constraint exclusion off, so each partition and child a statement reads is scanned, no
// parallel worker, whose scans another backend counts, and track_counts on, which only a superuser
// sets, so it is the server's, on by default. The statement reader refuses at any size each form
// that sets one of them that it can see; a query a pg_catalog function runs from a value, or a
// write through a view of pg_settings, can set one too, so the rule reads them all after each
// statement and refuses one after which a setting differs from its pin (movedSetting).
var pinnedSettings = []pinnedSetting{
	{name: "enable_partition_pruning", value: "off", startup: true},
	{name: "constraint_exclusion", value: "off", startup: true},
	{name: "max_parallel_workers_per_gather", value: "0", startup: true},
	{name: "debug_parallel_query", value: "off", startup: true},
	{name: "track_counts", value: "on"},
}

// openCountingCopy is a store on a copy of template under a name of the test's own, each of whose
// connections starts with the startup parameters of pinnedSettings.
func openCountingCopy(t *testing.T, admin url.URL, template string) *Store {
	t.Helper()
	var startup []string
	for _, pinned := range pinnedSettings {
		if pinned.startup {
			startup = append(startup, pinned.name+"="+pinned.value)
		}
	}
	store, err := Open(context.Background(), testdb.DatabaseOn(t, admin.String(), template, "dispatch_test", startup...))
	if err != nil {
		t.Fatalf("open the copy of %s: %v", template, err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the pool on the copy of "+template+" to come back, so the pool closes", store.Pool.Close)
	})
	return store
}

// fsFiles is the text of each migration of files, by its name under migrations/.
func fsFiles(files fstest.MapFS) map[string]string {
	texts := make(map[string]string, len(files))
	for name, file := range files {
		texts[strings.TrimPrefix(name, "migrations/")] = string(file.Data)
	}
	return texts
}
