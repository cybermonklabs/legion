// Package askedofexpr holds the rule that one expression decides which person an ask waits on,
// in one spelling: AskedOfPersonExpression (internal/dispatch/inbox/inboxsql/asks.go).
//
// An ask waits on the person it was handed to, else the assignee of its issue, else the default
// assignee of the project reached through either owner. Every read that names that person - the
// seven reads that reads lists, in package api and in package inboxsql - names the constant
// instead of spelling the rule again, and the rule's opening and the join that reaches the project
// through either owner are spelled once in the module's Go, in inboxsql's asks.go. A read with its
// own copy of the rule answers a different person: the two-step spelling that stops at the
// assignee sends a question standing on an issue nobody holds to nobody.
//
// The rule reads each non-test file of the module as written, its comments included, for the
// rule's opening in each spelling SQL's lexical rules give it (RuleNeedle) and for the join; and
// it reads the declarations of packages api and inboxsql for the seven reads. The opening is the
// needle rather than the whole expression, because a read that reintroduced the two-step
// spelling, under any alias, is what the count exists to catch, and the whole expression would
// count it zero times. Test files and .sql files are outside this Go analyzer's scope.
package askedofexpr

import (
	"bytes"
	"go/ast"
	"go/token"
	"regexp"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

// Analyzer reports each spelling of the rule for which person an ask waits on outside RuleFile,
// RuleFile spelling it other than once, and a read of the seven that no longer names
// AskedOfPersonExpression.
var Analyzer = &analysis.Analyzer{
	Name: "askedofexpr",
	Doc:  "reports a spelling of the rule for which person an ask waits on, or of the join it reads, in a non-test file other than internal/dispatch/inbox/inboxsql/asks.go, and a read of an ask's person in package api or inboxsql that does not name AskedOfPersonExpression",
	Run:  run,
}

// RuleFile is the one file of the module, by its path within packages/envoy, that spells the rule
// and its join, once each.
const RuleFile = "internal/dispatch/inbox/inboxsql/asks.go"

// RulePackage is the package RuleFile is a file of.
const RulePackage = "github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"

const expressionName = "AskedOfPersonExpression"

var reads = map[string][]string{
	routes.APIPackage: {
		"inboxRowsQuery's query", "openAsksStatement's query",
		"handAskOn's query", "askWaitingOnPerson's query", "readMyAnswers's query",
	},
	RulePackage: {"AskReadColumns", "myRepliesNotOpenAsk"},
}

const (
	sqlSpace          = `[\t\n\v\f\r ]`
	sqlIdentifierCont = `a-z0-9_$\x{80}-\x{10FFFF}`
	sqlIdentifier     = `(?:[a-z_\x{80}-\x{10FFFF}][` + sqlIdentifierCont + `]*|(?:u&)?"(?:[^"]|"")*"(?:` +
		sqlSpace + `*uescape` + sqlSpace + `*'[^']')?)`
)

// RuleNeedle is the rule's opening, the coalesce over an ask's asked_of, in each spelling SQL's
// lexical rules give it: coalesce in any case; any space; any number of qualifiers, each an
// identifier of any spelling (an alias, a table, a schema); and the column, unquoted in any case
// and read whole, or quoted, with or without U&. A file's text is read as it stands, so a SQL
// comment inside the needle is no space, and a quote that a Go string escapes (\") is no quote.
var RuleNeedle = regexp.MustCompile(`(?i)\bcoalesce` + sqlSpace + `*\(` + sqlSpace + `*(?:` + sqlIdentifier +
	sqlSpace + `*\.` + sqlSpace + `*)*(?:asked_of(?:[^` + sqlIdentifierCont + `]|$)|(?:u&)?(?-i:"asked_of"))`)

// ruleJoin is the join's condition, which finds a copy anywhere: a read uses it apart from the join
// (inboxsql's AskOwnerProject), and a copy spelled there, or under another join, would pass a match
// of the whole join. ruleJoinWhole is the spelling the rule file holds, so a join there that is no
// left join, which drops every ask whose project nothing reaches, is reported too.
var (
	ruleJoin      = regexp.MustCompile(`p\.key\s+=\s+coalesce\(i\.project_key,\s+ar\.project_key\)`)
	ruleJoinWhole = regexp.MustCompile(`left\s+join\s+projects\s+p\s+on\s+p\.key\s+=\s+coalesce\(i\.project_key,\s+ar\.project_key\)`)
)

var spellings = []struct {
	pattern *regexp.Regexp
	whole   *regexp.Regexp
	name    string
	holds   string
}{
	{RuleNeedle, nil, "the rule for which person an ask waits on", "coale"},
	{ruleJoin, ruleJoinWhole, "the join the rule reads, the project reached through either owner", ""},
}

func run(pass *analysis.Pass) (any, error) {
	ruleFileRead := false
	var files []*ast.File
	for _, file := range pass.Files {
		tokenFile := pass.Fset.File(file.Pos())
		name := tokenFile.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		site, ok := report.SiteOf(pass, file.Package)
		if !ok {
			continue
		}
		files = append(files, file)
		text, err := pass.ReadFile(name)
		if err != nil {
			return nil, err
		}
		at := func(offset int) token.Pos {
			if offset > tokenFile.Size() {
				return file.Package
			}
			return tokenFile.Pos(offset)
		}
		isRuleFile := site.Path == RuleFile
		ruleFileRead = ruleFileRead || isRuleFile
		lower := bytes.ToLower(text)
		for _, spelling := range spellings {
			var matches [][]int
			if spelling.holds == "" || bytes.Contains(lower, []byte(spelling.holds)) {
				matches = spelling.pattern.FindAllIndex(text, -1)
			}
			switch {
			case !isRuleFile:
				for _, match := range matches {
					report.Reportf(pass, at(match[0]), "%s spells %s, which is written once, in %s: name the constant %s, since a read with its own copy of the rule answers a different person",
						site.Path, spelling.name, RuleFile, expressionName)
				}
			case len(matches) == 0:
				report.Absence(pass, file.Package, "%s spells %s 0 times, want it written once, there", RuleFile, spelling.name)
			case len(matches) > 1:
				for _, match := range matches {
					report.Reportf(pass, at(match[0]), "%s spells %s %d times, want it written once: name the constant %s", RuleFile, spelling.name, len(matches), expressionName)
				}
			case spelling.whole != nil && !spelling.whole.Match(text):
				report.Reportf(pass, at(matches[0][0]), "%s spells %s in another join than a left join of projects p, which keeps an ask whose project nothing reaches", RuleFile, spelling.name)
			}
		}
	}
	listed, holdsReads := reads[pass.Pkg.Path()]
	if !holdsReads {
		return nil, nil
	}
	if pass.Pkg.Path() == RulePackage && !ruleFileRead {
		report.Absence(pass, token.NoPos, "%s is gone from package %s, so the rule for which person an ask waits on is written nowhere the rule can hold it to", RuleFile, pass.Pkg.Name())
	}
	type declaration struct {
		node ast.Node
		at   token.Pos
	}
	declarations := map[string]declaration{}
	for _, file := range files {
		for _, declared := range file.Decls {
			switch node := declared.(type) {
			case *ast.FuncDecl:
				declarations[node.Name.Name+"'s query"] = declaration{node: node, at: node.Name.Pos()}
			case *ast.GenDecl:
				for _, spec := range node.Specs {
					value, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for _, name := range value.Names {
						declarations[name.Name] = declaration{node: value, at: name.Pos()}
					}
				}
			}
		}
	}
	for _, read := range listed {
		found, declared := declarations[read]
		if !declared {
			report.Absence(pass, token.NoPos, "%s is no longer declared in package %s: the reads this rule holds to %s have moved", read, pass.Pkg.Name(), expressionName)
			continue
		}
		if !namesTheExpression(found.node) {
			report.Reportf(pass, found.at, "%s does not name %s: a read with its own copy of the rule answers a different person", read, expressionName)
		}
	}
	return nil, nil
}

func namesTheExpression(node ast.Node) bool {
	named := false
	ast.Inspect(node, func(inner ast.Node) bool {
		if identifier, ok := inner.(*ast.Ident); ok && identifier.Name == expressionName {
			named = true
		}
		return !named
	})
	return named
}
