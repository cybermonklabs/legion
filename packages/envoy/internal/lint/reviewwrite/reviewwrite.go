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

var Analyzer = &analysis.Analyzer{
	Name:     "reviewwrite",
	Doc:      "reports a write of artifact_reviews in a non-test file outside docs.QueueReview's file, internal/dispatch/docs/approval_review.go, and loadtest/copy_version_text.go's content_sha256 rewrite, and either file holding another number of writes of the table than the rule's",
	Requires: []*analysis.Analyzer{sqltext.Analyzer},
	Run:      run,
}

const (
	Writer          = "internal/dispatch/docs/approval_review.go"
	WriterInserts   = 1
	WriterUpdates   = 2
	CopyHashWriter  = "loadtest/copy_version_text.go"
	CopyHashUpdates = 1
)

var reviewTable = sqltext.TablePattern("artifact_reviews")

var (
	reviewInsertStatement = regexp.MustCompile(`(?i)\b(?:insert\s+into|merge\s+into|copy)\s+` + reviewTable)
	reviewUpdateStatement = regexp.MustCompile(`(?i)\bupdate\s+(?:only\s+)?` + reviewTable)
	reviewCopyHashUpdate  = regexp.MustCompile(`(?i)^update\s+(?:only\s+)?` + reviewTable + `(?:\s+[a-z_][a-z0-9_]*)?\s+set\s+content_sha256\s*=\s*[^,\s;]+\s+(?:from|where)\b[^;]*$`)
)

func run(pass *analysis.Pass) (any, error) {
	folded := pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
	inserts, updates, copyHashUpdates := 0, 0, 0
	var writer, copyHashWriter *ast.File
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
		isCopyHashWriter := site.Path == CopyHashWriter
		if isCopyHashWriter {
			copyHashWriter = file.Syntax
		}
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
			if isCopyHashWriter && !insert && update && reviewCopyHashUpdate.MatchString(statement.Text) {
				copyHashUpdates++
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
	within, ok := strings.CutPrefix(pass.Pkg.Path(), report.ModulePath+"/")
	if !ok {
		return nil, nil
	}
	switch within {
	case path.Dir(Writer):
		at := token.NoPos
		if writer != nil {
			at = writer.Package
		}
		if inserts != WriterInserts || updates != WriterUpdates {
			report.Absence(pass, at, "%s holds %d inserts and %d updates of artifact_reviews that the fold can see, want %d insert and %d updates: "+
				"if QueueReview's statements moved or were written around a value the fold cannot resolve, this rule now passes by seeing nothing",
				Writer, inserts, updates, WriterInserts, WriterUpdates)
		}
	case path.Dir(CopyHashWriter):
		at := token.NoPos
		if copyHashWriter != nil {
			at = copyHashWriter.Package
		}
		if copyHashUpdates != CopyHashUpdates {
			report.Absence(pass, at, "%s holds %d content_sha256 updates of artifact_reviews that the fold can see, want %d: "+
				"if writeReviewSums moved or was written around a value the fold cannot resolve, this rule now passes by seeing nothing",
				CopyHashWriter, copyHashUpdates, CopyHashUpdates)
		}
	}
	return nil, nil
}

const recordThroughQueueReview = "Record a review through docs.QueueReview instead. It writes the sequence of the review's artifact.* event in the review's own transaction, " +
	"and docs.ReviewOrder ranks a review without one below every review with one"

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
