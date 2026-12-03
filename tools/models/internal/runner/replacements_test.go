package runner

//ci:reads tests/models/manifest.json TestActualNestedModelCommand loads the committed manifest from the repository root (../../../.., manifest.Load)
//ci:reads packages/daemon/** TestActualNestedModelCommand stages the real go workspace from the repository root (source, ../../../..) through s.tree, which copies every file of the daemon module
//ci:reads packages/envoy/** TestActualNestedModelCommand's s.tree copies every file of the envoy module from the repository root
//ci:reads tools/models/**/*_test.go TestActualNestedModelCommand's s.tree copies the tools/models tree, the test files of each package beside the runner's among them
//ci:reads go.work* TestActualNestedModelCommand's s.tree copies go.work and go.work.sum from the repository root
//ci:reads .github/ci-tools.yaml TestActualNestedModelCommand's s.tree copies the pinned tool versions (manifest.ToolRows) the fixture model's tools need
//ci:reads .github/scripts/ci-tools.sh TestActualNestedModelCommand's s.tree copies it among the model run's global inputs
//ci:reads .github/actions/install-model-tools/** TestActualNestedModelCommand's s.tree copies the installer the fixture model's tools run (action.yml and install.sh)
//ci:reads tests/models/fixture/** TestActualNestedModelCommand reads the committed fixture model's code, spec and faults through manifest.Load from the repository root

import (
	"encoding/json"
	"fmt"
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

func TestAbsoluteReplacementAliasUsesScratch(t *testing.T) {
	s, m := replacementFixture(t)
	file(t, s.Root, "lib/go.mod", "module example.com/fork\ngo 1.23\n")
	file(t, s.Root, "mod/go.mod", "module example.com/checks\ngo 1.23\nrequire example.com/lib v0.0.0\nreplace example.com/lib => "+filepath.Join(s.Root, "lib")+"\n")
	tree, err := s.tree(t.Context(), m, treeOptions{test: &m.GoTests[0]})
	if err != nil {
		t.Fatal(err)
	}
	row, err := s.goInTree(t.Context(), m, m.GoTests[0], "", tree, manifest.Depth{}, report.Row{Model: m.ID, Stage: "go-tests"}, "^TestLib$", "")
	if err != nil || row.Verdict.Status != verdict.Pass {
		t.Fatalf("control: %+v %v", row, err)
	}
	file(t, s.Root, "lib/lib.go", "package lib\nfunc Value() int { return 2 }\n")
	row, err = s.goInTree(t.Context(), m, m.GoTests[0], "", tree, manifest.Depth{}, report.Row{Model: m.ID, Stage: "go-tests"}, "^TestLib$", "")
	if err != nil || row.Verdict.Status != verdict.Pass {
		t.Fatalf("source change affected scratch snapshot: %+v %v", row, err)
	}
}

func TestRelativeReplacementAliasUsesScratch(t *testing.T) {
	s, m := replacementFixture(t)
	file(t, s.Root, "lib/go.mod", "module example.com/fork\ngo 1.23\n")
	if err := os.Symlink("lib", filepath.Join(s.Root, "linkedlib")); err != nil {
		t.Fatal(err)
	}
	file(t, s.Root, "mod/go.mod", "module example.com/checks\ngo 1.23\nrequire example.com/lib v0.0.0\nreplace example.com/lib => ../linkedlib\n")
	row, err := s.checkGo(t.Context(), m, m.GoTests[0], "", manifest.Depth{}, false)
	if err != nil || row.Verdict.Status != verdict.Pass {
		t.Fatalf("in-repository replacement alias: %+v %v", row, err)
	}
}

// A fault may point a go.mod at another local module, which no input of the
// model names. The copy plan comes from the checkout before the patch, so the
// patched workspace is read while the copy is still open and the modules it
// reaches are copied then; otherwise the run ends in NORESULT instead of
// catching the fault. Those copies leave every file the patch wrote.
func TestFaultReplacesWithAnotherLocalModule(t *testing.T) {
	for _, patched := range []bool{false, true} {
		t.Run(map[bool]string{false: "module as the checkout holds it", true: "module the patch also changes"}[patched], func(t *testing.T) {
			s, m := replacementFixture(t)
			file(t, s.Root, "mod/go.mod", "module example.com/checks\ngo 1.23\nrequire example.com/lib v0.0.0\nreplace example.com/lib => ../lib\n")
			file(t, s.Root, "lib-two/go.mod", "module example.com/lib\ngo 1.23\n")
			value, hunks := 2, ""
			if patched {
				// The fault's own change to lib-two is the one that must stand.
				value = 1
				hunks = "--- a/lib-two/lib.go\n+++ b/lib-two/lib.go\n@@ -1,2 +1,2 @@\n package lib\n-func Value() int { return 1 }\n+func Value() int { return 2 }\n"
			}
			file(t, s.Root, "lib-two/lib.go", fmt.Sprintf("package lib\nfunc Value() int { return %d }\n", value))
			baseline, err := s.checkGo(t.Context(), m, m.GoTests[0], "", manifest.Depth{}, false)
			if err != nil || baseline.Verdict.Status != verdict.Pass {
				t.Fatalf("baseline: %+v %v", baseline, err)
			}
			f := manifest.Fault{Name: "other-module", Patch: "patches/other-module.patch", Violates: "agrees"}
			file(t, s.Root, f.Patch, hunks+"--- a/mod/go.mod\n+++ b/mod/go.mod\n@@ -1,4 +1,4 @@\n module example.com/checks\n go 1.23\n require example.com/lib v0.0.0\n-replace example.com/lib => ../lib\n+replace example.com/lib => ../lib-two\n")
			rows := s.goFault(t.Context(), m, f, m.GoTests[0], "", "", manifest.Depth{}, baseline)
			if len(rows) != 1 || rows[0].Verdict.Status != verdict.Pass {
				t.Fatalf("a fault that replaces with another local module gives %+v, want it caught", rows)
			}
		})
	}
}

// The fill after a fault's patch copies a module the patch names from the
// checkout, but leaves out each path the patch removes, as git apply reads it:
// here the patch points go.mod at lib-two and deletes or renames away
// lib-two/extra.go, which the tree held because the patch names it. Copied
// back, extra.go declares Value twice, the build fails and the fault gives
// NORESULT; left out, lib-two's Value returns 2 and the fault is caught.
func TestFaultFillLeavesOutWhatThePatchRemoves(t *testing.T) {
	const repoint = "--- a/mod/go.mod\n+++ b/mod/go.mod\n@@ -1,4 +1,4 @@\n module example.com/checks\n go 1.23\n require example.com/lib v0.0.0\n-replace example.com/lib => ../lib\n+replace example.com/lib => ../lib-two\n"
	const extra = "package lib\nfunc Value() int { return 3 }\n"
	for _, tc := range []struct{ name, removal string }{
		{"plain delete", "--- a/lib-two/extra.go\n+++ /dev/null\n@@ -1,2 +0,0 @@\n-package lib\n-func Value() int { return 3 }\n"},
		{"git delete", "diff --git a/lib-two/extra.go b/lib-two/extra.go\ndeleted file mode 100644\n--- a/lib-two/extra.go\n+++ /dev/null\n@@ -1,2 +0,0 @@\n-package lib\n-func Value() int { return 3 }\n"},
		{"git rename", "diff --git a/lib-two/extra.go b/lib-two/other.go\nsimilarity index 50%\nrename from lib-two/extra.go\nrename to lib-two/other.go\n--- a/lib-two/extra.go\n+++ b/lib-two/other.go\n@@ -1,2 +1 @@\n package lib\n-func Value() int { return 3 }\n"},
		{"git rename out of the directory", "diff --git a/lib-two/extra.go b/elsewhere/other.go\nsimilarity index 50%\nrename from lib-two/extra.go\nrename to elsewhere/other.go\n--- a/lib-two/extra.go\n+++ b/elsewhere/other.go\n@@ -1,2 +1 @@\n package lib\n-func Value() int { return 3 }\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m := replacementFixture(t)
			file(t, s.Root, "mod/go.mod", "module example.com/checks\ngo 1.23\nrequire example.com/lib v0.0.0\nreplace example.com/lib => ../lib\n")
			file(t, s.Root, "lib-two/go.mod", "module example.com/lib\ngo 1.23\n")
			file(t, s.Root, "lib-two/lib.go", "package lib\nfunc Value() int { return 2 }\n")
			file(t, s.Root, "lib-two/extra.go", extra)
			baseline, err := s.checkGo(t.Context(), m, m.GoTests[0], "", manifest.Depth{}, false)
			if err != nil || baseline.Verdict.Status != verdict.Pass {
				t.Fatalf("baseline: %+v %v", baseline, err)
			}
			f := manifest.Fault{Name: "other-module", Patch: "patches/other-module.patch", Violates: "agrees"}
			file(t, s.Root, f.Patch, tc.removal+repoint)
			rows := s.goFault(t.Context(), m, f, m.GoTests[0], "", "", manifest.Depth{}, baseline)
			if len(rows) != 1 || rows[0].Verdict.Status != verdict.Pass {
				t.Fatalf("a fault that removes a file of the module it names gives %+v, want it caught", rows)
			}
		})
	}
}

// The fill copies a link in a module a fault's patch names as a link, and the
// walk copies what it leads to: lib-two/value.go has an absolute target inside
// the repository, which the kernel and the walk follow and os.Root refuses.
func TestFaultFillCopiesALinkAsTheKernelReadsIt(t *testing.T) {
	s, m := replacementFixture(t)
	file(t, s.Root, "mod/go.mod", "module example.com/checks\ngo 1.23\nrequire example.com/lib v0.0.0\nreplace example.com/lib => ../lib\n")
	file(t, s.Root, "lib-two/go.mod", "module example.com/lib\ngo 1.23\n")
	file(t, s.Root, "shared/value.go", "package lib\nfunc Value() int { return 2 }\n")
	root, err := filepath.EvalSymlinks(s.Root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "shared/value.go"), filepath.Join(s.Root, "lib-two/value.go")); err != nil {
		t.Fatal(err)
	}
	f := manifest.Fault{Name: "other-module", Patch: "patches/other-module.patch", Violates: "agrees"}
	file(t, s.Root, f.Patch, "--- a/mod/go.mod\n+++ b/mod/go.mod\n@@ -1,4 +1,4 @@\n module example.com/checks\n go 1.23\n require example.com/lib v0.0.0\n-replace example.com/lib => ../lib\n+replace example.com/lib => ../lib-two\n")
	tree, err := s.faultTree(t.Context(), m, f, treeOptions{test: &m.GoTests[0]})
	if err != nil {
		t.Fatalf("fault tree of a module holding an absolute link: %v", err)
	}
	defer os.RemoveAll(tree)
	if info, err := os.Lstat(filepath.Join(tree, "lib-two/value.go")); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("lib-two/value.go in the tree: %v %v, want a link", info, err)
	}
	treeRoot, _ := filepath.EvalSymlinks(tree)
	if read, err := filepath.EvalSymlinks(filepath.Join(tree, "lib-two/value.go")); err != nil || read != filepath.Join(treeRoot, "shared/value.go") {
		t.Fatalf("lib-two/value.go in the tree leads to %s (%v), want the tree's shared/value.go", read, err)
	}
	row, err := s.goInTree(t.Context(), m, m.GoTests[0], "", tree, manifest.Depth{}, report.Row{Model: m.ID, Stage: "go-tests"}, "^TestLib$", "")
	if err != nil || row.Verdict.Status != verdict.Fail || !strings.Contains(row.Verdict.Detail+row.Verdict.Trace, "replacement changed") {
		t.Fatalf("the fault's tree builds lib-two through its link: %+v %v, want TestLib to fail on Value 2", row.Verdict, err)
	}
}

// A fault that points go.mod at lib-two and also edits lib-two/go.mod gets that
// pin copied before the patch, since the patch names it. The patched workspace
// reaches lib-two for the first time, so the fill copies the rest of lib-two,
// over no file the patch wrote: the patched go.mod stands, and lib.go arrives.
func TestFaultFillsAModuleWhosePinThePatchAlsoChanges(t *testing.T) {
	s, m := replacementFixture(t)
	file(t, s.Root, "mod/go.mod", "module example.com/checks\ngo 1.23\nrequire example.com/lib v0.0.0\nreplace example.com/lib => ../lib\n")
	file(t, s.Root, "lib-two/go.mod", "module example.com/lib\ngo 1.23\n")
	file(t, s.Root, "lib-two/lib.go", "package lib\nfunc Value() int { return 2 }\n")
	f := manifest.Fault{Name: "other-module", Patch: "patches/other-module.patch", Violates: "agrees"}
	file(t, s.Root, f.Patch, "--- a/lib-two/go.mod\n+++ b/lib-two/go.mod\n@@ -1,2 +1,3 @@\n module example.com/lib\n go 1.23\n+// patched\n"+
		"--- a/mod/go.mod\n+++ b/mod/go.mod\n@@ -1,4 +1,4 @@\n module example.com/checks\n go 1.23\n require example.com/lib v0.0.0\n-replace example.com/lib => ../lib\n+replace example.com/lib => ../lib-two\n")
	tree, err := s.faultTree(t.Context(), m, f, treeOptions{test: &m.GoTests[0]})
	if err != nil {
		t.Fatalf("fault tree: %v", err)
	}
	defer os.RemoveAll(tree)
	if data, err := os.ReadFile(filepath.Join(tree, "lib-two/go.mod")); err != nil || !strings.Contains(string(data), "// patched") {
		t.Fatalf("lib-two/go.mod in the tree is %q (%v), want the patched pin", data, err)
	}
	row, err := s.goInTree(t.Context(), m, m.GoTests[0], "", tree, manifest.Depth{}, report.Row{Model: m.ID, Stage: "go-tests"}, "^TestLib$", "")
	if err != nil || row.Verdict.Status != verdict.Fail || !strings.Contains(row.Verdict.Detail+row.Verdict.Trace, "replacement changed") {
		t.Fatalf("the fault's tree builds lib-two: %+v %v, want TestLib to fail on Value 2", row.Verdict, err)
	}
}

// A fault that adds a use line to go.work and edits a file of the module it
// names gets that file copied before the patch, but not the module's go.mod.
// The patched workspace reads each used module's pin before it follows any
// replacement, so the new member is filled before that read, and its pin is
// read by its exact path: under another module, a read from the directory
// would find the enclosing module's go.mod instead. The member stands over
// mod's replacement of example.com/lib, so the fault is caught.
func TestFaultFillsAModuleItsPatchAddsAsAMember(t *testing.T) {
	for _, dir := range []string{"lib-two", "mod/lib-two"} {
		t.Run(dir, func(t *testing.T) {
			s, m := replacementFixture(t)
			file(t, s.Root, "mod/go.mod", "module example.com/checks\ngo 1.23\nrequire example.com/lib v0.0.0\nreplace example.com/lib => ../lib\n")
			file(t, s.Root, dir+"/go.mod", "module example.com/lib\ngo 1.23\n")
			file(t, s.Root, dir+"/lib.go", "package lib\nfunc Value() int { return 1 }\n")
			baseline, err := s.checkGo(t.Context(), m, m.GoTests[0], "", manifest.Depth{}, false)
			if err != nil || baseline.Verdict.Status != verdict.Pass {
				t.Fatalf("baseline: %+v %v", baseline, err)
			}
			f := manifest.Fault{Name: "new-member", Patch: "patches/new-member.patch", Violates: "agrees"}
			file(t, s.Root, f.Patch, "--- a/go.work\n+++ b/go.work\n@@ -1,2 +1,3 @@\n go 1.27.3\n use ./mod\n+use ./"+dir+"\n"+
				"--- a/"+dir+"/lib.go\n+++ b/"+dir+"/lib.go\n@@ -1,2 +1,2 @@\n package lib\n-func Value() int { return 1 }\n+func Value() int { return 2 }\n")
			rows := s.goFault(t.Context(), m, f, m.GoTests[0], "", "", manifest.Depth{}, baseline)
			if len(rows) != 1 || rows[0].Verdict.Status != verdict.Pass {
				t.Fatalf("a fault that adds %s as a member gives %+v, want it caught", dir, rows)
			}
		})
	}
}

// The tree's go.work takes its go line after the patch, from the members: a
// patch that raises the test module's go line raises the workspace's, as Go
// requires of a member.
func TestPatchedWorkspaceVersion(t *testing.T) {
	s, m := replacementFixture(t)
	file(t, s.Root, "go.work", "go 1.23\n")
	f := manifest.Fault{Name: "raise-go", Patch: "patches/raise-go.patch"}
	file(t, s.Root, f.Patch, "--- a/mod/go.mod\n+++ b/mod/go.mod\n@@ -1,4 +1,4 @@\n module example.com/checks\n \n-go 1.22\n+go 1.24\n require example.com/lib v0.0.0\n")
	tree, err := s.faultTree(t.Context(), m, f, treeOptions{test: &m.GoTests[0]})
	if err != nil {
		t.Fatal(err)
	}
	work, err := os.ReadFile(filepath.Join(tree, "go.work"))
	if err != nil {
		t.Fatal(err)
	}
	row, err := s.goInTree(t.Context(), m, m.GoTests[0], "", tree, manifest.Depth{}, report.Row{Model: m.ID, Stage: "go-tests"}, "^TestLib$", "")
	if err != nil || row.Verdict.Status != verdict.Pass || !strings.Contains(string(work), "go 1.24") {
		t.Fatalf("patched version workspace %q: %+v %v", work, row, err)
	}
}

func TestActualNestedModelCommand(t *testing.T) {
	s, m := replacementFixture(t)
	source, err := filepath.Abs("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	// Use the actual branch command and its committed manifest, not a program standing in for it.
	s.Root = source
	catalog, err := manifest.Load(t.Context(), source)
	if err != nil {
		t.Fatalf("source catalog control: %v", err)
	}
	if catalog.Len() < 2 {
		t.Fatal("nested command control needs a multi-model manifest")
	}
	models := catalog.Models()
	// The nested command below selects this model by id, so the tree is its own.
	i := slices.IndexFunc(models, func(model manifest.Model) bool { return model.ID == "fixture" })
	if i < 0 {
		t.Fatalf("the committed manifest has no model fixture: %v", models)
	}
	m = models[i]
	s.Packages = (&selection.Packages{Root: source, Run: checker.Capture}).List
	tree, err := s.tree(t.Context(), m, treeOptions{test: &m.GoTests[0]})
	if err != nil {
		t.Fatal(err)
	}
	env := checker.Environment()
	env["GOWORK"] = filepath.Join(tree, "go.work")
	out := checker.Capture(t.Context(), checker.Command{Args: []string{"go", "run", "./models/cmd/models", "select", "--model", "fixture", "--depth", "ci"}, Dir: filepath.Join(tree, "tools"), Env: env, SplitStderr: true})
	if out.Incomplete() || out.Code != 0 {
		t.Fatalf("actual nested command: %+v", out)
	}
	var selected []selection.Leg
	if err := json.Unmarshal([]byte(out.Text), &selected); err != nil || len(selected) != 1 || selected[0].ID != "fixture" {
		t.Fatalf("nested selection result: %s (%v)", out.Text, err)
	}
}

func TestFaultRelocatesReplacementAliases(t *testing.T) {
	for _, relative := range []bool{false, true} {
		t.Run(map[bool]string{false: "absolute", true: "symlink"}[relative], func(t *testing.T) {
			s, m := replacementFixture(t)
			file(t, s.Root, "lib/go.mod", "module example.com/fork\ngo 1.23\n")
			target := filepath.Join(s.Root, "lib")
			if relative {
				if err := os.Symlink("lib", filepath.Join(s.Root, "linkedlib")); err != nil {
					t.Fatal(err)
				}
				target = "../linkedlib"
			}
			file(t, s.Root, "mod/go.mod", "module example.com/checks\ngo 1.23\nrequire example.com/lib v0.0.0\nreplace example.com/lib => "+target+"\n")
			baseline, err := s.checkGo(t.Context(), m, m.GoTests[0], "", manifest.Depth{}, false)
			if err != nil || baseline.Verdict.Status != verdict.Pass {
				t.Fatalf("baseline: %+v %v", baseline, err)
			}
			f := manifest.Fault{Name: "replace-alias", Patch: "patches/replace-alias.patch", Violates: "agrees"}
			file(t, s.Root, f.Patch, "--- a/lib/lib.go\n+++ b/lib/lib.go\n@@ -1,2 +1,2 @@\n package lib\n-func Value() int { return 1 }\n+func Value() int { return 2 }\n")
			rows := s.goFault(t.Context(), m, f, m.GoTests[0], "", "", manifest.Depth{}, baseline)
			if len(rows) != 1 || rows[0].Verdict.Status != verdict.Pass {
				t.Fatalf("fault in replacement not caught: %+v", rows)
			}
		})
	}
}

// A fault may retarget only a relative link. The refusal comes before the copy
// and names the link, instead of a NORESULT from inside the copy.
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
	baseline, err := s.checkGo(t.Context(), m, m.GoTests[0], "", manifest.Depth{}, false)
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
