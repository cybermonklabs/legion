package runner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/report"
	"github.com/sjawhar/legion/tools/models/internal/selection"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

type declaredFixture struct {
	r        Runner
	m        selection.Model
	srcdir   string
	library  verdict.LakeLibrary
	declared Declared
	commands []checker.Command
}

func newDeclaredFixture(t *testing.T) *declaredFixture {
	t.Helper()
	r, m, _ := leanFixture(t)
	f := &declaredFixture{r: r, m: m, srcdir: t.TempDir()}
	m.Model.Faults = []manifest.Fault{{Name: "t1-broken", Patch: "faults/t1-broken.patch", Violates: "T1"}}
	file(t, r.Root, "faults/t1-broken.patch", "--- a/lean/Proofs.lean\n+++ b/lean/Proofs.lean\n")
	file(t, r.Root, "lean/lakefile.toml", "name = \"airlock\"\n")
	f.m = m
	var inputs []verdict.LakeInput
	for _, path := range []string{"lean/Proofs.lean", "lean/lakefile.toml", "lean/lean-toolchain", "scripts/axioms.sh"} {
		sum, err := verdict.FileSHA256(filepath.Join(r.Root, path))
		if err != nil {
			t.Fatal(err)
		}
		inputs = append(inputs, verdict.LakeInput{Path: path, SHA256: sum})
	}
	built := verdict.Verdict{Status: verdict.Pass, Detail: "lake build completed successfully"}
	f.library = verdict.LakeLibrary{Model: "airlock", Package: "lean", Proofs: "Proofs.lean", AxiomsScript: "scripts/axioms.sh", Inputs: inputs,
		InputsSHA256: verdict.InputsDigest(inputs), Build: built, Theorems: []verdict.LakeTheorem{
			{Theorem: "Airlock.T1", Build: built, Axioms: verdict.Verdict{Status: verdict.Pass, Detail: "Airlock.T1 axioms: propext"}},
			{Theorem: "Airlock.T2", Build: built, Axioms: verdict.Verdict{Status: verdict.Pass, Detail: "Airlock.T2 axioms: none"}},
		}}
	f.declared = Declared{Model: "airlock", Test2JSON: "_main/test2json"}
	f.r.Capture = func(_ context.Context, c checker.Command) checker.Output {
		f.commands = append(f.commands, c)
		return checker.Output{Code: 1, Text: "unexpected command"}
	}
	return f
}

func (f *declaredFixture) caughtFault(t *testing.T, name string) verdict.LakeFault {
	t.Helper()
	sum, err := verdict.FileSHA256(filepath.Join(f.r.Root, "faults", name+".patch"))
	if err != nil {
		t.Fatal(err)
	}
	return verdict.LakeFault{Model: "airlock", Fault: name, Patch: "faults/" + name + ".patch", PatchSHA256: sum, Violates: "T1", Theorem: "Airlock.T1",
		Package: "lean", InputsSHA256: f.library.InputsSHA256, Stage: "build",
		Verdict: verdict.Verdict{Status: verdict.Pass, Detail: "caught: lake build failed in Airlock.T1"}}
}

func (f *declaredFixture) verdicts(t *testing.T, values ...any) {
	t.Helper()
	f.declared.LeanVerdicts = nil
	for i, value := range values {
		name := filepath.Join("_main", "verdicts", strings.Repeat("v", i+1)+".json")
		if err := os.MkdirAll(filepath.Join(f.srcdir, filepath.Dir(name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := verdict.WriteJSON(filepath.Join(f.srcdir, name), value); err != nil {
			t.Fatal(err)
		}
		f.declared.LeanVerdicts = append(f.declared.LeanVerdicts, name)
	}
}

func (f *declaredFixture) run(t *testing.T, stages ...string) (report.Run, int) {
	t.Helper()
	m := f.m
	m.Stages = stages
	raw, err := json.Marshal(f.declared)
	if err != nil {
		t.Fatal(err)
	}
	env := checker.Environment()
	env["TEST_SRCDIR"] = f.srcdir
	env[DeclaredKey] = string(raw)
	s := &session{Runner: f.r, work: t.TempDir(), options: Options{Depth: "ci", Jobs: 1}, env: env}
	t.Cleanup(func() {
		if s.server != nil {
			s.server.stop()
		}
	})
	s.model(t.Context(), m, nil)
	return s.results, s.results.ExitCode()
}

func rowOf(rows []report.Row, property, stage, fault string) (report.Row, bool) {
	i := slices.IndexFunc(rows, func(r report.Row) bool { return r.Property == property && r.Stage == stage && r.Fault == fault })
	if i < 0 {
		return report.Row{}, false
	}
	return rows[i], true
}

func TestDeclaredLeanRowsComeFromTheVerdictsAndRunNoLake(t *testing.T) {
	f := newDeclaredFixture(t)
	f.verdicts(t, f.library, f.caughtFault(t, "t1-broken"))
	run, status := f.run(t, "build", "axioms")
	if status != 0 || len(f.commands) != 0 {
		t.Fatalf("status %d, commands %v, rows %+v", status, f.commands, run.Rows)
	}
	for _, want := range []struct{ property, stage, fault, detail string }{
		{"T1", "build", "", "lake build completed successfully"},
		{"T2", "build", "", "lake build completed successfully"},
		{"T1", "axioms", "", "Airlock.T1 axioms: propext"},
		{"T2", "axioms", "", "Airlock.T2 axioms: none"},
		{"T1", "build", "t1-broken", "caught: lake build failed in Airlock.T1"},
	} {
		row, ok := rowOf(run.Rows, want.property, want.stage, want.fault)
		if !ok || row.Verdict.Status != verdict.Pass || row.Verdict.Detail != want.detail {
			t.Errorf("row %v: %+v (found %v), want PASS %q", want, row.Verdict, ok, want.detail)
		}
	}
}

func TestDeclaredLeanRefusesAVerdictTheCheckoutDoesNotMatch(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		edit       func(*verdict.LakeLibrary)
		checkout   func(t *testing.T, root string)
	}{
		{"stale input", "the Lean build verdict is stale: lean/Proofs.lean differs", nil, func(t *testing.T, root string) {
			file(t, root, "lean/Proofs.lean", "theorem T1 : True := trivial\n")
		}},
		{"unbuilt source", "the Lean build verdict did not build from lean/Extra.lean", nil, func(t *testing.T, root string) {
			file(t, root, "lean/Extra.lean", "")
		}},
		{"other model", `the Lean build verdict is of model "other"`, func(l *verdict.LakeLibrary) { l.Model = "other" }, nil},
		{"other proofs", "the Lean build verdict read proofs Other.lean", func(l *verdict.LakeLibrary) { l.Proofs = "Other.lean" }, nil},
		{"digest", "the Lean build verdict's inputs do not give its inputs sha256", func(l *verdict.LakeLibrary) { l.InputsSHA256 = "0" }, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDeclaredFixture(t)
			library := f.library
			if tc.edit != nil {
				tc.edit(&library)
			}
			if tc.checkout != nil {
				tc.checkout(t, f.r.Root)
			}
			f.verdicts(t, library, f.caughtFault(t, "t1-broken"))
			run, status := f.run(t, "build", "axioms")
			if status != 1 {
				t.Fatalf("status %d, rows %+v", status, run.Rows)
			}
			for _, want := range [][3]string{{"T1", "build", ""}, {"T1", "axioms", ""}, {"T1", "axioms", "t1-broken"}} {
				row, ok := rowOf(run.Rows, want[0], want[1], want[2])
				if !ok || row.Verdict.Status != verdict.NoResult || want[2] == "" && !strings.Contains(row.Verdict.Detail, tc.want) {
					t.Errorf("row %v: %+v (found %v), want NORESULT with %q", want, row.Verdict, ok, tc.want)
				}
			}
		})
	}
}

func TestDeclaredLeanFaultVerdictsAreExactlyOneAndBound(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		faults     func(f *declaredFixture, t *testing.T) []any
	}{
		{"missing", "holds 0 verdicts of Lean fault t1-broken, want one", func(*declaredFixture, *testing.T) []any { return nil }},
		{"two", "holds 2 verdicts of Lean fault t1-broken, want one", func(f *declaredFixture, t *testing.T) []any {
			return []any{f.caughtFault(t, "t1-broken"), f.caughtFault(t, "t1-broken")}
		}},
		{"patch sha256", "applied faults/t1-broken.patch (sha256 0)", func(f *declaredFixture, t *testing.T) []any {
			v := f.caughtFault(t, "t1-broken")
			v.PatchSHA256 = "0"
			return []any{v}
		}},
		{"violates", "checks T2 (Airlock.T2), not T1 (Airlock.T1)", func(f *declaredFixture, t *testing.T) []any {
			v := f.caughtFault(t, "t1-broken")
			v.Violates, v.Theorem = "T2", "Airlock.T2"
			return []any{v}
		}},
		{"other sources", "patched other sources than the Lean build's", func(f *declaredFixture, t *testing.T) []any {
			v := f.caughtFault(t, "t1-broken")
			v.InputsSHA256 = "0"
			return []any{v}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDeclaredFixture(t)
			f.verdicts(t, append([]any{f.library}, tc.faults(f, t)...)...)
			run, status := f.run(t, "build", "axioms")
			row, ok := rowOf(run.Rows, "T1", "axioms", "t1-broken")
			if status != 1 || !ok || row.Verdict.Status != verdict.NoResult || !strings.Contains(row.Verdict.Detail, tc.want) {
				t.Errorf("status %d, fault row %+v (found %v), want NORESULT with %q", status, row.Verdict, ok, tc.want)
			}
		})
	}
}

func TestDeclaredLeanRefusesAVerdictHoldingNoStatus(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		rows       [][3]string
		verdicts   func(f *declaredFixture, t *testing.T) []any
	}{
		{"fault", `the verdict of Lean fault t1-broken holds the status "", which is no verdict status`, [][3]string{{"T1", "axioms", "t1-broken"}},
			func(f *declaredFixture, t *testing.T) []any {
				v := f.caughtFault(t, "t1-broken")
				v.Verdict.Status = ""
				return []any{f.library, v}
			}},
		{"theorem", `holds the statuses "PASS" and "" of Airlock.T1`, [][3]string{{"T1", "build", ""}, {"T1", "axioms", ""}},
			func(f *declaredFixture, t *testing.T) []any {
				library := f.library
				library.Theorems = slices.Clone(library.Theorems)
				library.Theorems[0].Axioms = verdict.Verdict{Detail: "Airlock.T1 axioms: propext"}
				return []any{library, f.caughtFault(t, "t1-broken")}
			}},
		{"a failing whole build with passing theorem rows", `the Lean build verdict's whole build is FAIL, so no theorem row of it decides anything: lake build failed`,
			[][3]string{{"T1", "build", ""}, {"T1", "axioms", ""}},
			func(f *declaredFixture, t *testing.T) []any {
				library := f.library
				library.Build = verdict.Verdict{Status: verdict.Fail, Detail: "lake build failed"}
				return []any{library, f.caughtFault(t, "t1-broken")}
			}},
		{"two rows of one theorem, the passing one first", "holds more than one row of Airlock.T1, so it does not say which result is that theorem's",
			[][3]string{{"T1", "build", ""}, {"T1", "axioms", ""}},
			func(f *declaredFixture, t *testing.T) []any {
				library := f.library
				failing := library.Theorems[0]
				failing.Build = verdict.Verdict{Status: verdict.Fail, Detail: "build error in Proofs.lean:1"}
				library.Theorems = append(slices.Clone(library.Theorems), failing)
				return []any{library, f.caughtFault(t, "t1-broken")}
			}},
		{"build", `holds the build status "DONE", which is no verdict status`, [][3]string{{"T1", "build", ""}, {"T1", "axioms", ""}},
			func(f *declaredFixture, t *testing.T) []any {
				library := f.library
				library.Build = verdict.Verdict{Status: "DONE", Detail: "lake build completed successfully"}
				return []any{library, f.caughtFault(t, "t1-broken")}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDeclaredFixture(t)
			f.verdicts(t, tc.verdicts(f, t)...)
			run, status := f.run(t, "build", "axioms")
			if status != 1 {
				t.Fatalf("status %d, want 1 and NORESULT rows with %q; rows %+v", status, tc.want, run.Rows)
			}
			for _, want := range tc.rows {
				row, ok := rowOf(run.Rows, want[0], want[1], want[2])
				if !ok || row.Verdict.Status != verdict.NoResult || !strings.Contains(row.Verdict.Detail, tc.want) {
					t.Errorf("row %v: %+v (found %v), want NORESULT with %q", want, row.Verdict, ok, tc.want)
				}
			}
		})
	}
}

func TestDeclaredLeanHoldsTheLeanVerdictsToTheWholeManifestsLeanFaults(t *testing.T) {
	for _, tc := range []struct {
		name, fault, want string
		setup             func(f *declaredFixture, t *testing.T) []any
	}{
		{"a Lean verdict named after a Go fault", "go-drops", "which the manifest lists as a Go fault", func(f *declaredFixture, t *testing.T) []any {
			f.m.AllProperties = append(slices.Clone(f.m.Properties), manifest.Property{Name: "agrees", Kind: "hold", GoTest: "comparison"})
			f.m.Faults = append(slices.Clone(f.m.Faults), manifest.Fault{Name: "go-drops", Patch: "faults/go-drops.patch", Violates: "agrees"})
			file(t, f.r.Root, "faults/go-drops.patch", "--- a/lean/answer.go\n+++ b/lean/answer.go\n")
			return []any{f.library, f.caughtFault(t, "t1-broken"), f.caughtFault(t, "go-drops")}
		}},
		{"no verdict of a Lean fault another leg decides", "t2-broken", "holds 0 verdicts of Lean fault t2-broken, want one", func(f *declaredFixture, t *testing.T) []any {
			f.m.AllProperties = slices.Clone(f.m.Properties)
			f.m.Properties = f.m.Properties[:1]
			f.m.Faults = append(slices.Clone(f.m.Faults), manifest.Fault{Name: "t2-broken", Patch: "faults/t2-broken.patch", Violates: "T2"})
			file(t, f.r.Root, "faults/t2-broken.patch", "--- a/lean/Proofs.lean\n+++ b/lean/Proofs.lean\n")
			return []any{f.library, f.caughtFault(t, "t1-broken")}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDeclaredFixture(t)
			f.verdicts(t, tc.setup(f, t)...)
			run, status := f.run(t, "build", "axioms")
			row, ok := rowOf(run.Rows, "", "axioms", tc.fault)
			if status != 1 || !ok || row.Verdict.Status != verdict.NoResult || !strings.Contains(row.Verdict.Detail, tc.want) {
				t.Errorf("status %d, row of %s %+v (found %v), want NORESULT with %q; rows %+v", status, tc.fault, row.Verdict, ok, tc.want, run.Rows)
			}
		})
	}
}
func TestDeclaredLeanRequiresTheModelsOwnSourcesExactly(t *testing.T) {
	restamp := func(f *declaredFixture, t *testing.T, inputs []verdict.LakeInput) []any {
		t.Helper()
		library := f.library
		library.Inputs, library.InputsSHA256 = inputs, verdict.InputsDigest(inputs)
		fault := f.caughtFault(t, "t1-broken")
		fault.InputsSHA256 = library.InputsSHA256
		return []any{library, fault}
	}
	for _, tc := range []struct {
		name, want string
		arrange    func(f *declaredFixture, t *testing.T) []any
	}{
		{"Lake package metadata the verdict never read", "the Lean build verdict did not build from lean/lake-manifest.json", func(f *declaredFixture, t *testing.T) []any {
			file(t, f.r.Root, "lean/lake-manifest.json", "{\"packages\": []}\n")
			return []any{f.library, f.caughtFault(t, "t1-broken")}
		}},
		{"the axioms script left out of the inputs", "the Lean build verdict did not build from scripts/axioms.sh", func(f *declaredFixture, t *testing.T) []any {
			inputs := slices.DeleteFunc(slices.Clone(f.library.Inputs), func(in verdict.LakeInput) bool { return in.Path == "scripts/axioms.sh" })
			return restamp(f, t, inputs)
		}},
		{"an input that is no source of the model", "built from lean/README.md, which is no source of airlock", func(f *declaredFixture, t *testing.T) []any {
			sum, err := verdict.FileSHA256(filepath.Join(f.r.Root, "lean/README.md"))
			if err != nil {
				t.Fatal(err)
			}
			return restamp(f, t, append(slices.Clone(f.library.Inputs), verdict.LakeInput{Path: "lean/README.md", SHA256: sum}))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDeclaredFixture(t)
			f.verdicts(t, tc.arrange(f, t)...)
			run, status := f.run(t, "build", "axioms")
			if status != 1 {
				t.Fatalf("status %d, want 1 and NORESULT rows with %q; rows %+v", status, tc.want, run.Rows)
			}
			for _, want := range [][2]string{{"T1", "build"}, {"T1", "axioms"}} {
				row, ok := rowOf(run.Rows, want[0], want[1], "")
				if !ok || row.Verdict.Status != verdict.NoResult || !strings.Contains(row.Verdict.Detail, tc.want) {
					t.Errorf("row %v: %+v (found %v), want NORESULT with %q", want, row.Verdict, ok, tc.want)
				}
			}
		})
	}
}

func TestDeclaredLeanFailsAnUnknownFaultVerdictAndNamesAnUncaughtFault(t *testing.T) {
	f := newDeclaredFixture(t)
	file(t, f.r.Root, "faults/comment-only.patch", "")
	unknown := f.caughtFault(t, "comment-only")
	unknown.Stage, unknown.Verdict = "axioms", verdict.Verdict{Status: verdict.Fail, Detail: "fault escaped: Airlock.T1 axioms: propext"}
	f.verdicts(t, f.library, f.caughtFault(t, "t1-broken"), unknown)
	run, status := f.run(t, "build", "axioms")
	row, ok := rowOf(run.Rows, "", "axioms", "comment-only")
	if status != 1 || !ok || row.Verdict.Status != verdict.NoResult ||
		!strings.Contains(row.Verdict.Detail, "planted fault comment-only was not caught: fault escaped") ||
		!strings.Contains(row.Verdict.Detail, "which the manifest does not list") {
		t.Errorf("status %d, row %+v (found %v)", status, row.Verdict, ok)
	}
}

func TestDeclaredLeanFailsAnUncaughtFaultAndNamesIt(t *testing.T) {
	f := newDeclaredFixture(t)
	escaped := f.caughtFault(t, "t1-broken")
	escaped.Stage, escaped.Verdict = "axioms", verdict.Verdict{Status: verdict.Fail, Detail: "fault escaped: Airlock.T1 axioms: propext"}
	f.verdicts(t, f.library, escaped)
	run, status := f.run(t, "build", "axioms")
	row, ok := rowOf(run.Rows, "T1", "axioms", "t1-broken")
	if status != 1 || !ok || row.Verdict.Status != verdict.Fail || row.Verdict.Detail != "planted fault t1-broken was not caught: fault escaped: Airlock.T1 axioms: propext" {
		t.Errorf("status %d, row %+v (found %v)", status, row.Verdict, ok)
	}
}

func TestDeclaredLeanVerdictsThatCannotBeReadLeaveNoFaultUnreported(t *testing.T) {
	f := newDeclaredFixture(t)
	f.verdicts(t, f.caughtFault(t, "t1-broken"))
	run, status := f.run(t, "build", "axioms")
	row, ok := rowOf(run.Rows, "T1", "axioms", "t1-broken")
	if status != 1 || !ok || row.Verdict.Status != verdict.NoResult || row.Verdict.Detail != "planted fault did not produce a result" || len(f.commands) != 0 {
		t.Errorf("status %d, fault row %+v (found %v), commands %v, rows %+v", status, row.Verdict, ok, f.commands, run.Rows)
	}
}

func TestDeclaredLeanRefusesAnyCountOfBuildVerdictsButOne(t *testing.T) {
	for _, tc := range []struct {
		name     string
		verdicts func(f *declaredFixture, t *testing.T) []any
		want     string
	}{
		{"none", func(f *declaredFixture, t *testing.T) []any { return []any{f.caughtFault(t, "t1-broken")} }, "holds 0 Lean build verdicts of airlock, want one"},
		{"two", func(f *declaredFixture, t *testing.T) []any {
			return []any{f.library, f.library, f.caughtFault(t, "t1-broken")}
		}, "holds 2 Lean build verdicts of airlock, want one"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDeclaredFixture(t)
			f.verdicts(t, tc.verdicts(f, t)...)
			run, status := f.run(t, "build", "axioms")
			for _, want := range [][2]string{{"T1", "build"}, {"T1", "axioms"}, {"T2", "axioms"}} {
				row, ok := rowOf(run.Rows, want[0], want[1], "")
				if status != 1 || !ok || row.Verdict.Status != verdict.NoResult || !strings.Contains(row.Verdict.Detail, tc.want) {
					t.Errorf("status %d, row %v %+v (found %v), want NORESULT with %q", status, want, row.Verdict, ok, tc.want)
				}
			}
		})
	}
}

func declaredGoFixture(t *testing.T) *declaredFixture {
	t.Helper()
	f := newDeclaredFixture(t)
	f.m.Properties = []manifest.Property{{Name: "agrees", Kind: "hold", GoTest: "comparison"}}
	f.m.GoTests = []manifest.GoTest{{Name: "comparison", Module: "lean", Package: ".", Run: "^(FuzzCopy|TestSeeds)$", Fuzz: "FuzzCopy", Tags: []string{"leanlink"}}}
	f.m.Faults = []manifest.Fault{{Name: "go-drops", Patch: "faults/go-drops.patch", Violates: "agrees"}, {Name: "readme-row", Patch: "faults/readme-row.patch", Violates: "agrees"}}
	f.m.Depths = map[string]manifest.Depth{"ci": {Seeds: []string{"7"}, Fuzz: "1s"}}
	file(t, f.r.Root, "lean/go.mod", "module example.com/checks\ngo 1.27.3\n")
	file(t, f.r.Root, "lean/testdata/fuzz/FuzzCopy/seed", "go test fuzz v1\nint(1)\n")
	file(t, f.r.Root, "lean/README.md", "the README\n")
	file(t, f.srcdir, "_main/README.patched", "the patched README\n")
	f.declared.GoTests = map[string]DeclaredBinary{"comparison": {Binary: "_main/comparison.test", ImportPath: goPackage}}
	f.declared.GoFaults = map[string]DeclaredBinary{
		"go-drops":   {Binary: "_main/go-drops.test", Patch: "faults/go-drops.patch", Baseline: "comparison"},
		"readme-row": {Binary: "_main/comparison.test", Patch: "faults/readme-row.patch", Baseline: "comparison", Files: map[string]string{"lean/README.md": "_main/README.patched"}},
	}
	return f
}

func goPackageRun(results ...[2]string) string {
	out := ""
	for _, r := range results {
		one := goEvents(r[0], r[1])
		lines := strings.SplitAfter(one, "\n")
		out += strings.Join(lines[1:len(lines)-2], "")
	}
	action := "pass"
	if slices.ContainsFunc(results, func(r [2]string) bool { return r[1] == "fail" }) {
		action = "fail"
	}
	first := strings.SplitAfter(goEvents(results[0][0], action), "\n")
	return first[0] + out + first[len(first)-2]
}

func TestDeclaredGoTestsRunTheirBinariesAndFaultsAfterTheirBaseline(t *testing.T) {
	f := declaredGoFixture(t)
	readme := ""
	f.r.Capture = func(_ context.Context, c checker.Command) checker.Output {
		f.commands = append(f.commands, c)
		binary := c.Args[4]
		switch {
		case filepath.Base(binary) == "go-drops.test":
			return checker.Output{Text: goPackageRun([2]string{"TestSeeds", "fail"}, [2]string{"FuzzCopy", "pass"})}
		case slices.ContainsFunc(c.Args, func(a string) bool { return strings.HasPrefix(a, "-test.fuzz=") }):
			return checker.Output{Text: goEvents("FuzzCopy", "pass")}
		}
		if data, err := os.ReadFile(filepath.Join(c.Dir, "README.md")); err == nil && string(data) == "the patched README\n" {
			readme = c.Dir
			return checker.Output{Text: goPackageRun([2]string{"TestSeeds", "fail"}, [2]string{"FuzzCopy", "pass"})}
		}
		return checker.Output{Text: goPackageRun([2]string{"TestSeeds", "pass"}, [2]string{"FuzzCopy", "pass"})}
	}
	run, status := f.run(t, "go-tests", "fuzz")
	if status != 0 {
		t.Fatalf("status %d, rows %+v", status, run.Rows)
	}
	for _, c := range f.commands {
		if c.Args[0] != filepath.Join(f.srcdir, "_main/test2json") || c.Args[1] != "-t" || c.Args[3] != goPackage {
			t.Errorf("command %v does not run a declared binary through test2json", c.Args)
		}
		if c.Env["LEGION_MODEL_SEEDS"] != "7" || c.Env["GO_TEST_WRAP"] != "0" {
			t.Errorf("command %v runs with seeds %q", c.Args, c.Env["LEGION_MODEL_SEEDS"])
		}
	}
	fuzz, ok := rowOf(run.Rows, "agrees", "fuzz", "")
	if !ok || fuzz.Verdict.Status != verdict.Pass || !strings.HasSuffix(fuzz.Bounds, " uninstrumented") {
		t.Errorf("fuzz row %+v (found %v), want PASS with uninstrumented bounds", fuzz, ok)
	}
	fuzzing := f.commands[slices.IndexFunc(f.commands, func(c checker.Command) bool {
		return slices.ContainsFunc(c.Args, func(a string) bool { return strings.HasPrefix(a, "-test.fuzz=") })
	})]
	if fuzzing.Dir == filepath.Join(f.r.Root, "lean") || !slices.Contains(fuzzing.Args, "-test.fuzztime=1s") ||
		!slices.ContainsFunc(fuzzing.Args, func(a string) bool { return strings.HasPrefix(a, "-test.fuzzcachedir=") }) {
		t.Errorf("fuzz command %v in %s, want a fuzz cache and a copy of the package", fuzzing.Args, fuzzing.Dir)
	}
	for _, fault := range []string{"go-drops", "readme-row"} {
		row, ok := rowOf(run.Rows, "agrees", "go-tests", fault)
		if !ok || row.Verdict.Status != verdict.Pass {
			t.Errorf("fault %s row %+v (found %v), want caught", fault, row.Verdict, ok)
		}
	}
	if readme == "" || strings.HasPrefix(readme, f.r.Root) {
		t.Errorf("the README fault ran in %q, want a copy of the package with the patched README", readme)
	}
}

func TestDeclaredGoFaultWaitsForItsBaselineAndNamesAMissingBinary(t *testing.T) {
	f := declaredGoFixture(t)
	delete(f.declared.GoFaults, "go-drops")
	f.r.Capture = func(_ context.Context, c checker.Command) checker.Output {
		f.commands = append(f.commands, c)
		return checker.Output{Text: goEvents("TestSeeds", "pass") + goEvents("FuzzCopy", "pass")}
	}
	run, _ := f.run(t, "go-tests")
	if row, ok := rowOf(run.Rows, "agrees", "go-tests", "go-drops"); !ok || row.Verdict.Status != verdict.NoResult || !strings.Contains(row.Verdict.Detail, "names no binary for Go fault go-drops") {
		t.Errorf("fault row %+v (found %v)", row.Verdict, ok)
	}
	f = declaredGoFixture(t)
	f.r.Capture = func(_ context.Context, c checker.Command) checker.Output {
		f.commands = append(f.commands, c)
		return checker.Output{Text: goEvents("TestSeeds", "fail") + goEvents("FuzzCopy", "pass")}
	}
	run, status := f.run(t, "go-tests")
	if row, ok := rowOf(run.Rows, "agrees", "go-tests", "go-drops"); status != 1 || !ok || row.Verdict.Detail != unpatched || len(f.commands) != 1 {
		t.Errorf("status %d, fault row %+v (found %v), %d commands", status, row.Verdict, ok, len(f.commands))
	}
}

// TestDeclaredGoFaultIsBoundToItsPatchAndBaseline is the refusal of a fault output that another
// fault's patch made, the shape that let two manifest faults of one property share one binary,
// and of an output built from another Go test. The last case shows the bound output still
// catching its fault.
func TestDeclaredGoFaultIsBoundToItsPatchAndBaseline(t *testing.T) {
	for _, tc := range []struct {
		name, detail string
		declare      func(*declaredFixture)
	}{
		{"the patch of the other fault of this property", "was built from faults/readme-row.patch, not the manifest's faults/go-drops.patch",
			func(f *declaredFixture) {
				b := f.declared.GoFaults["go-drops"]
				b.Patch = "faults/readme-row.patch"
				f.declared.GoFaults["go-drops"] = b
			}},
		{"no patch at all", "was built from no patch, not the manifest's faults/go-drops.patch",
			func(f *declaredFixture) {
				b := f.declared.GoFaults["go-drops"]
				b.Patch = ""
				f.declared.GoFaults["go-drops"] = b
			}},
		{"the baseline of another Go test", "was built from the Go test other, not comparison",
			func(f *declaredFixture) {
				b := f.declared.GoFaults["go-drops"]
				b.Baseline = "other"
				f.declared.GoFaults["go-drops"] = b
			}},
		{"its own patch and baseline", "", func(*declaredFixture) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := declaredGoFixture(t)
			tc.declare(f)
			f.r.Capture = func(_ context.Context, c checker.Command) checker.Output {
				f.commands = append(f.commands, c)
				if strings.Contains(strings.Join(c.Args, " "), "go-drops.test") {
					return checker.Output{Text: goPackageRun([2]string{"TestSeeds", "fail"}, [2]string{"FuzzCopy", "pass"})}
				}
				return checker.Output{Text: goPackageRun([2]string{"TestSeeds", "pass"}, [2]string{"FuzzCopy", "pass"})}
			}
			run, _ := f.run(t, "go-tests")
			row, ok := rowOf(run.Rows, "agrees", "go-tests", "go-drops")
			if !ok {
				t.Fatalf("no fault row in %+v", run.Rows)
			}
			if tc.detail == "" {
				if row.Verdict.Status != verdict.Pass {
					t.Fatalf("fault row %+v, want the fault caught", row.Verdict)
				}
				return
			}
			if row.Verdict.Status != verdict.NoResult || !strings.Contains(row.Verdict.Detail, tc.detail) {
				t.Fatalf("fault row %+v, want NORESULT naming %q", row.Verdict, tc.detail)
			}
		})
	}
}

// TestDeclaredGoTestRequiresAResultForEachSelectedTest holds the declared route to a completed
// result for every test a pattern selects. The first two cases are the refusals: a parent-only
// event stream for a subtest pattern, and a group whose second name the binary does not hold.
// The third shows a run of every selected test still passing.
func TestDeclaredGoTestRequiresAResultForEachSelectedTest(t *testing.T) {
	for _, tc := range []struct {
		name, pattern, events, detail string
		status                        int
	}{
		{"a subtest pattern the run answers with its parent alone", "^TestComparison/zero$", goEvents("TestComparison", "pass"),
			"TestComparison/zero skipped, did not run or did not complete", 1},
		{"a group whose second name no test carries", "^(TestComparison|TestAbsent)$", goEvents("TestComparison", "pass"),
			"TestAbsent skipped, did not run or did not complete", 1},
		{"an unsupported pattern", "^TestComparison$|^TestAbsent$", goEvents("TestComparison", "pass"),
			"which names no list of literal tests", 1},
		{"every selected test completes", "^TestComparison/zero$", goEvents("TestComparison", "pass") + goEvents("TestComparison/zero", "pass"),
			"", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := declaredGoFixture(t)
			f.m.GoTests = []manifest.GoTest{{Name: "comparison", Module: "lean", Package: ".", Run: tc.pattern, Tags: []string{"leanlink"}}}
			f.m.Faults, f.declared.GoFaults = nil, nil
			var ran []string
			f.r.Capture = func(_ context.Context, c checker.Command) checker.Output {
				f.commands = append(f.commands, c)
				ran = c.Args
				return checker.Output{Text: tc.events}
			}
			run, status := f.run(t, "go-tests")
			row, ok := rowOf(run.Rows, "agrees", "go-tests", "")
			if !ok {
				t.Fatalf("no go-tests row in %+v", run.Rows)
			}
			if status != tc.status {
				t.Fatalf("status %d, want %d; row %+v", status, tc.status, row.Verdict)
			}
			if tc.detail == "" {
				if row.Verdict.Status != verdict.Pass {
					t.Fatalf("row %+v, want PASS", row.Verdict)
				}
				if !slices.Contains(ran, "-test.run="+tc.pattern) {
					t.Errorf("run command %v, want it to run the pattern as the manifest gives it", ran)
				}
				return
			}
			if row.Verdict.Status != verdict.NoResult || !strings.Contains(row.Verdict.Detail, tc.detail) {
				t.Fatalf("row %+v, want NORESULT naming %q", row.Verdict, tc.detail)
			}
		})
	}
}

func TestDeclaredGoFileFaultRunsFromACheckoutOverlayItsInputsPointInto(t *testing.T) {
	for _, tc := range []struct{ name, input string }{
		{"a file of the package", "lean/testdata/inputs/data.txt"},
		{"a file outside the package", "inputs/data.txt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := declaredGoFixture(t)
			f.m.GoTests = []manifest.GoTest{{Name: "comparison", Module: "lean", Package: ".", Run: "^TestSeeds$", Tags: []string{"leanlink"}}}
			f.m.Faults = []manifest.Fault{{Name: "inputs-row", Patch: "faults/inputs-row.patch", Violates: "agrees"}}
			f.m.Inputs = []manifest.Input{{Use: "go-test-data", Depth: "ci", Path: tc.input}}
			file(t, f.r.Root, tc.input, "baseline\n")
			file(t, f.srcdir, "_main/data.patched", "patched\n")
			f.declared.GoFaults = map[string]DeclaredBinary{"inputs-row": {Binary: "_main/comparison.test", Patch: "faults/inputs-row.patch", Baseline: "comparison", Files: map[string]string{tc.input: "_main/data.patched"}}}
			var seen []string
			f.r.Capture = func(_ context.Context, c checker.Command) checker.Output {
				f.commands = append(f.commands, c)
				data, err := os.ReadFile(strings.Split(c.Env["LEGION_MODEL_INPUTS"], "\n")[0])
				if err != nil {
					return checker.Output{Code: 1, Text: err.Error()}
				}
				seen = append(seen, string(data))
				if string(data) == "patched\n" {
					return checker.Output{Text: goEvents("TestSeeds", "fail")}
				}
				return checker.Output{Text: goEvents("TestSeeds", "pass")}
			}
			run, status := f.run(t, "go-tests")
			row, ok := rowOf(run.Rows, "agrees", "go-tests", "inputs-row")
			if status != 0 || !ok || row.Verdict.Status != verdict.Pass {
				t.Fatalf("status %d, fault row %+v (found %v), want the fault caught; the runs read %q; rows %+v", status, row.Verdict, ok, seen, run.Rows)
			}
			if !slices.Equal(seen, []string{"baseline\n", "patched\n"}) {
				t.Errorf("the baseline and the fault read %q through LEGION_MODEL_INPUTS, want the baseline bytes and then the patched bytes", seen)
			}
		})
	}
}
