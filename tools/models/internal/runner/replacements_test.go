package runner

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/testwait"
	"github.com/sjawhar/legion/tools/internal/testcheckout"
	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/selection"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

func TestMain(m *testing.M) {
	var children []string
	if os.Getenv(declaredChild) == "" {
		children = append(children, "TestDeclaredBinaryChild")
	}
	if os.Getenv("MODELS_FIT_DURATION_SAMPLES") == "" && os.Getenv("MODELS_FIT_ZERO_GIT_SAMPLES") == "" {
		children = append(children, "TestFitDurationAnomalies")
	}
	if os.Getenv("MODELS_JAVA") != "1" {
		children = append(children, "TestOneApalacheServerTranspilesTheBytesOfAServerPerTranspile")
	}
	if len(children) > 0 {
		testwait.SkipChildTests(children...)
	}
	if os.Getenv("LEGION_TEST_CHECKOUT") != "" {
		os.Exit(testwait.Run(m))
	}
	testcheckout.Main(m, "replacements_test.go")
}

func TestActualNestedModelCommand(t *testing.T) {
	const modelID = "role-epoch"
	start := os.Getenv("LEGION_TEST_CHECKOUT")
	if start == "" {
		if os.Getenv("TEST_SRCDIR") != "" {
			t.Fatal("the Bazel test must declare source_tree")
		}
		start = "."
	}
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	source, err := manifest.Root(start)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := manifest.Load(t.Context(), source)
	if err != nil {
		t.Fatalf("source catalog control: %v", err)
	}
	if catalog.Len() < 2 {
		t.Fatal("nested command control needs a multi-model manifest")
	}
	models := catalog.Models()
	i := slices.IndexFunc(models, func(model manifest.Model) bool { return model.ID == modelID })
	if i < 0 || len(models[i].GoTests) == 0 {
		t.Fatalf("the catalog has no Go replay for %s", modelID)
	}
	m := models[i]
	s := &session{
		Runner: Runner{
			Root:     source,
			Packages: (&selection.Packages{Root: source, Run: checker.Capture}).List,
		},
		work:    t.TempDir(),
		options: Options{Depth: "ci"},
	}
	tree, err := s.tree(t.Context(), m, treeOptions{test: &m.GoTests[0]})
	if err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(filepath.Join(source, manifest.Path))
	if err != nil {
		t.Fatal(err)
	}
	copied, err := os.ReadFile(filepath.Join(tree, manifest.Path))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(original, copied) {
		t.Fatal("the nested command's manifest differs from the source catalog")
	}
	command := modelsCommand(t, source)
	env := checker.Environment()
	env["GOWORK"] = filepath.Join(tree, "go.work")
	out := checker.Capture(t.Context(), checker.Command{Args: []string{command, "select", "--all", "--depth", "ci"}, Dir: filepath.Join(tree, "tools"), Env: env, SplitStderr: true})
	if out.Incomplete() || out.Code != 0 {
		t.Fatalf("actual nested command: %+v", out)
	}
	var selected []selection.Leg
	if err := json.Unmarshal([]byte(out.Text), &selected); err != nil || !slices.ContainsFunc(selected, func(leg selection.Leg) bool { return leg.ID == modelID }) {
		t.Fatalf("nested selection result: %s (%v)", out.Text, err)
	}
}

const modelsBinaryEnv = "MODELS_BINARY_RLOCATION"

func modelsCommand(t *testing.T, source string) string {
	t.Helper()
	if srcdir := os.Getenv("TEST_SRCDIR"); srcdir != "" {
		runfile := os.Getenv(modelsBinaryEnv)
		if runfile == "" {
			t.Fatalf("%s is unset under Bazel: the target holds //tools/models/cmd/models in its data and names its rlocationpath in %s", modelsBinaryEnv, modelsBinaryEnv)
		}
		return filepath.Join(srcdir, runfile)
	}
	bin := filepath.Join(t.TempDir(), "models")
	out := checker.Capture(t.Context(), checker.Command{Args: []string{"go", "build", "-buildvcs=false", "-o", bin, "./models/cmd/models"}, Dir: filepath.Join(source, "tools"), SplitStderr: true})
	if out.Incomplete() || out.Code != 0 {
		t.Fatalf("go build of the models command: %+v", out)
	}
	return bin
}

func TestFaultRefusesAbsoluteLinkRetarget(t *testing.T) {
	s, m := replacementFixture(t)
	file(t, s.Root, "lib-two/go.mod", "module example.com/lib\ngo 1.23\n")
	file(t, s.Root, "lib-two/lib.go", "package lib\nfunc Value() int { return 2 }\n")
	m.Code = append(m.Code, "lib-two")
	root, err := filepath.EvalSymlinks(s.Root)
	if err != nil {
		t.Fatal(err)
	}
	old, retarget := filepath.Join(root, "lib"), filepath.Join(root, "lib-two")
	if err := os.Symlink(old, filepath.Join(s.Root, "choice")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("choice", filepath.Join(s.Root, "linkedlib")); err != nil {
		t.Fatal(err)
	}
	file(t, s.Root, "mod/go.mod", "module example.com/checks\ngo 1.23\nrequire example.com/lib v0.0.0\nreplace example.com/lib => ../linkedlib\n")
	baseline, err := s.checkGo(t.Context(), m, m.GoTests[0], "", manifest.Depth{}, false, new(string))
	if err != nil || baseline.Verdict.Status != verdict.Pass {
		t.Fatalf("baseline: %+v %v", baseline, err)
	}
	f := manifest.Fault{Name: "retarget", Patch: "patches/retarget.patch", Violates: "agrees"}
	file(t, s.Root, f.Patch, "diff --git a/choice b/choice\n--- a/choice\n+++ b/choice\n@@ -1 +1 @@\n-"+old+"\n\\ No newline at end of file\n+"+retarget+"\n\\ No newline at end of file\n")
	rows := s.goFault(t.Context(), m, f, m.GoTests[0], "", "", manifest.Depth{}, baseline)
	want := "fault patch retargets choice, a symlink whose target " + old + " is absolute; a fault may retarget only a relative link"
	if len(rows) != 1 || rows[0].Verdict.Status != verdict.NoResult || rows[0].Verdict.Detail != want {
		t.Fatalf("fault rows %+v, want one NORESULT row detailed %q", rows, want)
	}
}
