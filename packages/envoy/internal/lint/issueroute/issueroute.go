package issueroute

import (
	"go/ast"
	"go/token"
	"path"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/internal/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/internal/sqltext"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

var Analyzer = &analysis.Analyzer{
	Name:     "issueroute",
	Doc:      "reports writes of an issue's route outside the PATCH's one set(\"route\", ...) call and the offline evaluation seed's one initial insert",
	Requires: []*analysis.Analyzer{sqltext.Analyzer},
	Run:      run,
}

const (
	Writer         = "internal/dispatch/api/issue_patch.go"
	WriterSetCalls = 1
	SeedWriter     = "going/eval/write.go"
	seedMethod     = "seedWriter.writeIssues"
)

func ColumnWrites(columns string) []*regexp.Regexp {
	issues := sqltext.TablePattern("issues")
	return []*regexp.Regexp{
		regexp.MustCompile(`\bupdate\s+(only\s+)?` + issues + `(\s+(as\s+)?(\w+|"[^"]+"))?\s+set\b[^;]{0,400}?"?\b` + columns + `"?\s?=`),
		regexp.MustCompile(`\binsert\s+into\s+` + issues + `\s?\([^)]*\b` + columns + `\b`),
		regexp.MustCompile(`\bcopy\s+` + issues + `\s?\([^)]*\b` + columns + `\b`),
	}
}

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
		for _, set := range SetCalls(file.Syntax) {
			if set.Column != "route" {
				continue
			}
			if isWriter {
				calls++
				continue
			}
			report.Reportf(pass, set.Call.Pos(), "%s names the route column in a set(\"route\", ...) call; only %s may write it. %s", site.Path, Writer, appendTheEvent)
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

// SetCall is a call of the PATCH's column builder, set("<column>", ...): Written is its column as
// the literal holds it, and Column is the name PostgreSQL reads, with unquoted names folded to
// lower case. Column is empty when the literal is not a single identifier.
type SetCall struct {
	Call            *ast.CallExpr
	Column, Written string
}

// SetCalls finds each call of the PATCH's column builder in file: a call of a function named set
// whose first argument is a string literal.
func SetCalls(file *ast.File) []SetCall {
	var calls []SetCall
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
			if written, err := strconv.Unquote(literal.Value); err == nil {
				reader, column, count := pgmigrate.Tokens(written), "", 0
				for part := reader.Next(); part.Kind != pgmigrate.TokenEnd; part = reader.Next() {
					count++
					if name, ok := part.Name(written); ok {
						column = name
					}
				}
				if reader.FailAt() >= 0 || count != 1 {
					column = ""
				}
				calls = append(calls, SetCall{Call: call, Column: column, Written: written})
			}
		}
		return true
	})
	return calls
}
