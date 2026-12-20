// Package copyrule holds the rule that copyrule.Holder (internal/dispatch/outbox/copyrule) is the
// one reader of the order rule of a comment's mention copies.
//
// The rule is three statements of package model (MentionCopyHolderSQL, MentionCopyRolesSQL and
// MentionCopyRuleSQL, declared in non-test files of internal/dispatch/model): the earlier event of
// the comment's owner that a copy waits behind before it reaches its session. Two roads take a copy
// outside the outbox's chains, the relay's send of a mention's delivery intent (relayIntentLane, in
// internal/dispatch/outbox/intents.go) and the outbox's fallback pass (internal/dispatch/outbox/
// mentions.go), and both ask Holder, which reads the rule in one statement, so in one snapshot. No
// write of the API sends a mention (dispatch://INFRA-7343), so the API is no road of a copy. A
// second reader, or a copy of the rule's SQL, could read it in two snapshots, or drift from it, and
// a copy would then pass an earlier event that the rule holds it behind.
//
// The rule reads every non-test file of the module: outside the definitions of the rule's
// statements in package model and the body of Holder, no identifier names one of the three
// statements, qualified or not, and no string literal holds a fragment of their SQL; and the files
// of the two roads each name copyrule.Holder. A test reads the rule's statements on purpose, to run
// them on rows of its own, so test files are outside it.
package copyrule

import (
	"go/ast"
	"go/token"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Analyzer reports each reader of the mention copy rule beside copyrule.Holder in a non-test
// file, and a road of a mention's copy that names no copyrule.Holder.
var Analyzer = &analysis.Analyzer{
	Name: "copyrule",
	Doc: "reports a name of a statement of the mention copy rule, or a fragment of its SQL in a string, in a non-test file outside the rule's definitions in package internal/dispatch/model " +
		"and the body of copyrule.Holder, and a file of the two roads of a mention's copy (internal/dispatch/outbox/intents.go, internal/dispatch/outbox/mentions.go) that names no copyrule.Holder",
	Run: run,
}

// RulePackage is the package directory, and HolderFile the file, by their paths within
// packages/envoy, that may name the rule: each non-test file of the package only in the
// declarations of the rule's statements, and copyrule.go only in Holder's body.
const (
	RulePackage = "internal/dispatch/model"
	HolderFile  = "internal/dispatch/outbox/copyrule/copyrule.go"
)

// Callers are the files of the two roads of a copy, by their paths within packages/envoy, each of
// which reads the rule through Holder: the relay's send of a mention's delivery intent and the
// outbox's fallback pass.
var Callers = []string{"internal/dispatch/outbox/intents.go", "internal/dispatch/outbox/mentions.go"}

// ruleNames are the names of the rule's statements in package model.
var ruleNames = []string{"MentionCopyHolderSQL", "MentionCopyRolesSQL", "MentionCopyRuleSQL"}

// ruleText is each fragment of the rule's SQL that no other statement holds, with how a message
// names it. A pattern's words are apart by \s+, so this source holds no fragment of its own.
var ruleText = []struct {
	pattern *regexp.Regexp
	name    string
}{
	{regexp.MustCompile(`owed_keys\s+&&`), "the overlap test of an event's owed_keys"},
	{regexp.MustCompile(`owed\.owed_key`), "an event's owed key unnested as owed"},
}

func run(pass *analysis.Pass) (any, error) {
	for _, file := range pass.Files {
		if name := pass.Fset.File(file.Pos()).Name(); !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		site, ok := report.SiteOf(pass, file.Package)
		if !ok {
			continue
		}
		calls := false
		own := ownSpans(site.Path, file)
		ast.Inspect(file, func(node ast.Node) bool {
			if node == nil || slices.Contains(own, node) {
				return false
			}
			switch node := node.(type) {
			case *ast.SelectorExpr:
				if base, ok := node.X.(*ast.Ident); ok && base.Name == "copyrule" && node.Sel.Name == "Holder" {
					calls = true
				}
			case *ast.Ident:
				if slices.Contains(ruleNames, node.Name) {
					report.Reportf(pass, node.Pos(), "%s names model.%s outside the rule's definitions in package %s and the body of copyrule.Holder (%s). %s",
						site.Path, node.Name, RulePackage, HolderFile, readThroughHolder)
				}
			case *ast.BasicLit:
				if node.Kind != token.STRING {
					return true
				}
				text, err := strconv.Unquote(node.Value)
				if err != nil {
					return true
				}
				for _, fragment := range ruleText {
					if fragment.pattern.MatchString(text) {
						report.Reportf(pass, node.Pos(), "%s holds the rule's SQL (%s) outside the rule's definitions in package %s and the body of copyrule.Holder (%s). %s",
							site.Path, fragment.name, RulePackage, HolderFile, readThroughHolder)
						break
					}
				}
			}
			return true
		})
		if slices.Contains(Callers, site.Path) && !calls {
			report.Reportf(pass, file.Package, "%s calls no copyrule.Holder: each road of a mention's copy reads the copy rule through Holder (%s), so both read it in one snapshot",
				site.Path, HolderFile)
		}
	}
	return nil, nil
}

// readThroughHolder is what a reader beside Holder does instead.
const readThroughHolder = "Read the copy rule through copyrule.Holder, which both roads of a mention's copy call, so the rule is read in one snapshot on both and a second copy of it cannot drift from it"

// ownSpans are the nodes of file, at name within the module, that may name the rule: in a file of
// package model each constant spec that declares one of the rule's statements, its names and its
// values, and in copyrule.go the body of Holder, the rule's one reader. Every other node of those
// files is read as any file's is.
func ownSpans(name string, file *ast.File) []ast.Node {
	var own []ast.Node
	for _, decl := range file.Decls {
		switch decl := decl.(type) {
		case *ast.GenDecl:
			if path.Dir(name) != RulePackage || decl.Tok != token.CONST {
				continue
			}
			for _, spec := range decl.Specs {
				if value := spec.(*ast.ValueSpec); slices.ContainsFunc(value.Names, func(name *ast.Ident) bool {
					return slices.Contains(ruleNames, name.Name)
				}) {
					own = append(own, value)
				}
			}
		case *ast.FuncDecl:
			if name == HolderFile && decl.Recv == nil && decl.Name.Name == "Holder" && decl.Body != nil {
				own = append(own, decl.Body)
			}
		}
	}
	return own
}
