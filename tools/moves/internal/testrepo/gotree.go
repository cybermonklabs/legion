package testrepo

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func CheckoutTree(t testing.TB, dir, tree string) string {
	t.Helper()
	out := t.TempDir()
	index := filepath.Join(t.TempDir(), "index")
	for _, args := range [][]string{{"read-tree", tree}, {"checkout-index", "-a", "--prefix=" + out + "/"}} {
		cmd := Command(dir, "git", args...)
		cmd.Env = append(cmd.Env, "GIT_INDEX_FILE="+index)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, output)
		}
	}
	return out
}

func GoBuildVet(t testing.TB, dir string) {
	t.Helper()
	for _, verb := range []string{"build", "vet"} {
		start := time.Now()
		cmd := exec.Command("go", verb, "-x", "./...")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off", "GOFLAGS=-mod=mod", "GOWORK=off")
		var output bytes.Buffer
		cmd.Stdout = &output
		cmd.Stderr = &output
		err := cmd.Run()
		t.Logf("INSTR go %s ./... took %s: %d compile, %d vet lines, GOCACHE=%s CGO_ENABLED=%s GOFLAGS=%s", verb, time.Since(start), strings.Count(output.String(), "/compile "), strings.Count(output.String(), "/vet "), os.Getenv("GOCACHE"), os.Getenv("CGO_ENABLED"), os.Getenv("GOFLAGS"))
		if err != nil {
			t.Fatalf("go %s ./...: %v\n%s", verb, err, output.String())
		}
	}
}

func Contains(t testing.TB, name, content string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(content, want) {
			t.Fatalf("%s has no %q:\n%s", name, want, content)
		}
	}
}

func SameLines(t testing.TB, file, got, want string) {
	t.Helper()
	gotLines, wantLines := strings.Split(got, "\n"), strings.Split(want, "\n")
	differs := false
	for i := range max(len(gotLines), len(wantLines)) {
		var g, w string
		if i < len(gotLines) {
			g = gotLines[i]
		}
		if i < len(wantLines) {
			w = wantLines[i]
		}
		if g != w {
			t.Errorf("line %d of %s is %q, want %q", i+1, file, g, w)
			differs = true
		}
	}
	if differs {
		t.Fatalf("%s reads\n%s", file, got)
	}
}
