package mergebot_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestNoHardcodedActionsNames reads the production Go files of package mergebot and of package
// mergewindow, whose own CI cutover the merge bot asks about, with their nested packages.
func TestNoHardcodedActionsNames(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..", "..", "..", "..")
	names, repo := legionActionsNames(t, filepath.Join(root, ".github", "workflows"))
	for _, dir := range []string{".", filepath.Join("..", "mergewindow")} {
		noHardcodedActionsNames(t, dir, names, repo)
	}
}

// noHardcodedActionsNames reads the Go files below dir. A nested package whose name ends in test,
// such as mergewindowtest, is test support and is not read.
func noHardcodedActionsNames(t *testing.T, dir string, names map[string]struct{}, repo string) {
	t.Helper()
	workflowPath := regexp.MustCompile(`\.github/workflows/[\w.-]+\.ya?ml\b`)
	files := token.NewFileSet()
	var sources, nested int
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && (entry.Name() == "testdata" || path != dir && strings.HasSuffix(entry.Name(), "test")) {
			return filepath.SkipDir
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		source, err := parser.ParseFile(files, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		sources++
		if filepath.Dir(path) != dir {
			nested++
		}
		var contracts, delivery string
		for _, spec := range source.Imports {
			switch spec.Path.Value {
			case `"github.com/sjawhar/envoy/internal/contracts"`:
				contracts = "contracts"
				if spec.Name != nil {
					contracts = spec.Name.Name
				}
			case `"github.com/sjawhar/envoy/internal/dispatch/delivery"`:
				delivery = "delivery"
				if spec.Name != nil {
					delivery = spec.Name.Name
				}
			}
		}
		// Legion's own CI cutover (mergewindow.OwnCIAfterCutover) names its repository as its
		// subject, not as an Actions selector.
		var cutover ast.Node
		for _, decl := range source.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && dir != "." && fn.Recv == nil && fn.Name.Name == "OwnCIAfterCutover" {
				cutover = fn
			}
		}
		ast.Inspect(source, func(node ast.Node) bool {
			if selector, ok := node.(*ast.SelectorExpr); ok && contracts != "" {
				if pkg, ok := selector.X.(*ast.Ident); ok && pkg.Name == contracts {
					switch selector.Sel.Name {
					case "CIJob", "CIOKJob", "CIVerdictJob":
						t.Errorf("%s: hardcoded Actions selector %s.%s", files.Position(selector.Pos()), pkg.Name, selector.Sel.Name)
					}
				}
			}
			workflow := actionsWorkflowArgument(node, delivery)
			if value, ok := actionsString(workflow); ok {
				t.Errorf("%s: hardcoded Actions workflow argument %q", files.Position(workflow.Pos()), value)
			}
			value, ok := actionsString(node)
			if !ok || cutover != nil && value == repo && node.Pos() >= cutover.Pos() && node.End() <= cutover.End() {
				return true
			}
			if _, found := names[value]; found || workflowPath.MatchString(value) || strings.Contains(value, repo) {
				t.Errorf("%s: hardcoded Actions or repository name %q", files.Position(node.Pos()), value)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if sources == 0 || nested == 0 {
		t.Fatalf("read %d production Go files below %s, %d in nested packages", sources, dir, nested)
	}
	t.Logf("read %d production Go files below %s, %d in nested packages", sources, dir, nested)
}

func actionsWorkflowArgument(node ast.Node, delivery string) ast.Expr {
	call, ok := node.(*ast.CallExpr)
	if !ok || delivery == "" || len(call.Args) != 8 {
		return nil
	}
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != "ListRunsAt" {
		return nil
	}
	pkg, ok := selector.X.(*ast.Ident)
	if !ok || pkg.Name != delivery {
		return nil
	}
	return call.Args[5]
}

func actionsString(node ast.Node) (string, bool) {
	switch expr := node.(type) {
	case *ast.BasicLit:
		if expr.Kind == token.STRING {
			value, err := strconv.Unquote(expr.Value)
			return value, err == nil
		}
	case *ast.ParenExpr:
		return actionsString(expr.X)
	case *ast.BinaryExpr:
		if expr.Op == token.ADD {
			left, leftOK := actionsString(expr.X)
			right, rightOK := actionsString(expr.Y)
			return left + right, leftOK && rightOK
		}
	}
	return "", false
}

func legionActionsNames(t *testing.T, dir string) (map[string]struct{}, string) {
	t.Helper()
	names := map[string]struct{}{"ci-ok": {}, "Judge this leg": {}, "ci-main-record.yaml": {}}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var repo string
	var workflows int
	repoURL := regexp.MustCompile(`REPO_URL=https://github\.com/([\w.-]+/[\w.-]+)`)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".yaml") && !strings.HasSuffix(name, ".yml") {
			continue
		}
		names[name] = struct{}{}
		workflows++
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		var workflow struct {
			Name string
			Jobs map[string]struct {
				Name  string
				Steps []struct{ Name string }
			}
		}
		if err := yaml.Unmarshal(data, &workflow); err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if len(workflow.Jobs) == 0 {
			t.Fatalf("read no jobs in %s", name)
		}
		if workflow.Name != "" {
			names[workflow.Name] = struct{}{}
		}
		for key, job := range workflow.Jobs {
			if name == "ci.yaml" || name == "private-names.yaml" {
				names[key] = struct{}{}
			}
			if job.Name != "" && !strings.Contains(job.Name, "${{") {
				names[job.Name] = struct{}{}
			}
			for _, step := range job.Steps {
				if step.Name != "" && !strings.Contains(step.Name, "${{") {
					names[step.Name] = struct{}{}
				}
			}
		}
		if match := repoURL.FindSubmatch(data); match != nil {
			repo = string(match[1])
		}
	}
	if workflows == 0 {
		t.Fatal("read no checked-in Actions workflows")
	}
	if repo == "" {
		t.Fatal("read no repository name from CI build metadata")
	}
	owner, _, _ := strings.Cut(repo, "/")
	names[owner] = struct{}{}
	return names, repo
}
