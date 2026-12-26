package contractsource

import (
	"context"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/ssa"
)

func TestAnalyzePrimitiveEffectsTiny(t *testing.T) {
	root, err := filepath.Abs("testdata/primitives")
	if err != nil {
		t.Fatal(err)
	}
	inputs, err := ComputeInputs(root, sampleRevision, BuildSelection{GOOS: "linux", GOARCH: "amd64"})
	if err != nil {
		t.Fatal(err)
	}
	program, err := Load(context.Background(), root, inputs, "./...")
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := Analyze(program)
	if err != nil {
		t.Fatal(err)
	}
	var dependencies []Dependency
	unresolved := len(manifest.Unknown)
	for _, site := range manifest.Sites {
		dependencies = append(dependencies, site.Dependencies...)
		if len(site.Unknown) != 0 {
			unresolved++
			t.Logf("%s:%d %s: %v", site.Location.File, site.Location.Line, site.Location.Function, site.Unknown)
		}
	}
	want := []Dependency{{Table: "entries", Columns: []string{"id"}}}
	if !reflect.DeepEqual(dependencies, want) {
		t.Errorf("dependencies = %+v, want %+v", dependencies, want)
	}
	if unresolved != 0 {
		t.Errorf("unresolved entries = %d, want zero; manifest unknown = %v", unresolved, manifest.Unknown)
	}
}

func TestAnalyzePrimitiveModelGap(t *testing.T) {
	manifest := analyzeEffectFixture(t, "effectgap", nil)
	for _, site := range manifest.Sites {
		if strings.HasSuffix(site.Location.Function, ".Use") {
			reason := strings.Join(site.Unknown, "\n")
			if len(site.Unknown) == 0 || !strings.Contains(reason, "example.com/effectgap.primitive") {
				t.Fatalf("unmodeled primitive has no callee-attributed blocking reason: %q", reason)
			}
			return
		}
	}
	t.Fatal("unmodeled primitive has no blocking site")
}

func TestAnalyzePrimitiveBuildMismatch(t *testing.T) {
	manifest := analyzeEffectFixture(t, "primitives", func(program *Program) {
		program.Inputs.GoVersion = "go1.27.4"
	})
	assertPrimitiveBlocked(t, manifest, PrimitiveFunction{Package: "runtime", Name: "getg"})
}

func TestAnalyzePrimitiveSourceMismatch(t *testing.T) {
	manifest := analyzeEffectFixture(t, "primitives", func(program *Program) {
		if program.SourceFiles == nil {
			program.SourceFiles = make(map[string]string)
		}
		program.SourceFiles["goroot/src/runtime/stubs.go"] = strings.Repeat("0", 64)
	})
	assertPrimitiveBlocked(t, manifest, PrimitiveFunction{Package: "runtime", Name: "getg"})
}

func TestAnalyzeRegisteredCapturedCallback(t *testing.T) {
	manifest := analyzeEffectFixture(t, "effectcallback", nil)
	for _, site := range manifest.Sites {
		if !strings.Contains(site.Location.Function, ".Register$") {
			continue
		}
		for _, dependency := range site.Dependencies {
			if dependency.Table == "entries" && (dependency.AllColumns || slices.Contains(dependency.Columns, "label")) {
				return
			}
		}
		if len(site.Unknown) != 0 {
			return
		}
	}
	t.Fatal("registered closure lost its captured SQL dependency and has no explicit unknown")
}

func TestAnalyzePrimitiveCallbackComposition(t *testing.T) {
	manifest := analyzeEffectFixture(t, "primitives", nil)
	stored, invoked, captured := false, false, false
	for _, effect := range manifest.Effects {
		for _, callback := range effect.Callbacks.Targets {
			if effect.Function.Package == "sync" && effect.Function.Name == "runtime_registerPoolCleanup" &&
				callback.Target == "sync.poolCleanup" && callback.Action == "store" && callback.Timing == "later" {
				stored = true
			}
			if effect.Function.Package == "runtime" && effect.Function.Name == "systemstack" &&
				callback.Target != "" && callback.Action == "invoke" && callback.Timing == "immediate" {
				invoked = true
				captured = captured || len(callback.Captured) != 0
			}
		}
	}
	if !stored || !invoked || !captured {
		t.Fatalf("callback effects: stored pool cleanup=%t immediate invocation=%t captured state=%t", stored, invoked, captured)
	}

	program := loadEffectFixture(t, "effectcallback")
	var callback *ssa.Function
	for _, pkg := range program.Packages {
		if candidate := pkg.Func("ReadLabel"); candidate != nil {
			callback = candidate
		}
	}
	if callback == nil {
		t.Fatal("callback fixture has no ReadLabel function")
	}
	for _, id := range []PrimitiveFunction{
		{Package: "runtime", Name: "systemstack"},
		{Package: "sync", Name: "runtime_registerPoolCleanup"},
	} {
		t.Run(id.Package+"."+id.Name, func(t *testing.T) {
			var primitive *ssa.Function
			for _, pkg := range program.SSA.AllPackages() {
				if pkg.Pkg.Path() == id.Package {
					primitive = pkg.Func(id.Name)
				}
			}
			if primitive == nil {
				t.Fatal("loaded program has no primitive", id)
			}
			a := newAnalyzer(program)
			a.boundary(callback, callback.Pos(), &ssa.CallCommon{Args: []ssa.Value{callback}}, primitive)
			a.drain()
			want := []Dependency{{Table: "entries", Columns: []string{"label"}}}
			if len(a.manifest.Sites) == 0 || !slices.ContainsFunc(a.manifest.Sites, func(site Site) bool {
				return reflect.DeepEqual(site.Dependencies, want) && len(site.Unknown) != 0
			}) {
				t.Fatalf("callback SQL did not reach judgment sites: %+v", a.manifest.Sites)
			}
			wrong := newAnalyzer(program)
			wrong.boundary(callback, callback.Pos(), &ssa.CallCommon{Args: []ssa.Value{primitive.Params[0]}}, primitive)
			if !slices.ContainsFunc(wrong.manifest.Sites, func(site Site) bool { return len(site.Unknown) != 0 }) {
				t.Fatal("unresolved callback argument has no blocking judgment site")
			}
		})
	}
}

func assertPrimitiveBlocked(t *testing.T, manifest Manifest, id PrimitiveFunction) {
	t.Helper()
	for _, effect := range manifest.Effects {
		if effect.Function == id {
			t.Fatalf("invalid model identity produced a modeled effect: %+v", effect)
		}
	}
	for _, site := range manifest.Sites {
		if len(site.Unknown) != 0 && strings.Contains(strings.Join(site.Unknown, "\n"), id.Package+"."+id.Name) {
			return
		}
	}
	t.Fatalf("invalid model identity has no blocking site for %+v", id)
}

func analyzeEffectFixture(t *testing.T, fixture string, change func(*Program)) Manifest {
	t.Helper()
	program := loadEffectFixture(t, fixture)
	if change != nil {
		change(program)
	}
	manifest, err := Analyze(program)
	if err != nil {
		t.Fatal(err)
	}
	return manifest
}

func loadEffectFixture(t *testing.T, fixture string) *Program {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("testdata", fixture))
	if err != nil {
		t.Fatal(err)
	}
	inputs, err := ComputeInputs(root, sampleRevision, BuildSelection{GOOS: "linux", GOARCH: "amd64"})
	if err != nil {
		t.Fatal(err)
	}
	program, err := Load(context.Background(), root, inputs, "./...")
	if err != nil {
		t.Fatal(err)
	}
	return program
}
