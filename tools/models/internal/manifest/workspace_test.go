package manifest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkspaceBoundaryAndClosureControls(t *testing.T) {
	root := t.TempDir()
	put := func(path, text string) {
		t.Helper()
		p := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	put("app/go.mod", "module example.com/app\ngo 1.22\nreplace example.com/lib => ../lib\n")
	put("lib/go.mod", "module example.com/lib\ngo 1.24\nreplace example.com/dep => ../dep\n")
	put("dep/go.mod", "module example.com/dep\ngo 1.23\nreplace example.com/app => ../app\n")
	put("go.work", "go 1.23\n")
	w, err := Workspace(t.Context(), root, "app")
	if err != nil || len(w.Directories) != 3 || w.Go != "1.24" {
		t.Fatalf("closure/version control: %+v %v", w, err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	for _, replacement := range []string{"../../outside", outside, "../escape"} {
		put("app/go.mod", "module example.com/app\ngo 1.22\nreplace example.com/lib => "+replacement+"\n")
		_, err := Workspace(t.Context(), root, "app")
		if err == nil || !strings.Contains(err.Error(), "outside the repository") {
			t.Errorf("boundary %s not refused: %v", replacement, err)
		}
	}
}
