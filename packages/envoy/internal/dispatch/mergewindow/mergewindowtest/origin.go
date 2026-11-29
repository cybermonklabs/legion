// Package mergewindowtest holds the merge window's real-git fixtures.
package mergewindowtest

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Origin is the script's commit graph, served with partial-clone support.
type Origin struct {
	root string
	shas map[string]string
}

// NewOrigin builds the fixture shared with the script-verdict generator. testdata/origin.sh
// clears every GIT_ variable it inherits and gives each git it runs no global or system
// configuration, so the caller's git settings reach none of it.
func NewOrigin(t testing.TB) *Origin {
	t.Helper()
	root := t.TempDir()
	_, source, _, _ := runtime.Caller(0)
	cmd := exec.Command("bash", filepath.Join(filepath.Dir(source), "..", "testdata", "origin.sh"), root)
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build conflict origin: %v\n%s", err, out)
	}
	o := &Origin{root: root, shas: make(map[string]string)}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && len(fields[1]) == 40 {
			o.shas[fields[0]] = fields[1]
		}
	}
	if len(o.shas) != 33 {
		t.Fatalf("origin returned %d named commits, want 33: %s", len(o.shas), out)
	}
	return o
}

// SHA is the commit testdata/origin.sh named name; it panics on a name the fixture lacks.
func (o *Origin) SHA(name string) string {
	sha, ok := o.shas[name]
	if !ok {
		panic("unknown origin commit: " + name)
	}
	return sha
}

// URL is the origin server root: repo o/r is URL()+"/o/r.git".
func (o *Origin) URL() string { return "file://" + filepath.Join(o.root, "server") }
