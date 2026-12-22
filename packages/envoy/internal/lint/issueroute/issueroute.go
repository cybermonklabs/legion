// Package issueroute holds the rule that only the PATCH of an issue changes its route on a
// running server.
//
// What the order of a mention's copy behind an earlier event of its issue rests on when the
// issue's route moves: every write of an issue's route appends an event of that issue in its
// transaction. Appending it moves the issue's last_seq past the owed_seq of every earlier record,
// so each earlier unpublished event holds every copy of a later comment until a batch that read
// the move records it again, the new route among what it owes (owedAgain in
// internal/dispatch/outbox). A route written with no event moves no last_seq, so an earlier
// event's record recorded after the comment keeps naming the old route's session, and a later
// comment's copy for the new one passes it.
//
// The PATCH of an issue is that one writer (Writer, internal/dispatch/api/issue_patch.go): it
// builds its update from set("route", ...) and appends issue.updated in the same transaction. The
// rule reads each statement of every non-test file of the module as package sqltext folds it, for
// an update that sets the column or an insert or a copy that lists it (ColumnWrites), and each
// call of a function named set whose first argument is the string "route": no statement may write
// the column outside the offline evaluation seed. The seed inserts the initial route before
// Dispatch starts, then writes and orders that issue's historical events in the same transaction.
// fixtureimports checks that no server package imports the seed. Writer holds exactly one such
// set call, which no other file holds. The rule does not read test files or non-Go files.
package issueroute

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

// Analyzer reports each write of an issue's route outside the PATCH of an issue.
var Analyzer = &analysis.Analyzer{
	Name:     "issueroute",
	Doc:      "reports writes of an issue's route outside the PATCH's one set(\"route\", ...) call and the offline evaluation seed's one initial insert",
	Requires: []*analysis.Analyzer{sqltext.Analyzer},
	Run:      run,
}

// Writer is the one file of the module allowed to write an issue's route, by its path within
// packages/envoy: the PATCH of an issue, which names the column through its own set("route", ...)
// and appends issue.updated in the same transaction. It holds WriterSetCalls such calls.
const (
	Writer         = "internal/dispatch/api/issue_patch.go"
	WriterSetCalls = 1
	SeedWriter     = "going/eval/write.go"
	seedMethod     = "seedWriter.writeIssues"
)

// ColumnWrites matches a statement, lower-cased with its whitespace collapsed (package sqltext),
// that writes a column of Dispatch's issues table that columns names: an update that sets it, an
// insert or a copy that lists it. columns is one column's name, or a group of names such as
// (status|labels). The words of each pattern are apart by \s+, so its source folds to no write of
// its own; on a folded statement, whose whitespace is one space, \s+ and \s? read one space as the
// space between the words did.
func ColumnWrites(columns string) []*regexp.Regexp {
	return []*regexp.Regexp{
		regexp.MustCompile(`\bupdate\s+(only\s+)?(public\.)?issues\b(\s+(as\s+)?\w+)?\s+set\b[^;]{0,400}?\b` + columns + `\s?=`),
		regexp.MustCompile(`\binsert\s+into\s+(public\.)?issues\s?\([^)]*\b` + columns + `\b`),
		regexp.MustCompile(`\bcopy\s+(public\.)?issues\s?\([^)]*\b` + columns + `\b`),
	}
}

// routeWrite matches a statement that writes the route column of Dispatch's issues table.
var routeWrite = ColumnWrites("route")

func run(pass *analysis.Pass) (any, error) {
	folded := pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
	calls := 0
	seedInserts := 0
	var seedFile *ast.File
	var writer *ast.File
	for _, file := range folded.Files {
		if file.Test {
			continue
		}
		site, ok := report.SiteOf(pass, file.Syntax.Package)
		if !ok {
			continue
		}
		if site.Path == SeedWriter {
			seedFile = file.Syntax
		}
		// names is whether a statement of the file holds "route": the first argument of each
		// set("route", ...) call is a statement of its own, so a file with none holds no such call.
		names := false
		for _, statement := range file.Statements() {
			names = names || strings.Contains(statement.Text, "route")
			if !writesRoute(statement.Text) {
				continue
			}
			if seedFile == file.Syntax && statement.Function == seedMethod &&
				strings.HasPrefix(strings.TrimSpace(statement.Text), "insert into issues (") &&
				!strings.Contains(statement.Text, " on conflict") && !strings.Contains(statement.Text, ";") {
				seedInserts++
				if seedInserts == 1 {
					continue
				}
			}
			report.Reportf(pass, statement.Expr.Pos(), "a write of an issue's route: %q. Only the PATCH of an issue writes it on a running server, through its one set(\"route\", ...) call. %s", statement.Text, appendTheEvent)
		}
		isWriter := site.Path == Writer
		if isWriter {
			writer = file.Syntax
		}
		if !names {
			continue
		}
		for _, call := range routeSetCalls(file.Syntax) {
			if isWriter {
				calls++
				continue
			}
			report.Reportf(pass, call.Pos(), "%s names the route column in a set(\"route\", ...) call; only %s may write it. %s", site.Path, Writer, appendTheEvent)
		}
	}
	within, ok := strings.CutPrefix(pass.Pkg.Path(), report.ModulePath+"/")
	if !ok {
		return nil, nil
	}
	if within == path.Dir(SeedWriter) && seedInserts == 0 {
		at := token.NoPos
		if seedFile != nil {
			at = seedFile.Package
		}
		report.Absence(pass, at, "%s holds %d initial route inserts in %s, want 1", SeedWriter, seedInserts, seedMethod)
	}
	if within == path.Dir(Writer) && calls != WriterSetCalls {
		at := token.NoPos
		if writer != nil {
			at = writer.Package
		}
		report.Absence(pass, at, "%s holds %d set(\"route\", ...) calls the rule can see, want %d: if the write moved or was renamed, this rule now passes by seeing nothing",
			Writer, calls, WriterSetCalls)
	}
	return nil, nil
}

// appendTheEvent is what a second writer of the route does.
const appendTheEvent = "Append an event of the issue in the same transaction, as the PATCH appends issue.updated, and make the writer this rule's: " +
	"a route written with no event lets a later mention's copy pass an earlier event whose record names the old route"

func writesRoute(statement string) bool {
	for _, pattern := range routeWrite {
		if pattern.MatchString(statement) {
			return true
		}
	}
	return false
}

// routeSetCalls is each call in file of a function named set whose first argument is the string
// literal "route": the way the PATCH names the column in the update it builds.
func routeSetCalls(file *ast.File) []*ast.CallExpr {
	var calls []*ast.CallExpr
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		name, ok := call.Fun.(*ast.Ident)
		if !ok || name.Name != "set" {
			return true
		}
		if literal, ok := call.Args[0].(*ast.BasicLit); ok && literal.Kind == token.STRING {
			if value, err := strconv.Unquote(literal.Value); err == nil && value == "route" {
				calls = append(calls, call)
			}
		}
		return true
	})
	return calls
}
