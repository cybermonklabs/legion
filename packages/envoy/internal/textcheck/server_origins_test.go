package textcheck

import (
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const textImport = "github.com/sjawhar/envoy/internal/dispatch/text"

const serverOriginsConstructor = "ServerOrigins"

// The server builds its list of origins in one place, text.ServerOrigins: cmd/dispatch's main and
// rebuild-refs and api.NewDeps each call it, so the reference index, the document service, the
// API's URL parameters, rebuild-refs and the result line read one list, and a served or a former
// address added to it is read by every one of them. A list built anywhere else is a reader that
// misses an address: a call of text.NewOrigins in a non-test file of cmd/dispatch, cmd/dispatch-seed
// or internal/dispatch, anywhere but in the constructor, fails here, naming its file and
// declaration.
func TestOnlyOneConstructorBuildsTheServersOrigins(t *testing.T) {
	t.Parallel()
	builds, read, err := originsBuilds(
		filepath.Join("..", "..", "cmd", "dispatch"),
		filepath.Join("..", "..", "cmd", "dispatch-seed"),
		filepath.Join("..", "dispatch"),
	)
	if err != nil {
		t.Fatal(err)
	}
	if read == 0 {
		t.Fatal("read no Go file: the check cannot see the server's code")
	}
	if len(builds) > 0 {
		t.Errorf("%d declarations build a list of origins beside text.%s:\n\t%s\n"+
			"build it with text.%s(canonical, served, former), so every reader of a Dispatch link reads the served and former addresses too",
			len(builds), serverOriginsConstructor, strings.Join(builds, "\n\t"), serverOriginsConstructor)
	}
}

func originsBuilds(roots ...string) (builds []string, read int, err error) {
	read, err = goFiles(roots, false, func(path string, file *ast.File, _ *token.FileSet) {
		at := filepath.ToSlash(path)
		inText := file.Name.Name == "text" && strings.HasSuffix(filepath.ToSlash(filepath.Dir(path)), "dispatch/text")
		names := importNames(file, textImport)
		if names["."] {
			builds = append(builds, at+" import . "+textImport)
		}
		for _, decl := range file.Decls {
			if function, ok := decl.(*ast.FuncDecl); ok && inText && function.Recv == nil && function.Name.Name == serverOriginsConstructor {
				continue
			}
			if namesNewOrigins(decl, names, inText) {
				builds = append(builds, at+" "+declName(decl))
			}
		}
	})
	if err != nil {
		return nil, read, err
	}
	slices.Sort(builds)
	return builds, read, nil
}

func namesNewOrigins(decl ast.Decl, names map[string]bool, inText bool) bool {
	var declared *ast.Ident
	if function, ok := decl.(*ast.FuncDecl); ok {
		declared = function.Name
	}
	found := false
	var visit func(ast.Node) bool
	visit = func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.SelectorExpr:
			if pkg, ok := node.X.(*ast.Ident); ok && names[pkg.Name] && node.Sel.Name == "NewOrigins" {
				found = true
			}
			ast.Inspect(node.X, visit)
			return false
		case *ast.Ident:
			if inText && node != declared && node.Name == "NewOrigins" {
				found = true
			}
		}
		return !found
	}
	ast.Inspect(decl, visit)
	return found
}

func declName(decl ast.Decl) string {
	switch decl := decl.(type) {
	case *ast.FuncDecl:
		if decl.Recv != nil && len(decl.Recv.List) > 0 {
			return "(" + types.ExprString(decl.Recv.List[0].Type) + ")." + decl.Name.Name
		}
		return decl.Name.Name
	case *ast.GenDecl:
		var names []string
		for _, spec := range decl.Specs {
			switch spec := spec.(type) {
			case *ast.ValueSpec:
				for _, name := range spec.Names {
					names = append(names, name.Name)
				}
			case *ast.TypeSpec:
				names = append(names, spec.Name.Name)
			}
		}
		return decl.Tok.String() + " " + strings.Join(names, ", ")
	}
	return "?"
}
