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

// expressionName is the identifier every read must name instead of spelling the rule again.
const expressionName = "AskedOfPersonExpression"

// reads are the seven reads that name a person an ask waits on, by the package each is declared in
// and its declaration there: a package-level value by its name, a function by its name and
// "'s query". The Inbox's own fragments are inboxsql's; the routes that read an ask's person
// are api's.
var reads = map[string][]string{
	routes.APIPackage: {
		"inboxRowsQuery's query", "openAsksStatement's query",
		"handAskOn's query", "askWaitingOnPerson's query", "readMyAnswers's query",
	},
	RulePackage: {"AskReadColumns", "myRepliesNotOpenAsk"},
}

// The SQL lexical rules RuleNeedle reads, as PostgreSQL's lexer has them (src/backend/parser/scan.l):
//   - sqlSpace is a character of space between two tokens (scan.l's space).
//   - sqlIdentifierCont is a character an unquoted identifier goes on with (ident_cont): a letter,
//     `_`, a digit, `$` and any character past ASCII. Its first character is any of these but a
//     digit or `$` (ident_start).
//   - sqlIdentifier is one identifier: unquoted; quoted, in which a doubled quote stands for one;
//     or quoted with Unicode escapes (U&"…"), with the UESCAPE clause that may follow it.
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

// ruleJoin is the match of the join the rule needs that makes it its own, the project reached
// through either owner; the other two left joins are ordinary beside any ask. The match is the
// needle rather than the whole join, since inboxsql's OwnerProjectJoin spells it once and
// AskOwnerProject cuts it from that join for the lateral read of the project's default assignee
// (api's askReadFromByKey). Its words are apart by \s+, so this source spells no match of its own.
var ruleJoin = regexp.MustCompile(`p\.key\s+=\s+coalesce\(i\.project_key,\s+ar\.project_key\)`)

// spellings are the two texts written once, in RuleFile, each with how a message names it, and
// holds, a text every match holds once the file is lower-cased, or "" where the rule reads the
// file whole. RuleNeedle's (?i) lets no letter of "coale" stand for anything but its two cases,
// and the needle stops before the s, which it also matches as ſ.
var spellings = []struct {
	pattern *regexp.Regexp
	name    string
	holds   string
}{
	{RuleNeedle, "the rule for which person an ask waits on", "coale"},
	{ruleJoin, "the join the rule reads, the project reached through either owner", ""},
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
			// A file that cannot hold a match is not searched; no match takes the same branch.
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
	// declarations are each declaration of the package by the name a read is listed under, with
	// the place a finding names it at.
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

// namesTheExpression reports whether a declaration or a function body mentions expressionName.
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
