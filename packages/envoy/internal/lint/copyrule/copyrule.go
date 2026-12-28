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

	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/internal/report"
)

var Analyzer = &analysis.Analyzer{
	Name: "copyrule",
	Doc: "reports a name of a statement of the mention copy rule, or a fragment of its SQL in a string, in a non-test file outside the rule's definitions in package internal/dispatch/model " +
		"and the body of copyrule.Holder, and a file of the two roads of a mention's copy (internal/dispatch/outbox/intents.go, internal/dispatch/outbox/mentions.go) that names no copyrule.Holder",
	Run: run,
}

const (
	RulePackage = "internal/dispatch/model"
	HolderFile  = "internal/dispatch/outbox/copyrule/copyrule.go"
)

var Callers = []string{"internal/dispatch/outbox/intents.go", "internal/dispatch/outbox/mentions.go"}

var ruleNames = []string{"MentionCopyHolderSQL", "MentionCopyRolesSQL", "MentionCopyRuleSQL"}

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

const readThroughHolder = "Read the copy rule through copyrule.Holder, which both roads of a mention's copy call, so the rule is read in one snapshot on both and a second copy of it cannot drift from it"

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
