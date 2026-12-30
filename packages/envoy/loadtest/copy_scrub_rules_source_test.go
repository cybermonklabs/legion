package main

import (
	"go/ast"
	"go/token"
	"go/types"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/gosource"
)

// TestTheScrubsRulesHoldEachFileItsCodeStandsIn follows this package's functions, variables and
// constants from scrubPrivateData, and holds copyScrubSources to the files that declare them.
func TestTheScrubsRulesHoldEachFileItsCodeStandsIn(t *testing.T) {
	t.Parallel()
	decidesNothing := map[string]string{
		"copy_multiply.go": "it writes the copy's steps, and names the triggers that a rename pauses",
		"stubembed.go":     "it makes the vector that replaces a private one, from the seed and the row's id alone",
	}
	fset := token.NewFileSet()
	files, err := gosource.ParseDir(fset, ".", gosource.BuildSelected)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}}
	// No importer: a name of another package stays unknown, and only this package's are followed.
	config := types.Config{Error: func(error) {}}
	pkg, _ := config.Check("loadtest", fset, files, info)
	bodies := map[types.Object]ast.Node{}
	for _, file := range files {
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				bodies[info.Defs[d.Name]] = d
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					if value, ok := spec.(*ast.ValueSpec); ok {
						for _, name := range value.Names {
							bodies[info.Defs[name]] = value
						}
					}
				}
			}
		}
	}
	scrub := pkg.Scope().Lookup("scrubPrivateData")
	if bodies[scrub] == nil {
		t.Fatal("the package declares no scrubPrivateData")
	}
	reached := map[types.Object]bool{scrub: true}
	first := map[string]string{}
	for queue := []types.Object{scrub}; len(queue) > 0; queue = queue[1:] {
		name := filepath.Base(fset.Position(queue[0].Pos()).Filename)
		if first[name] == "" {
			first[name] = queue[0].Name()
		}
		ast.Inspect(bodies[queue[0]], func(node ast.Node) bool {
			if id, ok := node.(*ast.Ident); ok {
				if used := info.Uses[id]; used != nil && bodies[used] != nil && !reached[used] {
					reached[used] = true
					queue = append(queue, used)
				}
			}
			return true
		})
	}
	embedded, err := fs.Glob(copyScrubSources, "*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range slices.Sorted(maps.Keys(first)) {
		if !slices.Contains(embedded, name) && decidesNothing[name] == "" {
			t.Errorf("the scrub reaches %s of %s, which copyScrubSources does not hold", first[name], name)
		}
	}
	for _, name := range slices.Concat(embedded, slices.Sorted(maps.Keys(decidesNothing))) {
		if first[name] == "" {
			t.Errorf("the scrub reaches nothing of %s", name)
		}
	}
}

func TestTheDigestOfTheScrubsSourcesReadsCodeAndNoComment(t *testing.T) {
	t.Parallel()
	digest := func(code, words string) string {
		t.Helper()
		sum, err := digestSources(fstest.MapFS{"rules.go": {Data: []byte(code)}, "words.txt": {Data: []byte(words)}})
		if err != nil {
			t.Fatal(err)
		}
		return sum
	}
	const code = "package rules\n\nfunc private(n int) bool {\n\treturn n > 1\n}\n"
	want := digest(code, "alpha\n")
	if got := digest("// Package rules has a comment.\npackage rules\n\n// private has one.\nfunc private(n int) bool {\n\n\treturn n > 1 // and another\n}\n", "alpha\n"); got != want {
		t.Error("other comments give another digest")
	}
	for name, got := range map[string]string{
		"another number in a function": digest("package rules\n\nfunc private(n int) bool {\n\treturn n > 2\n}\n", "alpha\n"),
		"another word":                 digest(code, "bravo\n"),
	} {
		if got == want {
			t.Errorf("%s gives the same digest", name)
		}
	}
}
