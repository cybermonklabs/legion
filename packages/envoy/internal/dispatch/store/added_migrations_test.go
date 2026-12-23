package store

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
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

// pieceGaps is the text of sql before each of pieces since the semicolon that ends the piece
// before: the space and comments after it, a waiver's among them. A comment between the piece
// before and its semicolon is that piece's, so it waives nothing after it.
func pieceGaps(sql string, pieces []pgmigrate.Piece) []string {
	gaps := make([]string, len(pieces))
	for i, piece := range pieces {
		from := 0
		if i > 0 {
			from = pastSemicolon(sql, pieces[i-1].End, piece.Start)
		}
		gaps[i] = sql[from:piece.Start]
	}
	return gaps
}

// pastSemicolon is the offset right after the first semicolon of sql from at up to end that no
// comment holds, or end where none stands there: between two pieces stand only space, comments
// and the semicolon that ends the first.
func pastSemicolon(sql string, at, end int) int {
	for at < end {
		switch {
		case strings.HasPrefix(sql[at:], "--"):
			line := strings.IndexByte(sql[at:end], '\n')
			if line < 0 {
				return end
			}
			at += line
		case strings.HasPrefix(sql[at:], "/*"):
			at += blockCommentLength(sql[at:end])
		case sql[at] == ';':
			return at + 1
		default:
			at++
		}
	}
	return end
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
		form := fmt.Sprintf("alter column %s type %s on %s", s.Column, typeSpelling(s.TypeSchema, s.Type, s.TypeArrayDimensions, s.TypeModifiers), s.Table.String())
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
	case column.TypeArrayDimensions == 0 && pgmigrate.IsSerialType(column.Type):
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
		cross join lateral regexp_matches(d.adbin::text, `+storedCallsPattern+`, 'g') as m(match)
		join pg_proc p on p.oid = (m.match)[2]::oid
		where a.attrelid = $1 and a.attname = $2 and p.pronamespace = 'pg_catalog'::regnamespace and p.proname = any($3::text[])
		order by 1)`, table, column, pgmigrate.QueryFunctions()).Scan(&calls)
	if err != nil || len(calls) == 0 {
		return "", err
	}
	return "pg_catalog." + calls[0], nil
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
	trial, err := conn.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin the trial build of %s: %w", build.Index.String(), err)
	}
	defer func() { _ = trial.Rollback(ctx) }()
	if _, err := trial.Exec(ctx, plainBuild(*build)); err != nil {
		return nil, fmt.Errorf("build %s without concurrently, in a transaction the rule rolls back, to read what its expression and predicate depend on: %w", build.Index.String(), err)
	}
	return readTied(ctx, trial)
}

// plainBuild is s, a marked build, written without concurrently from the reader's reading of it:
// its index and table, each name quoted (sqlName), and its definition as written.
func plainBuild(s pgmigrate.IndexBuildStatement) string {
	var unique, only string
	if s.Unique {
		unique = "unique "
	}
	if s.Only {
		only = "only "
	}
	return fmt.Sprintf("create %sindex if not exists %s on %s%s %s", unique, sqlName(s.Index), only, sqlName(s.Table), s.Definition)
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
