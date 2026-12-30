package textcheck

import (
	"go/ast"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
)

const openerThatAnotherPullRequestAdds = "internal/dispatch/docs.(*roomReread).tryUnderLock"

func TestEachFunctionOutsideTheTurnStandsInTheSource(t *testing.T) {
	t.Parallel()
	list, err := os.ReadFile("../dispatch/store/storetest/outside_turn.txt")
	if err != nil {
		t.Fatal(err)
	}
	stands := map[string]bool{}
	for _, opener := range strings.Fields(string(list)) {
		if opener == openerThatAnotherPullRequestAdds {
			continue
		}
		at, _, _ := strings.Cut(path.Base(opener), ".")
		if directory := path.Join(path.Dir(opener), at); !stands[directory] {
			stands[directory] = true
			if _, err := goFiles([]string{filepath.Join("../..", directory)}, true, func(_ string, file *ast.File, _ *token.FileSet) {
				for _, declared := range file.Decls {
					if function, ok := declared.(*ast.FuncDecl); ok {
						stands[directory+"."+functionName(function)] = true
					}
				}
			}); err != nil {
				t.Fatal(err)
			}
		}
		if !stands[strings.TrimSuffix(opener, "[...]")] {
			t.Errorf("no function is %s: take it off outside_turn.txt, or give it the function's new name", opener)
		}
	}
}

func functionName(function *ast.FuncDecl) string {
	if function.Recv == nil {
		return function.Name.Name
	}
	receiver := function.Recv.List[0].Type
	if pointer, ok := receiver.(*ast.StarExpr); ok {
		if name, ok := pointer.X.(*ast.Ident); ok {
			return "(*" + name.Name + ")." + function.Name.Name
		}
	}
	if name, ok := receiver.(*ast.Ident); ok {
		return name.Name + "." + function.Name.Name
	}
	return function.Name.Name
}
