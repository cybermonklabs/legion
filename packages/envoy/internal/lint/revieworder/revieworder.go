// Package revieworder holds the rule that a statement that reads artifact_reviews and orders its
// rows orders them by docs.ReviewOrder (internal/dispatch/docs/approval_review.go), the order the
// reviews' events committed, in each order-by clause that names created_at or id and in one
// clause at least.
//
// artifact_reviews.created_at is its transaction's start and its id is random, so ordering by
// the two returns a review that committed first ahead of one that committed after it (an
// approval committed while a version write was open ahead of the approval that write's own carry
// made, for one), and a reader of the newest review then reads the wrong verdict. Migration 0120
// added event_seq and ReviewOrder for that.
//
// One read is held to another order: the method readMyReviews in MyReviewsFile, the history of a
// person's reviews across owners (/me/reviews); another reader of that file, and a readMyReviews
// of another file, are held to ReviewOrder. An owner's event sequence orders that owner's verdicts
// and no history across owners, so each statement of readMyReviews that reads artifact_reviews
// orders its rows in one clause, by recorded time, global event id, then the review's id
// (myReviewsOrder), and in no other order. A readMyReviews that reads artifact_reviews nowhere is
// reported at its declaration, so the exception goes with its read.
//
// The rule reads each statement as package sqltext folds it, in every non-test file of the
// module. A statement that orders no rows is outside it, as are the migrations, which no Go
// analyzer reads, and test files, which hold the previous release's statements on purpose. One
// edge is outside it too: a newest-row pick written with no order-by clause at all, such as a
// where clause comparing created_at to a max of it, reads the table without ordering its rows;
// a reviewer catches it.
package revieworder

import (
	"go/ast"
	"go/token"
	"path"
	"regexp"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// Analyzer reports each statement that reads artifact_reviews and orders its rows otherwise than
// docs.ReviewOrder, or, in readMyReviews, otherwise than myReviewsOrder.
var Analyzer = &analysis.Analyzer{
	Name:     "revieworder",
	Doc:      "reports a statement of a non-test file that reads artifact_reviews and orders its rows otherwise than docs.ReviewOrder (internal/dispatch/docs/approval_review.go), a statement of readMyReviews (revieworder.MyReviewsFile) that orders them otherwise than by recorded time, global event id, then the review's id, and a readMyReviews that reads artifact_reviews nowhere",
	Requires: []*analysis.Analyzer{sqltext.Analyzer},
	Run:      run,
}

// MyReviewsFile is the file, within packages/envoy, of the one read of artifact_reviews held to
// another order than docs.ReviewOrder: myReviewsFunction, the history of a person's reviews
// across owners.
const MyReviewsFile = "internal/dispatch/api/reviews_mine.go"

const (
	myReviewsFunction = "readMyReviews"
	myReviewsOrder    = "order by coalesce(e.created_at, review.created_at) desc, e.id desc nulls last, review.id desc"
)

var reviewTable = sqltext.TablePattern("artifact_reviews")

var (
	ordersRows              = regexp.MustCompile(`\border\s+by\b`)
	clauseMarks             = regexp.MustCompile(`[()]|\blimit\b`)
	readsReviewTable        = regexp.MustCompile(`\b(?:from|join)\s+` + reviewTable + `(?:\s+(?:as\s+)?(\w+))?`)
	unqualifiedOrderColumns = regexp.MustCompile(`(?:^|[^\w.])(?:created_at|id)\b`)
	notAnAlias              = map[string]bool{
		"where": true, "on": true, "using": true, "join": true, "left": true, "right": true, "inner": true, "outer": true,
		"full": true, "cross": true, "natural": true, "order": true, "group": true, "limit": true, "offset": true,
		"union": true, "for": true, "window": true, "having": true, "lateral": true,
	}
)

const reviewOrderText = "event_seq desc nulls last"

func run(pass *analysis.Pass) (any, error) {
	folded := pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
	var myReviews *ast.FuncDecl
	historyReads := 0
	for _, file := range folded.Files {
		if file.Test {
			continue
		}
		site, ok := report.SiteOf(pass, file.Syntax.Package)
		inMyReviewsFile := ok && site.Path == MyReviewsFile
		if inMyReviewsFile && myReviews == nil {
			myReviews = functionNamed(file.Syntax, myReviewsFunction)
		}
		seen := map[string]bool{}
		for _, statement := range file.Statements() {
			if inMyReviewsFile && isMyReviews(statement.Function) && readsReviewTable.MatchString(statement.Text) {
				historyReads++
				if clauses := orderByClauses(statement.Text); len(clauses) != 1 || clauses[0] != myReviewsOrder {
					report.Reportf(pass, statement.Expr.Pos(), "%s (%s), the one read of artifact_reviews across owners, orders it by %q, in %q. "+
						"Order its rows in one clause by recorded time, global event id, then the review's id (%q): an owner's event sequence orders that owner's verdicts, not a history across owners",
						myReviewsFunction, MyReviewsFile, strings.Join(clauses, "; "), statement.Text, myReviewsOrder)
				}
				continue
			}
			clause := reviewOrderOffence(statement.Text)
			if clause == "" || seen[clause+"\n"+statement.Text] {
				continue
			}
			seen[clause+"\n"+statement.Text] = true
			report.Reportf(pass, statement.Expr.Pos(), "the clause %q of a read of artifact_reviews orders its rows otherwise than docs.ReviewOrder, in %q. "+
				"Order the rows by docs.ReviewOrder, which reads artifact_reviews_by_artifact_event_seq: created_at is the writing transaction's start and id is random, "+
				"so the two alone rank a review that committed later below one that committed first",
				clause, statement.Text)
		}
	}
	if within, ok := strings.CutPrefix(pass.Pkg.Path(), report.ModulePath+"/"); ok && within == path.Dir(MyReviewsFile) && historyReads == 0 {
		at := token.NoPos
		if myReviews != nil {
			at = myReviews.Name.Pos()
		}
		report.Absence(pass, at, "%s (%s), the one read of artifact_reviews allowed an order across owners, reads artifact_reviews nowhere: drop the exception, or name the read where it is now",
			myReviewsFunction, MyReviewsFile)
	}
	return nil, nil
}

func isMyReviews(function string) bool {
	return function[strings.LastIndex(function, ".")+1:] == myReviewsFunction
}

func functionNamed(file *ast.File, name string) *ast.FuncDecl {
	for _, declared := range file.Decls {
		if function, ok := declared.(*ast.FuncDecl); ok && function.Name.Name == name {
			return function
		}
	}
	return nil
}

func reviewOrderOffence(statement string) string {
	if !strings.Contains(statement, "artifact_reviews") || !readsReviewTable.MatchString(statement) {
		return ""
	}
	clauses := orderByClauses(statement)
	var wrong *regexp.Regexp
	held := false
	for _, clause := range clauses {
		if strings.Contains(clause, reviewOrderText) {
			held = true
			continue
		}
		if wrong == nil {
			wrong = wrongOrderColumns(statement)
		}
		if wrong.MatchString(clause) {
			return clause
		}
	}
	if len(clauses) > 0 && !held {
		return clauses[0]
	}
	return ""
}

func wrongOrderColumns(statement string) *regexp.Regexp {
	qualifiers := []string{`"?artifact_reviews"?`}
	for _, match := range readsReviewTable.FindAllStringSubmatch(statement, -1) {
		if alias := match[1]; alias != "" && !notAnAlias[alias] {
			qualifiers = append(qualifiers, regexp.QuoteMeta(alias))
		}
	}
	return regexp.MustCompile(unqualifiedOrderColumns.String() + `|(?:^|[^\w.])(?:` + strings.Join(qualifiers, "|") + `)\.(?:created_at|id)\b`)
}

func orderByClauses(statement string) []string {
	var clauses []string
	for _, start := range ordersRows.FindAllStringIndex(statement, -1) {
		clause := statement[start[0]:]
		depth := 0
		for _, at := range clauseMarks.FindAllStringIndex(clause, -1) {
			mark := clause[at[0]]
			switch {
			case mark == '(':
				depth++
				continue
			case depth > 0:
				if mark == ')' {
					depth--
				}
				continue
			}
			clause = clause[:at[0]]
			break
		}
		clauses = append(clauses, strings.TrimSpace(clause))
	}
	return clauses
}
