package capabilitycensus

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestDebugWritesPaths(t *testing.T) {
	gomod, err := exec.Command("go", "env", "GOMOD").Output()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Dir(strings.TrimSpace(string(gomod)))
	dir := t.TempDir()
	build := exec.Command("go", "build", "-o", filepath.Join(dir, "cr"), "./cmd/code-rules")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	debug := filepath.Join(dir, "debug.txt")
	vet := exec.Command("go", "vet", "-vettool="+filepath.Join(dir, "cr"), "./internal/dispatch/api/")
	vet.Dir = root
	vet.Env = append(os.Environ(), "CAPABILITY_CENSUS_WRITES_DEBUG="+debug,
		"CAPABILITY_CENSUS_WRITES_DEBUG_PATHS=oidc.discoverCodeFlow,oidc.newKeys,oidc.NewLazyVerifier,store.Pool.queryAtCut,store.endRead,identity.Membership.refresh,oidc.Keys.now,oidc.LazyVerifier.Verify,oidc.CodeFlow.SpaceFailuresOn")
	out, _ := vet.CombinedOutput()
	for line := range strings.SplitSeq(string(out), "\n") {
		if strings.Contains(line, "capabilitycensus:") {
			t.Log("CENSUS " + line)
		}
	}
	text, _ := os.ReadFile(debug)
	for line := range strings.SplitSeq(string(text), "\n") {
		t.Log(line)
	}
	t.Error("debug output above")
}
