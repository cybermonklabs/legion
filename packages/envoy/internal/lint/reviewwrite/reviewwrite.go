// Package reviewwrite holds the rule that only docs.QueueReview writes a row of artifact_reviews:
// only its file, internal/dispatch/docs/approval_review.go (Writer), inserts, merges, copies or
// updates the table or names it in a pgx.Identifier, and it holds one insert and two updates.
//
// docs.ReviewOrder's `event_seq desc nulls last` rests on it: every review committed after
// migration 0120 carries the sequence of its artifact.* event, so a row without one is older than
// every row with one. docs.QueueReview inserts the row and then writes the sequence of the event
// it appended; the migration's trigger covers the release before 0120 alone, and only when the
// inserting transaction appended that event on the document's owner. A review inserted anywhere
// else, with no event or with the event appended another way, would commit unsequenced and read
// as older than every sequenced review, so a person's newest approval or changes request would
// lose to the one before it; and an update written anywhere else could clear or move a sequence
// the read orders by. The second update is FillReviewContentHashes, which writes content_sha256
// alone; its update trigger derives the version's real hash and marks it backfill.
//
// The rule reads each statement as package sqltext folds it, in every non-test file of the
// module, for an insert, a merge, a copy or an update of the table under any of the names a
// statement gives it, and each pgx.Identifier literal naming the table, which a CopyFrom takes.
// A table name built at run time is beyond it. A test writes reviews directly on purpose (the
// previous release's insert, a row recorded before the column), so test files are outside it, as
// are the migrations, which no Go analyzer reads.
package reviewwrite

import (
	"go/ast"
	"go/token"
	"path"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// Analyzer reports each write of artifact_reviews outside Writer, and a Writer that holds another
// number of inserts or updates than WriterInserts and WriterUpdates.
var Analyzer = &analysis.Analyzer{
	Name:     "reviewwrite",
	Doc:      "reports a write of artifact_reviews in a non-test file outside docs.QueueReview's file, internal/dispatch/docs/approval_review.go, and that file holding another number of inserts or updates of the table than the rule's",
	Requires: []*analysis.Analyzer{sqltext.Analyzer},
	Run:      run,
}

// Writer is the one file of the module allowed to write a row of artifact_reviews, by its path
// within packages/envoy, and WriterInserts and WriterUpdates are the inserts and updates of the
// table it holds: QueueReview's insert, the update that writes the sequence of the review's
// event, and FillReviewContentHashes's. A count the fold sees change (a statement moved, or was
// written around a value the fold cannot resolve) is reported, so the rule never passes by seeing
// nothing.
const (
	Writer        = "internal/dispatch/docs/approval_review.go"
	WriterInserts = 1
	WriterUpdates = 2
)

// reviewTable names artifact_reviews as a statement may write it: bare, schema-qualified, quoted,
// or both.
const reviewTable = `(?:"?public"?\.)?(?:"artifact_reviews"|artifact_reviews\b)`

// The writes of the table, their words apart by \s+ so this source folds to no write of its own.
var (
	reviewInsertStatement = regexp.MustCompile(`(?i)\b(?:insert\s+into|merge\s+into|copy)\s+` + reviewTable)
	reviewUpdateStatement = regexp.MustCompile(`(?i)\bupdate\s+(?:only\s+)?` + reviewTable)
)

func run(pass *analysis.Pass) (any, error) {
	folded := pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
	inserts, updates := 0, 0
	var writer *ast.File
	for _, file := range folded.Files {
		if file.Test {
			continue
		}
		site, ok := report.SiteOf(pass, file.Syntax.Package)
		if !ok {
			continue
		}
		isWriter := site.Path == Writer
		if isWriter {
			writer = file.Syntax
		}
		// names is whether a statement of the file holds the table's name: every write the
		// patterns match does, and so does each element of a pgx.Identifier, a statement of its
		// own. The needle stops before the s, which the patterns' (?i) also matches as ſ.
		names := false
		for _, statement := range file.Statements() {
			if !strings.Contains(statement.Text, "artifact_review") {
				continue
			}
			names = true
			insert := reviewInsertStatement.MatchString(statement.Text)
			update := reviewUpdateStatement.MatchString(statement.Text)
			if !insert && !update {
				continue
			}
			if isWriter {
				if insert {
					inserts++
				}
				if update {
					updates++
				}
				continue
			}
			report.Reportf(pass, statement.Expr.Pos(), "a write of artifact_reviews outside docs.QueueReview (%s): %q. %s", Writer, statement.Text, recordThroughQueueReview)
		}
		if !isWriter && names {
			for _, literal := range reviewTableIdentifiers(file.Syntax) {
				report.Reportf(pass, literal.Pos(), "a pgx.Identifier naming artifact_reviews, which a CopyFrom writes rows into, outside docs.QueueReview (%s). %s", Writer, recordThroughQueueReview)
			}
		}
	}
	if within, ok := strings.CutPrefix(pass.Pkg.Path(), report.ModulePath+"/"); !ok || within != path.Dir(Writer) {
		return nil, nil
	}
	at := token.NoPos
	if writer != nil {
		at = writer.Package
	}
	if inserts != WriterInserts || updates != WriterUpdates {
		report.Absence(pass, at, "%s holds %d inserts and %d updates of artifact_reviews that the fold can see, want %d insert and %d updates: "+
			"if QueueReview's statements moved or were written around a value the fold cannot resolve, this rule now passes by seeing nothing",
			Writer, inserts, updates, WriterInserts, WriterUpdates)
	}
	return nil, nil
}

// recordThroughQueueReview is what a write outside Writer does instead.
const recordThroughQueueReview = "Record a review through docs.QueueReview instead. It writes the sequence of the review's artifact.* event in the review's own transaction, " +
	"and docs.ReviewOrder ranks a review without one below every review with one"

// reviewTableIdentifiers is every pgx.Identifier literal in file that names artifact_reviews,
// which pgx's CopyFrom writes rows into: a composite literal of a type named Identifier of a
// package, one of whose elements is the string literal artifact_reviews.
func reviewTableIdentifiers(file *ast.File) []*ast.CompositeLit {
	var literals []*ast.CompositeLit
	ast.Inspect(file, func(node ast.Node) bool {
		literal, ok := node.(*ast.CompositeLit)
		if !ok {
			return true
		}
		selector, ok := literal.Type.(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != "Identifier" {
			return true
		}
		for _, element := range literal.Elts {
			value, ok := element.(*ast.BasicLit)
			if !ok || value.Kind != token.STRING {
				continue
			}
			if name, err := strconv.Unquote(value.Value); err == nil && name == "artifact_reviews" {
				literals = append(literals, literal)
			}
		}
		return true
	})
	return literals
}
