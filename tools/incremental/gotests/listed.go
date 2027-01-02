package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/doc"
	"go/parser"
	"go/token"
	"io"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// The tests of a package are listed as go test lists them: from its test files alone. So nothing is analysed to say which units there are.

// listed is a package with its tests, in the order of the source. Name is that of its test binary.
type listed struct {
	Name  string
	Tests []string
	// Path is the import path, and Dir the directory in which the tests run.
	Path, Dir string
	// broken is what the go command says of a package that it can't take in, or empty.
	broken string
}

// setupFailed stands for the tests of a package that the go command can't take in, where nobody can say which it has. It always fails. These
// are the words of go test for such a package, and no test can have this name.
const setupFailed = "[setup failed]"

// listAll gives the packages of these patterns that have test files, in the order of the go command, and the import paths of those that have none.
func listAll(ctx context.Context, root string, f options, patterns []string) (all []listed, untested []string, err error) {
	// Without -buildvcs=false the go command asks git for the state of the whole repository, to stamp each program with it. No name
	// needs that, and in a large repository it takes seconds, in each run.
	// With -e a package that it can't take in, such as one with a file that is no Go, doesn't end the list.
	args := append([]string{"list", "-e", "-buildvcs=false", "-json=ImportPath,Dir,TestGoFiles,XTestGoFiles,Error"}, f.args()...)
	out, err := command(ctx, root, "go", append(args, patterns...)...)
	if err != nil {
		return nil, nil, err
	}
	var files [][]string
	for in := json.NewDecoder(strings.NewReader(out)); ; {
		var one struct {
			ImportPath, Dir           string
			TestGoFiles, XTestGoFiles []string
			Error                     *struct{ Pos, Err string }
		}
		if err := in.Decode(&one); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, nil, fmt.Errorf("go list: %w", err)
		}
		names := slices.Concat(one.TestGoFiles, one.XTestGoFiles)
		broken := ""
		if one.Error != nil {
			broken = strings.TrimPrefix(one.Error.Pos+": "+cmp.Or(one.Error.Err, "the go command does not say why"), ": ")
		} else if len(names) == 0 {
			untested = append(untested, one.ImportPath)
			continue
		}
		for i, name := range names {
			names[i] = filepath.Join(one.Dir, name)
		}
		slices.Sort(names)
		all = append(all, listed{Name: f.analysis("").Name(one.ImportPath), Path: one.ImportPath, Dir: one.Dir, broken: broken})
		files = append(files, names)
	}
	places := make(chan struct{}, runtime.GOMAXPROCS(0))
	var wg sync.WaitGroup
	for i := range all {
		wg.Go(func() {
			places <- struct{}{}
			defer func() { <-places }()
			var refused error
			all[i].Tests, refused = testsIn(files[i])
			if refused != nil {
				all[i].broken = cmp.Or(all[i].broken, refused.Error())
			}
			if all[i].broken != "" && len(all[i].Tests) == 0 {
				all[i].Tests = []string{setupFailed}
			}
		})
	}
	wg.Wait()
	return all, untested, nil
}

// testsIn gives the tests, fuzz targets and examples in these test files in the order of the source, each name once. Of a function with the
// name of a test and other parameters go test says that it refuses the package, so none is listed here. Of a file that is no Go it gives
// those before the first place that isn't, and says so.
func testsIn(files []string) (tests []string, refused error) {
	seen := map[string]bool{}
	for _, file := range files {
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ParseComments|parser.SkipObjectResolution)
		refused = cmp.Or(refused, err)
		if parsed == nil {
			continue
		}
		examples := map[string]bool{}
		for _, e := range doc.Examples(parsed) {
			// go test runs no example that says nothing of its output.
			examples["Example"+e.Name] = e.Output != "" || e.EmptyOutput
		}
		for _, d := range parsed.Decls {
			f, is := d.(*ast.FuncDecl)
			if !is || f.Recv != nil || seen[f.Name.Name] || !(isTest(f, "Test", "T") || isTest(f, "Fuzz", "F") || examples[f.Name.Name]) {
				continue
			}
			seen[f.Name.Name] = true
			tests = append(tests, f.Name.Name)
		}
	}
	return tests, refused
}

// isTest says whether this is a function that go test calls: with this word first in its name, and with a pointer to this type of the
// testing package, whatever that package is called here, as its only parameter.
func isTest(f *ast.FuncDecl, word, of string) bool {
	rest, is := strings.CutPrefix(f.Name.Name, word)
	if first, _ := utf8.DecodeRuneInString(rest); !is || rest != "" && unicode.IsLower(first) {
		return false
	}
	if f.Type.TypeParams != nil || f.Type.Results.NumFields() > 0 || f.Type.Params.NumFields() != 1 {
		return false
	}
	pointer, is := f.Type.Params.List[0].Type.(*ast.StarExpr)
	if !is {
		return false
	}
	switch to := pointer.X.(type) {
	case *ast.Ident:
		return to.Name == of
	case *ast.SelectorExpr:
		return to.Sel.Name == of
	}
	return false
}
