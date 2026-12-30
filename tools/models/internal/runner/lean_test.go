package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/deplibs/deplibstest"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/selection"
)

func leanFixture(t *testing.T) (Runner, selection.Model, *bytes.Buffer) {
	t.Helper()
	root := t.TempDir()
	var stdout bytes.Buffer
	r := Runner{Root: root, Stdout: &stdout, Stderr: io.Discard, PrepareLean: func(context.Context, checker.Env, string) error { return nil }, Packages: func(context.Context, manifest.GoTest) (map[string][]string, error) { return nil, nil }}
	for name, contents := range map[string]string{"lean/lean-toolchain": "leanprover/lean4:test\n", "lean/README.md": "", "lean/Proofs.lean": "theorem T1 : True := by\n  trivial\ntheorem T2 : True := by trivial\n", "scripts/axioms.sh": ""} {
		file(t, root, name, contents)
	}
	m := selection.Model{Model: manifest.Model{ID: "airlock", Kind: "lean", Dir: "lean", Lean: manifest.Lean{Exe: "airlock-model", Proofs: "Proofs.lean", AxiomsScript: "scripts/axioms.sh", ExeEnv: "MODEL_EXE"},
		Properties: []manifest.Property{{Name: "T1", Theorem: "Airlock.T1"}, {Name: "T2", Theorem: "Airlock.T2"}},
		Depths:     map[string]manifest.Depth{"ci": {}},
	}}
	r.Capture = func(_ context.Context, c checker.Command) checker.Output { return lakeOutput(t, c) }
	return r, m, &stdout
}

func linkedLeanFixture(t *testing.T) (Runner, selection.Model, *bytes.Buffer, *bool) {
	t.Helper()
	r, m, out := leanFixture(t)
	m.Lean.Cgo = true
	m.Properties = []manifest.Property{{Name: "agrees", GoTest: "comparison"}}
	m.Stages = []string{"go-tests"}
	m.GoTests = []manifest.GoTest{{Name: "comparison", Module: "lean", Package: ".", Run: "^TestComparison$", Tags: []string{"leanlink"}}}
	m.Inputs = []manifest.Input{{Use: "lean-source", Depth: "ci", Path: "./wire/answer.h"}}
	file(t, r.Root, "wire/answer.h", "#define ANSWER 42\n")
	file(t, r.Root, "lean/go.mod", "module fixture.test/model\ngo 1.27.3\n")
	file(t, r.Root, "lean/link.go", `//go:build leanlink

package model
// #include "answer.h"
// extern int legion_named_answer;
// extern int legion_direct_answer;
import "C"
func answer() int { return int(C.ANSWER) + int(C.legion_named_answer) + int(C.legion_direct_answer) - 84 }
`)
	file(t, r.Root, "lean/link_test.go", `package model
import "testing"
func TestComparison(t *testing.T) {
	if got := answer(); got != 42 { t.Fatal(got) }
}
`)
	omitFaultLibrary := false
	r.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		build, cgo := slices.Equal(c.Args, []string{"lake", "build"}), slices.Equal(c.Args, []string{"lake", "build", "cgo"})
		if !build && !cgo {
			return checker.Capture(ctx, c)
		}
		b, err := os.ReadFile(filepath.Join(c.Dir, "..", "wire", "answer.h"))
		if err != nil {
			return checker.Output{Code: 1, Text: err.Error()}
		}
		if deep, err := os.ReadFile(filepath.Join(c.Dir, "..", "wire", "deep.h")); err == nil {
			b = deep
		}
		if build {
			file(t, c.Dir, ".lake/build/bin/airlock-model", "")
		} else if !omitFaultLibrary || string(b) == "#define ANSWER 42\n" {
			writeLakeCgo(t, c.Dir, string(b))
		}
		return checker.Output{Text: "Build completed successfully.\n"}
	}
	return r, m, out, &omitFaultLibrary
}

// TestTheCgoLayoutComesFromItsOwnLakeTarget is the control of the standalone cgo layout: the Lake
// package lays `.lake/build/cgo` out under its own target, which is no default target, so a run
// that does not build that target by name finds no layout at all. The fake lake here writes the
// layout for `lake build cgo` alone, as the fixture model's Lake package does.
func TestTheCgoLayoutComesFromItsOwnLakeTarget(t *testing.T) {
	t.Run("the run builds the target by name", func(t *testing.T) {
		r, m, out, _ := linkedLeanFixture(t)
		var targets []string
		capture := r.Capture
		r.Capture = func(ctx context.Context, c checker.Command) checker.Output {
			if c.Args[0] == "lake" {
				targets = append(targets, strings.Join(c.Args, " "))
			}
			return capture(ctx, c)
		}
		run(t, r, []selection.Model{m}, Options{Depth: "ci"}, 0)
		if !slices.Contains(targets, "lake build cgo") || !strings.Contains(out.String(), "PASS airlock agrees go-tests") {
			t.Fatalf("lake calls %v:\n%s", targets, out)
		}
	})
	t.Run("a cgo target that fails is no result", func(t *testing.T) {
		r, m, out, _ := linkedLeanFixture(t)
		capture := r.Capture
		r.Capture = func(ctx context.Context, c checker.Command) checker.Output {
			if slices.Equal(c.Args, []string{"lake", "build", "cgo"}) {
				return checker.Output{Code: 1, Text: "error: no such target: cgo\n"}
			}
			return capture(ctx, c)
		}
		run(t, r, []selection.Model{m}, Options{Depth: "ci"}, 1)
		if !strings.Contains(out.String(), "NORESULT airlock agrees go-tests: lake build cgo: error: no such target: cgo") {
			t.Fatalf("a failed cgo target:\n%s", out)
		}
	})
}

func readLakeHeader(t *testing.T, root string) {
	t.Helper()
	file(t, root, "lean/link.go", `//go:build leanlink

package model
import (
	"fmt"
	"os"
)
func answer() (got int) {
	header, err := os.ReadFile(".lake/build/cgo/include/answer.h")
	if err != nil { panic(err) }
	if _, err := fmt.Sscanf(string(header), "#define ANSWER %d", &got); err != nil { panic(err) }
	return got
}
`)
}

func TestLinkedLeanBuildGoLinksTheLakeOutput(t *testing.T) {
	r, m, _, _ := linkedLeanFixture(t)
	if err := r.BuildGo(t.Context(), []manifest.Model{m.Model}); err != nil {
		t.Fatal(err)
	}
}

func TestCgoFlagQuotesAnArgumentGoWouldSplit(t *testing.T) {
	for arg, want := range map[string]string{"/a/libm.a": "/a/libm.a", "/a b/libm.a": "'/a b/libm.a'", "/a b/it's.a": `"/a b/it's.a"`} {
		if got, err := cgoFlag(arg); err != nil || got != want {
			t.Errorf("cgoFlag(%q) = %q, %v; want %q", arg, got, err, want)
		}
	}
	if got, err := cgoFlag(`/a b/it's "x".a`); err == nil {
		t.Errorf("cgoFlag of both quotes = %q, want an error", got)
	}
}

func TestTheCgoLinkFlagsGroupEveryLakeArchive(t *testing.T) {
	r, m, _, _ := linkedLeanFixture(t)
	capture := r.Capture
	var flags string
	r.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		out := capture(ctx, c)
		if c.Args[0] == "go" && c.Env["CGO_LDFLAGS"] != "" {
			flags = c.Env["CGO_LDFLAGS"]
		}
		return out
	}
	if err := r.BuildGo(t.Context(), []manifest.Model{m.Model}); err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(flags)
	start, end := slices.Index(fields, "-Wl,--start-group"), slices.Index(fields, "-Wl,--end-group")
	archives := 0
	for i, field := range fields {
		if !strings.HasSuffix(field, ".a") {
			continue
		}
		archives++
		if start < 0 || end < 0 || i < start || i > end {
			t.Errorf("CGO_LDFLAGS %q leaves %s outside a linker group", flags, field)
		}
	}
	if archives == 0 || end != len(fields)-1 {
		t.Fatalf("CGO_LDFLAGS %q holds %d archives, want each one in a group that ends the flags", flags, archives)
	}
}

func TestLeanGoCheckCompilesAgainstLakeOutput(t *testing.T) {
	r, m, out, omitFaultLibrary := linkedLeanFixture(t)
	t.Run("run", func(t *testing.T) {
		two := m
		two.GoTests = append(slices.Clone(m.GoTests), manifest.GoTest{Name: "again", Module: "lean", Package: ".", Run: "^TestComparison$", Tags: []string{"leanlink"}})
		two.Properties = append(slices.Clone(m.Properties), manifest.Property{Name: "againAgrees", GoTest: "again"})
		run(t, r, []selection.Model{two}, Options{Depth: "ci"}, 0)
		if !strings.Contains(out.String(), "PASS airlock agrees go-tests") || !strings.Contains(out.String(), "PASS airlock againAgrees go-tests") {
			t.Fatalf("two entries of one linked package in one tree: %s", out)
		}
		file(t, r.Root, "wire/answer.h", "#define ANSWER 43\n")
		run(t, r, []selection.Model{m}, Options{Depth: "ci"}, 1)
		if !strings.Contains(out.String(), "FAIL airlock agrees go-tests") {
			t.Fatal(out)
		}
		file(t, r.Root, "wire/answer.h", "#define ANSWER 42\n")
	})
	t.Run("fault", func(t *testing.T) {
		file(t, r.Root, "fault.patch", `--- a/wire/answer.h
+++ b/wire/answer.h
@@ -1 +1 @@
-#define ANSWER 42
+#define ANSWER 43
`)
		m.Faults = []manifest.Fault{{Name: "changed-library", Patch: "fault.patch", Violates: "agrees"}}
		run(t, r, []selection.Model{m}, Options{Depth: "ci"}, 0)
		out.Reset()
		*omitFaultLibrary = true
		run(t, r, []selection.Model{m}, Options{Depth: "ci"}, 1)
		if !strings.Contains(out.String(), "lake build cgo did not produce .lake/build/cgo") {
			t.Fatal(out)
		}
	})
}

func TestADeclaredGoTestBinaryComparesWithTheBuiltLeanProgram(t *testing.T) {
	for _, linked := range []bool{false, true} {
		t.Run(fmt.Sprintf("linked=%t", linked), func(t *testing.T) {
			r, m, out := leanFixture(t)
			m.Lean.Cgo = linked
			m.Properties = []manifest.Property{{Name: "agrees", GoTest: "comparison"}}
			m.Stages = []string{"go-tests"}
			m.GoTests = []manifest.GoTest{{Name: "comparison", Module: "mod", Package: "./checks", Run: "^TestComparison$"}}
			file(t, r.Root, "mod/go.mod", "module example.com\ngo 1.27.3\n")
			file(t, r.Root, "mod/checks/checks_test.go", "package checks\n")
			runfiles := t.TempDir()
			t.Setenv("TEST_SRCDIR", runfiles)
			t.Setenv("MODELS_GO_TEST_BINARY", `{"model":"airlock","module":"mod","package":"./checks","import_path":"example.com/checks","binary":"_main/checks.test","test2json":"_main/test2json"}`)
			var declared []string
			r.Capture = func(_ context.Context, c checker.Command) checker.Output {
				if c.Args[0] == "lake" {
					return lakeOutput(t, c)
				}
				if c.Args[0] != filepath.Join(runfiles, "_main/test2json") {
					return checker.Output{Code: 1, Text: "no Go toolchain"}
				}
				info, err := os.Stat(c.Env["MODEL_EXE"])
				if err != nil || !info.Mode().IsRegular() {
					t.Errorf("the declared binary got MODEL_EXE=%q: %v", c.Env["MODEL_EXE"], err)
				}
				declared = append(declared, c.Args[len(c.Args)-1])
				return checker.Output{Text: goEvents("TestComparison", "pass")}
			}
			status := map[bool]int{false: 0, true: 1}[linked]
			run(t, r, []selection.Model{m}, Options{Depth: "ci"}, status)
			if want := []string{"-test.run=^TestComparison$"}; linked && declared != nil || !linked && !slices.Equal(declared, want) {
				t.Fatalf("the declared binary ran with %q:\n%s", declared, out)
			}
		})
	}
}

func TestAFailedCgoHandOffFailsEveryEntryOfItsTree(t *testing.T) {
	r, m, out, _ := linkedLeanFixture(t)
	capture := r.Capture
	r.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		got := capture(ctx, c)
		if slices.Equal(c.Args, []string{"lake", "build", "cgo"}) {
			file(t, c.Dir, ".lake/build/cgo/libzz.a", "!<arch>\nbad")
		}
		return got
	}
	m.GoTests = append(slices.Clone(m.GoTests), manifest.GoTest{Name: "again", Module: "lean", Package: ".", Run: "^TestComparison$", Tags: []string{"leanlink"}})
	m.Properties = append(slices.Clone(m.Properties), manifest.Property{Name: "againAgrees", GoTest: "again"})
	run(t, r, []selection.Model{m}, Options{Depth: "ci"}, 1)
	for _, property := range []string{"agrees", "againAgrees"} {
		if !strings.Contains(out.String(), "NORESULT airlock "+property+" go-tests: hand Lake's cgo output") {
			t.Errorf("%s: want NORESULT naming the failed hand-off\n%s", property, out)
		}
	}
}

func TestLinkedLeanFaultsStayWithinTheirInputs(t *testing.T) {
	r, _, out, _ := linkedLeanFixture(t)
	readLakeHeader(t, r.Root)
	capture, headers := r.Capture, map[string]string{}
	r.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		if c.Args[0] == "go" && c.Args[1] == "test" {
			flags, header := c.Env["CGO_CFLAGS"], contents(t, filepath.Join(c.Dir, ".lake/build/cgo/include/answer.h"))
			if used, ok := headers[flags]; ok && used != header {
				t.Errorf("CGO_CFLAGS %q is the same for the headers %q and %q, so go could reuse a compile of the other", flags, used, header)
			}
			headers[flags] = header
		}
		return capture(ctx, c)
	}
	t.Run("fast fault cannot see deep inputs", func(t *testing.T) {
		out.Reset()
		file(t, r.Root, "wire/deep.h", "#define ANSWER 43\n")
		file(t, r.Root, "lean/Proofs.lean", "theorem T1 : True := by trivial\n")
		contents := `--- a/lean/Proofs.lean
+++ b/lean/Proofs.lean
@@ -1 +1 @@
-theorem T1 : True := by trivial
+theorem T1 : True := by trivial -- same theorem
`
		loaded := loadLeanCgoFixture(t, r.Root, "wire/answer.h", contents)
		run(t, r, []selection.Model{loaded}, Options{Depth: "ci"}, 1)
		if !strings.Contains(out.String(), "fault escaped: Go tests passed: TestComparison") {
			t.Fatal(out)
		}
		out.Reset()
		loaded = loadLeanCgoFixture(t, r.Root, "wire/answer.h", contents+`--- a/wire/deep.h
+++ b/wire/deep.h
@@ -1 +1 @@
-#define ANSWER 43
+#define ANSWER 44
`)
		run(t, r, []selection.Model{loaded}, Options{Depth: "ci"}, 1)
		if !strings.Contains(out.String(), "inactive Lean source wire/deep.h") {
			t.Fatal(out)
		}
	})
	for _, source := range []string{"wire/answer-link.h", "lean/include/answer.h"} {
		t.Run("fault patches "+source, func(t *testing.T) {
			out.Reset()
			file(t, r.Root, "shared/answer.h", "#define ANSWER 42\n")
			addLink := func(name, to string) {
				t.Helper()
				if err := os.Symlink(to, filepath.Join(r.Root, name)); err != nil && !os.IsExist(err) {
					t.Fatal(err)
				}
			}
			if source == "wire/answer-link.h" {
				addLink(source, "../shared/answer.h")
			} else {
				addLink("lean/include", "../shared")
			}
			linked := r
			linked.Capture = func(ctx context.Context, c checker.Command) checker.Output {
				build, cgo := slices.Equal(c.Args, []string{"lake", "build"}), slices.Equal(c.Args, []string{"lake", "build", "cgo"})
				if !build && !cgo {
					return r.Capture(ctx, c)
				}
				b, err := os.ReadFile(filepath.Join(c.Dir, "..", source))
				if err != nil {
					return checker.Output{Code: 1, Text: err.Error()}
				}
				if build {
					file(t, c.Dir, ".lake/build/bin/airlock-model", "")
				} else {
					writeLakeCgo(t, c.Dir, string(b))
				}
				return checker.Output{Text: "Build completed successfully.\n"}
			}
			loaded := loadLeanCgoFixture(t, r.Root, source, `--- a/shared/answer.h
+++ b/shared/answer.h
@@ -1 +1 @@
-#define ANSWER 42
+#define ANSWER 43
`)
			run(t, linked, []selection.Model{loaded}, Options{Depth: "ci"}, 0)
		})
	}
	t.Run("disabled cgo does not pass via Go fallback", func(t *testing.T) {
		t.Setenv("CGO_ENABLED", "0")
		r, m, out, _ := linkedLeanFixture(t)
		file(t, r.Root, "lean/fallback.go", `//go:build !cgo

package model
func answer() int { return 42 }
`)
		status, err := r.Run(t.Context(), []selection.Model{m}, Options{Depth: "ci"})
		if err != nil || status != 1 || !strings.Contains(out.String(), "requires CGO_ENABLED=1") {
			t.Errorf("run: status=%d err=%v\n%s", status, err, out)
		}
		if err := r.BuildGo(t.Context(), []manifest.Model{m.Model}); err == nil || !strings.Contains(err.Error(), "requires CGO_ENABLED=1") {
			t.Errorf("build-go: got %v, want linked cgo refusal", err)
		}
	})
}

func loadLeanCgoFixture(t *testing.T, root, source, patch string) selection.Model {
	t.Helper()
	file(t, root, "fault.patch", patch)
	file(t, root, manifest.Path, fmt.Sprintf(`{"schema":1,"models":[{
		"id":"airlock","kind":"lean","protocol":"Links a test header.","owner":"DEMO-1","dir":"lean","code":[],
		"lean":{"exe":"airlock-model","proofs":"Proofs.lean","axioms_script":"scripts/axioms.sh","exe_env":"MODEL_EXE","cgo":true},
		"properties":[{"name":"agrees","kind":"hold","go_test":"comparison"}],
		"go_tests":[{"name":"comparison","module":"lean","package":".","run":"^TestComparison$","tags":["leanlink"]}],
		"inputs":[{"use":"lean-source","depth":"ci","path":%q},{"use":"lean-source","depth":"deep","path":"wire/deep.h"}],
		"faults":[{"name":"changed-library","patch":"fault.patch","violates":"agrees"}],
		"depths":{"ci":{"limit":"1m"},"deep":{}}
	}]}`, source))
	catalog, err := manifest.Load(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	return selection.Model{Model: catalog.Models()[0], Stages: []string{"go-tests"}}
}

func lakeOutput(t *testing.T, c checker.Command) checker.Output {
	t.Helper()
	if slices.Equal(c.Args, []string{"lake", "build"}) {
		file(t, c.Dir, ".lake/build/bin/airlock-model", "")
		return checker.Output{Text: "warning: Airlock/Proofs.lean: declaration uses 'sorry'\nBuild completed successfully.\n", Elapsed: new(1400 * time.Millisecond)}
	}
	if c.Args[0] != "bash" || !c.SplitStderr || !manifest.RegularFile(c.Args[1]) {
		t.Fatalf("unexpected axioms command: %+v", c)
	}
	return checker.Output{Text: "'Airlock.T1' depends on axioms: [sorryAx]\n", Code: 1}
}

func writeLakeCgo(t *testing.T, dir, header string) {
	t.Helper()
	file(t, dir, ".lake/build/cgo/include/answer.h", header)
	named := filepath.Join(dir, ".lake", "toolchain", "libnamed.a")
	file(t, dir, ".lake/toolchain/libnamed.a", string(deplibstest.Archive(t, deplibstest.Member{Name: "named.o", Symbol: "legion_named_answer", Object: deplibstest.DataObject(t, "legion_named_answer", 42, "legion_lean_missing_named")})))
	file(t, dir, ".lake/build/cgo/libanswer.a", string(deplibstest.Archive(t, deplibstest.Member{Name: "answer.o", Symbol: "legion_direct_answer", Object: deplibstest.DataObject(t, "legion_direct_answer", 42, "legion_lean_missing_direct")})))
	file(t, dir, ".lake/build/cgo/libmodel.a", "GROUP ( "+named+" )\n")
}

func run(t *testing.T, r Runner, models []selection.Model, o Options, want int) {
	t.Helper()
	if got, err := r.Run(t.Context(), models, o); err != nil || got != want {
		t.Fatalf("status=%d want %d, err=%v", got, want, err)
	}
}

func contents(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type event struct {
	Package, Action, Test, Output string
	Elapsed                       *float64
}

func reportEvents(t *testing.T, path string) []event {
	t.Helper()
	var events []event
	for line := range strings.SplitSeq(strings.TrimSuffix(contents(t, path), "\n"), "\n") {
		var e event
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatal(err)
		}
		events = append(events, e)
	}
	return events
}

func TestBuildWithSorryDoesNotPassTheorem(t *testing.T) {
	r, m, stdout := leanFixture(t)
	m.Properties = m.Properties[:1]
	m.Stages = []string{"build"}
	o := Options{Depth: "ci", Report: filepath.Join(r.Root, "report.jsonl"), Summary: filepath.Join(r.Root, "summary.md")}
	var calls []string
	capture := r.Capture
	r.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		calls = append(calls, c.Args[0])
		return capture(ctx, c)
	}
	run(t, r, []selection.Model{m}, o, 0)
	if !slices.Equal(calls, []string{"lake"}) || !strings.Contains(stdout.String(), "PASS airlock T1 build") || !strings.Contains(contents(t, o.Summary), "`airlock` / `T1`: not decided by this run.") {
		t.Fatalf("%v %s", calls, stdout)
	}
	var actions []string
	for _, e := range reportEvents(t, o.Report) {
		if e.Test == "T1" {
			actions = append(actions, e.Action)
		}
	}
	if !slices.Equal(actions, []string{"run", "output", "output"}) {
		t.Fatal(actions)
	}
	m.Stages = append(m.Stages, "axioms")
	run(t, r, []selection.Model{m}, o, 1)
	if !strings.Contains(stdout.String(), "FAIL airlock T1 axioms: Airlock.T1 depends on additional axioms: sorryAx") || !slices.ContainsFunc(reportEvents(t, o.Report), func(e event) bool { return e.Test == "T1" && e.Action == "fail" }) {
		t.Fatal(stdout)
	}
}

func fuzzFixture(r Runner, m *selection.Model, t *testing.T) {
	t.Helper()
	m.Properties = []manifest.Property{{Name: "agrees", GoTest: "comparison"}}
	m.Stages = []string{"fuzz"}
	m.Depths = map[string]manifest.Depth{"ci": {Fuzz: "3s"}}
	m.GoTests = []manifest.GoTest{{Name: "comparison", Module: "lean", Package: ".", Run: "^TestComparison$", Fuzz: "FuzzComparison"}}
	file(t, r.Root, "lean/go.mod", "go 1.27.3\n")
}

func TestFuzzStageDecidesItsGoProperty(t *testing.T) {
	for _, test := range []struct {
		action string
		status int
	}{{"pass", 0}, {"fail", 1}} {
		t.Run(test.action, func(t *testing.T) {
			r, m, stdout := leanFixture(t)
			workers := distinctCPUs(t)
			fuzzFixture(r, &m, t)
			m.GoTests[0].Tags = []string{"integration", "lean"}
			m.GoTests[0].Postgres = true
			t.Setenv("LEGION_TEST_PG_DSN", "test-dsn")
			m.Depths["ci"] = manifest.Depth{Limit: "1m", Fuzz: "3s", Seeds: []string{"1", "42"}, Cases: "7"}
			m.Inputs = []manifest.Input{{Use: "go-test-data", Depth: "ci", Path: "lean/input"}}
			m.Faults = []manifest.Fault{{Name: "example-fault", Patch: "lean/fault.patch", Violates: "agrees"}}
			file(t, r.Root, "lean/input", "")
			cache := t.TempDir()
			corpus := filepath.Join("fuzz", goPackage, "FuzzComparison")
			file(t, cache, filepath.Join(corpus, "entry"), "abc")
			const pattern = "^FuzzComparison$"
			text := goEvents("FuzzComparison", test.action)
			var calls [][]string
			var checkDeadline time.Time
			r.Capture = func(ctx context.Context, c checker.Command) checker.Output {
				deadline, ok := ctx.Deadline()
				if !ok || !checkDeadline.IsZero() && !checkDeadline.Equal(deadline) {
					t.Fatalf("check %v did not share the model deadline: %v", c.Args, deadline)
				}
				checkDeadline = deadline
				calls = append(calls, c.Args)
				if c.Args[0] == "lake" {
					return lakeOutput(t, c)
				}
				if c.Env["LEGION_TEST_PG_DSN"] != "test-dsn" || !manifest.RegularFile(c.Env["MODEL_EXE"]) || c.Env["LEGION_MODEL_INPUTS"] != filepath.Join(c.Dir, "input") || c.Env["LEGION_MODEL_SEEDS"] != "1,42" || c.Env["LEGION_MODEL_CASES"] != "7" {
					t.Fatalf("env: %+v", c.Env)
				}
				if (c.Env["GOMAXPROCS"] == workers) != (c.Args[1] == "test") {
					t.Fatalf("%v ran with GOMAXPROCS=%q: only the fuzz run gets the %s CPUs the process may use", c.Args, c.Env["GOMAXPROCS"], workers)
				}
				switch c.Args[1] {
				case "list":
					return checker.Output{Text: goPackage + "\n", Elapsed: new(250 * time.Millisecond)}
				case "env":
					return checker.Output{Text: cache + "\n", Elapsed: new(250 * time.Millisecond)}
				case "test":
					if c.Timeout != checker.Timeout+3*time.Second || !c.SplitStderr {
						t.Fatalf("test command: %+v", c)
					}
					return checker.Output{Text: text, Code: test.status, Elapsed: new(3500 * time.Millisecond)}
				default:
					t.Fatalf("unplanned command %v", c.Args)
					return checker.Output{}
				}
			}
			o := Options{Depth: "ci", EnforceLimit: true, Report: filepath.Join(r.Root, "report.jsonl")}
			run(t, r, []selection.Model{m}, o, test.status)
			want := [][]string{{"lake", "build"}, {"go", "list", "-tags", "integration,lean", "-f", "{{.ImportPath}}", "."}, {"go", "env", "GOCACHE"}, {"go", "test", "-tags", "integration,lean", "-trimpath", "-count=1", "-json", "-run", pattern, "-fuzz", pattern, "-fuzztime", "3s", "-timeout=0", "-parallel", workers, "."}}
			if !slices.EqualFunc(calls, want, slices.Equal[[]string, string]) {
				t.Fatalf("%v, want %v", calls, want)
			}
			bounds := "run=" + pattern + " cases=7 fuzztime=3s"
			if !strings.Contains(stdout.String(), "Go fuzz corpus: "+filepath.Join(cache, corpus)+" (1 entries, 3 bytes)") || !strings.Contains(stdout.String(), "  - fuzz ("+bounds+"): 4.0s") || strings.Contains(stdout.String(), "All selected checks passed.") != (test.status == 0) {
				t.Fatal(stdout)
			}
			if !strings.HasSuffix(contents(t, o.Report), text) {
				t.Fatal("baseline events changed")
			}
			var end []string
			for _, e := range reportEvents(t, o.Report) {
				if e.Package != "models:airlock" {
					continue
				}
				if strings.Contains(e.Output, "agrees fuzz:") && (!strings.HasPrefix(e.Output, strings.ToUpper(test.action)+" airlock agrees fuzz:") || !strings.Contains(e.Output, "bounds="+bounds) || !strings.Contains(e.Output, "time=4.0s]")) {
					t.Fatalf("verdict: %s", e.Output)
				}
				if e.Action == test.action {
					want := 4.0
					if e.Test == "" {
						want = 5.4
					}
					if e.Elapsed == nil || *e.Elapsed != want {
						t.Fatalf("%+v", e)
					}
					end = append(end, e.Test)
				}
			}
			if !slices.Equal(end, []string{"agrees", ""}) {
				t.Fatalf("terminal events %v", end)
			}
		})
	}
}

func TestPostgresFuzzWithoutDSNDoesNotStartGo(t *testing.T) {
	r, m, stdout := leanFixture(t)
	fuzzFixture(r, &m, t)
	m.GoTests[0].Postgres = true
	t.Setenv("LEGION_TEST_PG_DSN", "")
	t.Setenv("DISPATCH_TEST_DATABASE_URL", "")
	r.Packages = func(context.Context, manifest.GoTest) (map[string][]string, error) {
		t.Fatal("listed Go dependencies without a DSN")
		return nil, nil
	}
	var calls [][]string
	r.Capture = func(_ context.Context, c checker.Command) checker.Output {
		calls = append(calls, c.Args)
		return lakeOutput(t, c)
	}
	run(t, r, []selection.Model{m}, Options{Depth: "ci"}, 1)
	if len(calls) != 1 || !slices.Equal(calls[0], []string{"lake", "build"}) ||
		!strings.Contains(stdout.String(), "NORESULT airlock agrees fuzz: PostgreSQL test requires LEGION_TEST_PG_DSN") {
		t.Fatalf("calls %v:\n%s", calls, stdout)
	}
}

func TestSuccessfulExitWithProofErrorIsNoResult(t *testing.T) {
	r, m, stdout := leanFixture(t)
	m.Properties = m.Properties[:1]
	m.Stages = []string{"build"}
	r.Capture = func(_ context.Context, c checker.Command) checker.Output {
		return checker.Output{Text: "error: Proofs.lean:2:2: unsolved goals\n", Elapsed: new(2 * time.Second)}
	}
	run(t, r, []selection.Model{m}, Options{Depth: "ci"}, 1)
	if !strings.Contains(stdout.String(), "NORESULT airlock T1 build: build failed in T1") || !strings.Contains(stdout.String(), "time=2.0s]") {
		t.Fatal(stdout)
	}
}
