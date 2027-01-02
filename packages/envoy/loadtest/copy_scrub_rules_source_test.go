package main

import (
	"go/ast"
	"go/token"
	"go/types"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/gosource"
)

// TestTheScrubsRulesHoldEachFileItsCodeStandsIn follows this package's functions, variables and
// constants from scrubPrivateData, and holds copyScrubSources to the files that declare them. A
// declaration of another file passes only by its name, so a list there that the scrub comes to read fails.
func TestTheScrubsRulesHoldEachFileItsCodeStandsIn(t *testing.T) {
	t.Parallel()
	decidesNothing := map[string]string{
		"copy_constraints.go copyConstraintsAside": "it lists the constraints that a stored row may break",
		"copy_constraints.go runStatements":        "it runs the statements that its caller gives",
		"copy_constraints.go withChecksAside":      "it runs a write without those checks and adds them back",
		"copy_multiply.go copyOwedSchema":          "it names the schema that keeps what the snapshot owed",
		"copy_multiply.go copyProgress.mark":       "it records that a step has ended",
		"copy_multiply.go copyProgress.markRaw":    "it writes that record",
		"copy_multiply.go copyStepCensus":          "it names the record of the census",
		"copy_parallel.go copyWriteWorkers":        "it says how many tables are written at once",
		"copy_parallel.go eachPausedTrigger":       "it sets the mode of each trigger of a list that its caller gives",
		"copy_parallel.go inParallel":              "it runs a function over a list in several connections",
		"copy_parallel.go setKeyTriggers":          "it turns the triggers that copyKeyTriggers names off or on",
		"row_text.go rowTextHash":                  "it names a row's text in a refusal, so nothing that the copy writes holds it",
		"stubembed.go stubEmbedDimension":          "it is the length of a vector",
		"stubembed.go stubEmbedVectorOf":           "it makes the vector that replaces a private one, from the seed and the row's id alone",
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
	bodies, symbols := map[types.Object]ast.Node{}, map[types.Object]string{}
	for _, file := range files {
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				bodies[info.Defs[d.Name]] = d
				if d.Recv != nil {
					symbols[info.Defs[d.Name]] = strings.TrimPrefix(types.ExprString(d.Recv.List[0].Type), "*") + "."
				}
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
	embedded, err := fs.Glob(copyScrubSources, "*.go")
	if err != nil {
		t.Fatal(err)
	}
	reached := map[types.Object]bool{scrub: true}
	first, outside := map[string]string{}, map[string]bool{}
	for queue := []types.Object{scrub}; len(queue) > 0; queue = queue[1:] {
		name := filepath.Base(fset.Position(queue[0].Pos()).Filename)
		symbol := symbols[queue[0]] + queue[0].Name()
		if first[name] == "" {
			first[name] = symbol
		}
		if !slices.Contains(embedded, name) {
			outside[name+" "+symbol] = true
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
	for _, symbol := range slices.Sorted(maps.Keys(outside)) {
		if decidesNothing[symbol] == "" {
			t.Errorf("the scrub reaches %s, which copyScrubSources does not hold", symbol)
		}
	}
	for _, symbol := range slices.Sorted(maps.Keys(decidesNothing)) {
		if !outside[symbol] {
			t.Errorf("the scrub does not reach %s", symbol)
		}
	}
	for _, name := range embedded {
		if first[name] == "" {
			t.Errorf("the scrub reaches nothing of %s", name)
		}
	}
	if !reached[pkg.Scope().Lookup("copyServerVocabulary")] {
		t.Error("the scrub does not reach copyServerVocabulary, the words that its digest holds")
	}
}

// TestTheDigestHoldsTheTriggersThatTheScrubPauses changes each name in the lists of triggers and
// tables that the scrub or the multiply pauses, in the file that declares the list. The scrub's
// digest changes with each of its own, and with none of the multiply's.
func TestTheDigestHoldsTheTriggersThatTheScrubPauses(t *testing.T) {
	t.Parallel()
	embedded, err := fs.Glob(copyScrubSources, "*.go")
	if err != nil {
		t.Fatal(err)
	}
	scrub := fstest.MapFS{}
	for _, name := range embedded {
		text, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		scrub[name] = &fstest.MapFile{Data: text}
	}
	want, err := digestSources(scrub, copyServerVocabulary)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	files, err := gosource.ParseDir(fset, ".", gosource.BuildSelected)
	if err != nil {
		t.Fatal(err)
	}
	lists := map[string]bool{"copyKeyTriggers": true, "copyPausedTriggers": true, "copyBulkWrites": false, "copyQuietTables": false, "copyQuietTriggersSQL": false, "copyTextVectors": false}
	for _, file := range files {
		ast.Inspect(file, func(node ast.Node) bool {
			value, ok := node.(*ast.ValueSpec)
			if !ok {
				return true
			}
			ofTheScrub, listed := lists[value.Names[0].Name]
			if !listed {
				return false
			}
			delete(lists, value.Names[0].Name)
			ast.Inspect(value, func(node ast.Node) bool {
				held, ok := node.(*ast.BasicLit)
				if !ok || held.Kind != token.STRING {
					return true
				}
				at := fset.Position(held.End())
				name := filepath.Base(at.Filename)
				text, err := os.ReadFile(name)
				if err != nil {
					t.Fatal(err)
				}
				changed := maps.Clone(scrub)
				if changed[name] != nil {
					changed[name] = &fstest.MapFile{Data: slices.Insert(text, at.Offset-1, 'x')}
				}
				got, err := digestSources(changed, copyServerVocabulary)
				if err != nil {
					t.Fatal(err)
				}
				if (got != want) != ofTheScrub {
					t.Errorf("another %.60s in %s of %s changes the digest: %t, want %t", held.Value, value.Names[0].Name, name, got != want, ofTheScrub)
				}
				return true
			})
			return false
		})
	}
	for _, list := range slices.Sorted(maps.Keys(lists)) {
		t.Errorf("the package declares no %s", list)
	}
}

func TestTheDigestHoldsTheWordsThatTheScrubKeeps(t *testing.T) {
	kept := copyServerVocabulary
	t.Cleanup(func() { copyServerVocabulary = kept })
	digest := func() string {
		t.Helper()
		sum, err := digestScrubRules()
		if err != nil {
			t.Fatal(err)
		}
		return sum
	}
	want := digest()
	copyServerVocabulary = maps.Clone(kept)
	if got := digest(); got != want {
		t.Error("the same words give another digest")
	}
	copyServerVocabulary["brindlemoor"] = true
	if got := digest(); got == want {
		t.Error("one word more gives the same digest")
	}
}

func TestTheDigestOfTheScrubsSourcesReadsCodeAndNoComment(t *testing.T) {
	t.Parallel()
	digest := func(code, word string) string {
		t.Helper()
		sum, err := digestSources(fstest.MapFS{"rules.go": {Data: []byte(code)}}, map[string]bool{word: true})
		if err != nil {
			t.Fatal(err)
		}
		return sum
	}
	const code = "package rules\n\nfunc private(n int) bool {\n\treturn n > 1\n}\n"
	want := digest(code, "alpha")
	if got := digest("// Package rules has a comment.\npackage rules\n\n// private has one.\nfunc private(n int) bool {\n\n\treturn n > 1 // and another\n}\n", "alpha"); got != want {
		t.Error("other comments give another digest")
	}
	for name, got := range map[string]string{
		"another number in a function": digest("package rules\n\nfunc private(n int) bool {\n\treturn n > 2\n}\n", "alpha"),
		"another word":                 digest(code, "bravo"),
	} {
		if got == want {
			t.Errorf("%s gives the same digest", name)
		}
	}
}

// TestTheScrubRulesAreThoseOfTheStandingCopies: a run refuses a copy that other rules scrubbed (requireScrubIdentity),
// so with another digest here no run takes a copy that stands. Change the digest only where each copy is made anew.
func TestTheScrubRulesAreThoseOfTheStandingCopies(t *testing.T) {
	t.Parallel()
	const standing = "e81b8ec2ab5aad037d231bc9a675b37a382bfd26035a116936963b0c0bb0e241"
	if rules, err := digestScrubRules(); err != nil || rules != standing {
		t.Errorf("the scrub's rules have the digest %s (%v), and the copies that stand were scrubbed by %s", rules, err, standing)
	}
}
