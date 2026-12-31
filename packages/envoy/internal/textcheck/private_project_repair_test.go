package textcheck

import (
	"go/ast"
	"go/token"
	"path/filepath"
	"slices"
	"testing"
)

func TestOnlyThePassRestoresAPrivateProject(t *testing.T) {
	t.Parallel()
	const accessImport = "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	var callers []string
	read, err := goFiles([]string{"../dispatch", "../../cmd/dispatch"}, false, func(at string, file *ast.File, _ *token.FileSet) {
		names := importNames(file, accessImport)
		ast.Inspect(file, func(node ast.Node) bool {
			selector, ok := node.(*ast.SelectorExpr)
			if !ok || selector.Sel.Name != "RestorePrivate" {
				return true
			}
			if pkg, ok := selector.X.(*ast.Ident); ok && names[pkg.Name] {
				callers = append(callers, filepath.ToSlash(at))
			}
			return true
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"../dispatch/privateprojects/privateprojects.go"}; !slices.Equal(callers, want) {
		t.Errorf("of %d files, %v name access.RestorePrivate, want %v alone: a person's switch is access.SetVisibility, whose conditions the repair does not take", read, callers, want)
	}
}
