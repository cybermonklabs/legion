package manifest

import (
	"slices"
	"testing"
)

// FaultWorkspace reads the workspace a fault's patch makes as the runner's
// fault tree does: a module the patch's replacement names is reached, and a
// go.mod the patch renames away is not filled back from the checkout, so the
// walk finds it missing there, as in the runner's tree.
func TestFaultWorkspaceReadsThePatchedWorkspace(t *testing.T) {
	const repoint = "--- a/app/go.mod\n+++ b/app/go.mod\n@@ -1,4 +1,4 @@\n module example.com/app\n go 1.23\n require example.com/lib v0.0.0\n-replace example.com/lib => ../lib\n+replace example.com/lib => ../lib-two\n"
	const rename = "diff --git a/lib-two/go.mod b/lib-two/go.old\nsimilarity index 50%\nrename from lib-two/go.mod\nrename to lib-two/go.old\n--- a/lib-two/go.mod\n+++ b/lib-two/go.old\n@@ -1,2 +1 @@\n module example.com/lib\n-go 1.23\n"
	for _, tc := range []struct {
		name, patch      string
		reached, missing []string
	}{
		{"a replacement the patch repoints", repoint, []string{"app", "lib-two"}, nil},
		{"and the target's go.mod it renames away", rename + repoint, []string{"app"}, []string{"lib-two/go.mod"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			put(t, root, "go.work", "go 1.23\n\nuse ./app\n")
			put(t, root, "app/go.mod", "module example.com/app\ngo 1.23\nrequire example.com/lib v0.0.0\nreplace example.com/lib => ../lib\n")
			put(t, root, "app/app.go", "package app\n")
			for _, dir := range []string{"lib", "lib-two"} {
				put(t, root, dir+"/go.mod", "module example.com/lib\ngo 1.23\n")
				put(t, root, dir+"/lib.go", "package lib\n")
			}
			put(t, root, "patches/fault.patch", tc.patch)
			w, err := Workspace(t.Context(), root, "app")
			if err != nil {
				t.Fatal(err)
			}
			patched, err := w.FaultWorkspace(t.Context(), "patches/fault.patch")
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(patched.Directories, tc.reached) || !slices.Equal(patched.Missing, tc.missing) {
				t.Errorf("the patched workspace reaches %v, missing %v; want %v, missing %v", patched.Directories, patched.Missing, tc.reached, tc.missing)
			}
			if !slices.Equal(w.Directories, []string{"app", "lib"}) {
				t.Errorf("the unpatched workspace reaches %v after the patched one is read, want [app lib]", w.Directories)
			}
		})
	}
}
