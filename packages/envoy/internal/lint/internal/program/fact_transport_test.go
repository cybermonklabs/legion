package program_test

import (
	"bytes"
	"encoding/gob"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

type transportedPackage struct {
	Path string
	Gob  []byte
}

type transportedFact struct {
	Packages []transportedPackage
}

const factFixturePath = "github.com/sjawhar/envoy/internal/facttransport"

func TestPackageFactsRoundTripTheCompleteDiamond(t *testing.T) {
	results := factFixture(t, program.Analyzer)
	originals := map[string]*program.Package{}
	facts := map[string]transportedFact{}
	for _, result := range results {
		path := result.Pass.Pkg.Path()
		facts[path] = readTransportedFact(t, ownPackageFact(t, result))
		for _, pkg := range result.Result.(*program.Result).Summary.Packages {
			if pkg.Path == path {
				originals[path] = pkg
			}
		}
	}
	want := []string{factFixturePath + "/leaf", factFixturePath + "/left", factFixturePath + "/right", factFixturePath + "/top"}
	top, ok := facts[factFixturePath+"/top"]
	if !ok || len(top.Packages) != len(want) {
		t.Fatalf("top fact has %d packages, want the four-package diamond", len(top.Packages))
	}
	for index, carried := range top.Packages {
		if carried.Path != want[index] || len(carried.Gob) == 0 {
			t.Fatalf("carried package %d is %q with %d gob bytes, want %q with one complete package", index, carried.Path, len(carried.Gob), want[index])
		}
		var decoded, original program.Package
		decodeFactValue(t, carried.Gob, &decoded)
		decodeFactValue(t, encodeFactValue(t, originals[carried.Path]), &original)
		if !reflect.DeepEqual(decoded, original) {
			t.Errorf("carried package %s differs from its complete original\ngot: %#v\nwant: %#v", carried.Path, decoded, original)
		}
		var own []byte
		for _, entry := range facts[carried.Path].Packages {
			if entry.Path == carried.Path {
				own = entry.Gob
			}
		}
		if !bytes.Equal(carried.Gob, own) {
			t.Errorf("top re-encoded %s instead of carrying its original bytes", carried.Path)
		}
	}
	for _, result := range results {
		if result.Pass.Pkg.Path() != factFixturePath+"/top" {
			continue
		}
		decoded := result.Result.(*program.Result)
		if len(decoded.Summary.Packages) != len(want) {
			t.Fatalf("Result retains %d decoded packages, want 4", len(decoded.Summary.Packages))
		}
		for index, pkg := range decoded.Summary.Packages {
			var original program.Package
			decodeFactValue(t, encodeFactValue(t, originals[pkg.Path]), &original)
			var actual program.Package
			decodeFactValue(t, encodeFactValue(t, pkg), &actual)
			if pkg.Path != want[index] || !reflect.DeepEqual(actual, original) {
				t.Errorf("Result does not retain the full decoded package %q", want[index])
			}
			if decoded.Program().Package(pkg.Path) != pkg {
				t.Errorf("Program does not use Result's decoded package %s", pkg.Path)
			}
		}
		leaf := decoded.Program().Package(factFixturePath + "/leaf")
		if leaf == nil || !slices.ContainsFunc(leaf.Texts, func(fn program.TextFunc) bool { return fn.Name == factFixturePath+"/leaf.Text" }) {
			t.Error("the diamond lost the indirect leaf's text function")
		}
	}
}

func TestPackageFactsDecodeEachPathOnceAndCarryItsBytes(t *testing.T) {
	leaf := &program.Package{
		Path: factFixturePath + "/leaf", Name: "leaf", Files: []string{"internal/facttransport/leaf/leaf.go"},
		Strings: []string{"", "statement-hash"}, Clause: program.Pos{Line: 1, Column: 1},
		Functions: []program.Function{{
			Name:          "Read",
			Code:          "function-pin",
			Signed:        true,
			Pools:         []program.Pool{{Method: "Begin"}, {Method: "Exec", SQL: &program.SQL{}}, {Method: "Query", SQL: &program.SQL{Known: true, Text: "select 1"}}},
			RowStatements: []program.RowStatement{{Hash: 1, OneRow: true}},
		}},
	}
	type renamedPackage program.Package
	original := encodeFactValue(t, (*renamedPackage)(leaf))
	left := types.NewPackage(factFixturePath+"/left", "left")
	right := types.NewPackage(factFixturePath+"/right", "right")
	imports := map[string]transportedFact{
		left.Path(): {Packages: []transportedPackage{
			{Path: leaf.Path, Gob: original},
			{Path: left.Path(), Gob: encodeFactValue(t, &program.Package{Path: left.Path(), Name: "left"})},
		}},
		right.Path(): {Packages: []transportedPackage{
			{Path: leaf.Path, Gob: []byte{0xff}},
			{Path: right.Path(), Gob: encodeFactValue(t, &program.Package{Path: right.Path(), Name: "right"})},
		}},
	}
	result, fact, err := runWithTransportedFacts(t, []*types.Package{left, right}, imports)
	if err != nil {
		t.Fatalf("an already-decoded path was decoded again: %v", err)
	}
	if len(result.Summary.Packages) != 4 {
		t.Fatalf("Result retains %d decoded packages, want leaf, left, right and top", len(result.Summary.Packages))
	}
	if got := result.Program().Package(leaf.Path); !reflect.DeepEqual(got, leaf) {
		t.Fatalf("the carried package lost fields or nil SQL pointers\ngot: %#v\nwant: %#v", got, leaf)
	}
	var paths []string
	for _, entry := range readTransportedFact(t, fact).Packages {
		paths = append(paths, entry.Path)
		if entry.Path == leaf.Path && !bytes.Equal(entry.Gob, original) {
			t.Error("the exported fact re-encoded a carried package")
		}
	}
	want := []string{leaf.Path, left.Path(), right.Path(), factFixturePath + "/top"}
	if !slices.Equal(paths, want) {
		t.Errorf("exported paths are %q, want each diamond path once in order: %q", paths, want)
	}
}

func TestPackageFactsRejectAnUndecodablePackage(t *testing.T) {
	imported := types.NewPackage(factFixturePath+"/left", "left")
	_, _, err := runWithTransportedFacts(t, []*types.Package{imported}, map[string]transportedFact{
		imported.Path(): {Packages: []transportedPackage{{Path: factFixturePath + "/leaf", Gob: []byte{0xff}}}},
	})
	if err == nil {
		t.Fatal("an undecodable package was accepted instead of failing analysis")
	}
}

func TestPackageFactBytesMatchAcrossProcesses(t *testing.T) {
	const modeEnv = "ENVOY_PROGRAM_FACT_PROCESS_MODE"
	const outputEnv = "ENVOY_PROGRAM_FACT_PROCESS_OUTPUT"
	type firstUse struct{ First []string }
	type otherUse struct{ Other []int }
	type output struct {
		Probe []byte
		Facts [][]byte
	}
	if mode := os.Getenv(modeEnv); mode != "" {
		if mode == "serial" {
			runtime.GOMAXPROCS(1)
			if err := gob.NewEncoder(io.Discard).Encode(firstUse{}); err != nil {
				t.Fatal(err)
			}
			if err := gob.NewEncoder(io.Discard).Encode(otherUse{}); err != nil {
				t.Fatal(err)
			}
		} else {
			runtime.GOMAXPROCS(4)
			if err := gob.NewEncoder(io.Discard).Encode(otherUse{}); err != nil {
				t.Fatal(err)
			}
			if err := gob.NewEncoder(io.Discard).Encode(firstUse{}); err != nil {
				t.Fatal(err)
			}
		}
		noise := &analysis.Analyzer{
			Name: "facttypenoise", Doc: "encodes unrelated types while package prerequisites run",
			Run: func(*analysis.Pass) (any, error) {
				values := []any{program.Call{}, program.TextCallGraph{}, program.SQL{}, struct{ Noise []uint64 }{}, struct{ More []bool }{}}
				if mode != "serial" {
					slices.Reverse(values)
				}
				for range 16 {
					for _, value := range values {
						if err := gob.NewEncoder(io.Discard).Encode(value); err != nil {
							return nil, err
						}
					}
				}
				return nil, nil
			},
		}
		analyzer := *program.Analyzer
		analyzer.Requires = append(slices.Clone(program.Analyzer.Requires), noise)
		results := factFixture(t, &analyzer)
		slices.SortFunc(results, func(a, b *analysistest.Result) int {
			return strings.Compare(a.Pass.Pkg.Path(), b.Pass.Pkg.Path())
		})
		got := output{Probe: encodeFactValue(t, firstUse{})}
		for _, result := range results {
			got.Facts = append(got.Facts, encodeFactValue(t, ownPackageFact(t, result)))
		}
		if err := os.WriteFile(os.Getenv(outputEnv), encodeFactValue(t, got), 0600); err != nil {
			t.Fatal(err)
		}
		return
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var runs [2]output
	for index, mode := range []string{"serial", "concurrent"} {
		path := filepath.Join(t.TempDir(), "facts.gob")
		child := exec.CommandContext(t.Context(), binary, "-test.run=^"+t.Name()+"$", "-test.count=1")
		child.Env = append(os.Environ(), modeEnv+"="+mode, outputEnv+"="+path)
		if log, err := child.CombinedOutput(); err != nil {
			t.Fatalf("%s fact process: %v\n%s", mode, err, log)
		}
		encoded, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		decodeFactValue(t, encoded, &runs[index])
	}
	if bytes.Equal(runs[0].Probe, runs[1].Probe) {
		t.Fatal("the two processes did not vary gob type first-use order")
	}
	if len(runs[0].Facts) != 4 || len(runs[1].Facts) != 4 {
		t.Fatalf("the processes exported %d and %d facts, want four each", len(runs[0].Facts), len(runs[1].Facts))
	}
	for index := range runs[0].Facts {
		if !bytes.Equal(runs[0].Facts[index], runs[1].Facts[index]) {
			t.Errorf("fact %d differs across processes with different type first-use and analyzer concurrency", index)
		}
	}
}

func factFixture(t *testing.T, analyzer *analysis.Analyzer) []*analysistest.Result {
	t.Helper()
	dir, cleanup, err := analysistest.WriteFiles(map[string]string{
		factFixturePath + "/leaf/leaf.go": `package leaf // want package:".*"
type runner interface { run() }
type base struct{}
func (base) run() {}
func (base) stop() {}
type (r1 struct{ base }; r2 struct{ base }; r3 struct{ base }; r4 struct{ base }; r5 struct{ base }; r6 struct{ base }; r7 struct{ base }; r8 struct{ base })
type (s1 struct{ base }; s2 struct{ base }; s3 struct{ base }; s4 struct{ base }; s5 struct{ base }; s6 struct{ base }; s7 struct{ base }; s8 struct{ base })
func runners() []runner { return []runner{r1{}, r2{}, r3{}, r4{}, r5{}, r6{}, r7{}, r8{}} }
func stoppers() []interface{ stop() } { return []interface{ stop() }{s1{}, s2{}, s3{}, s4{}, s5{}, s6{}, s7{}, s8{}} }
const statement = "select 1"
func Text() string { return statement }
`,
		factFixturePath + "/left/left.go": `package left // want package:".*"
import "github.com/sjawhar/envoy/internal/facttransport/leaf"
func Text() string { return leaf.Text() }
`,
		factFixturePath + "/right/right.go": `package right // want package:".*"
import "github.com/sjawhar/envoy/internal/facttransport/leaf"
func Text() string { return leaf.Text() }
`,
		factFixturePath + "/top/top.go": `package top // want package:".*"
import (
 "github.com/sjawhar/envoy/internal/facttransport/left"
 "github.com/sjawhar/envoy/internal/facttransport/right"
)
func Text() string { return left.Text() + right.Text() }
`,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	results := analysistest.Run(t, dir, analyzer, factFixturePath+"/leaf", factFixturePath+"/left", factFixturePath+"/right", factFixturePath+"/top")
	if len(results) != 4 {
		t.Fatalf("analyzed %d fixture packages, want 4", len(results))
	}
	for _, result := range results {
		if result.Err != nil || result.Pass == nil {
			t.Fatalf("fixture analysis failed: %v", result.Err)
		}
	}
	return results
}

func runWithTransportedFacts(t *testing.T, imports []*types.Package, facts map[string]transportedFact) (*program.Result, analysis.Fact, error) {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "/fixture/internal/facttransport/top/top.go", "package top", 0)
	if err != nil {
		t.Fatal(err)
	}
	pkg := types.NewPackage(factFixturePath+"/top", "top")
	pkg.SetImports(imports)
	var exported analysis.Fact
	pass := &analysis.Pass{
		Analyzer: program.Analyzer, Fset: fset, Files: []*ast.File{file}, Pkg: pkg,
		TypesInfo: &types.Info{
			Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{},
			Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{},
		},
		ResultOf: map[*analysis.Analyzer]any{sqltext.Analyzer: &sqltext.Result{}},
		ImportPackageFact: func(imported *types.Package, into analysis.Fact) bool {
			fact, ok := facts[imported.Path()]
			if ok {
				decodeFactValue(t, encodeFactValue(t, fact), into)
			}
			return ok
		},
		ExportPackageFact: func(fact analysis.Fact) { exported = fact },
	}
	result, err := program.Analyzer.Run(pass)
	if err != nil {
		return nil, exported, err
	}
	return result.(*program.Result), exported, nil
}

func ownPackageFact(t *testing.T, result *analysistest.Result) analysis.Fact {
	t.Helper()
	for _, fact := range result.Action.AllPackageFacts() {
		if fact.Package == result.Pass.Pkg {
			return fact.Fact
		}
	}
	t.Fatalf("%s exported no package fact", result.Pass.Pkg.Path())
	return nil
}

func readTransportedFact(t *testing.T, fact analysis.Fact) transportedFact {
	t.Helper()
	if fact == nil {
		t.Fatal("analysis exported no fact")
	}
	var transported transportedFact
	decodeFactValue(t, encodeFactValue(t, fact), &transported)
	return transported
}

func encodeFactValue(t *testing.T, value any) []byte {
	t.Helper()
	var encoded bytes.Buffer
	if err := gob.NewEncoder(&encoded).Encode(value); err != nil {
		t.Fatalf("encode fact value: %v", err)
	}
	return encoded.Bytes()
}

func decodeFactValue(t *testing.T, encoded []byte, into any) {
	t.Helper()
	if err := gob.NewDecoder(bytes.NewReader(encoded)).Decode(into); err != nil {
		t.Fatalf("decode fact value: %v", err)
	}
}
