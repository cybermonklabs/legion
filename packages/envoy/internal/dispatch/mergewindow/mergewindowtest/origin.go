// Package mergewindowtest holds the merge window's real-git fixtures.
package mergewindowtest

import (
	"os"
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

// NewOrigin builds the fixture shared with the script-verdict generator.
func NewOrigin(t testing.TB) *Origin {
	t.Helper()
	root := t.TempDir()
	_, source, _, _ := runtime.Caller(0)
	cmd := exec.Command("bash", filepath.Join(filepath.Dir(source), "..", "testdata", "origin.sh"), root)
	cmd.Env = GitEnvironment()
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
	if len(o.shas) != 43 {
		t.Fatalf("origin returned %d named commits, want 43: %s", len(o.shas), out)
	}
	return o
}

func (o *Origin) SHA(name string) string {
	sha, ok := o.shas[name]
	if !ok {
		panic("unknown origin commit: " + name)
	}
	return sha
}

// URL is the origin server root: repo o/r is URL()+"/o/r.git".
func (o *Origin) URL() string { return "file://" + filepath.Join(o.root, "server") }

// GitEnvironment leaves a fixture independent of the caller's git configuration.
func GitEnvironment() []string {
	env := make([]string, 0, len(os.Environ())+5)
	for _, v := range os.Environ() {
		if !strings.HasPrefix(v, "GIT_") {
			env = append(env, v)
		}
	}
	return append(env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=protocol.file.allow", "GIT_CONFIG_VALUE_0=always")
}
