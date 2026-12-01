package testrepo

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// CheckoutTree writes every file of tree, read through git in dir, into a new temporary directory
// through an index of its own, and returns the directory: a tree the carry computed, checked out
// for a build without touching any checkout's index or work tree.
func CheckoutTree(t testing.TB, dir, tree string) string {
	t.Helper()
	out := t.TempDir()
	index := filepath.Join(t.TempDir(), "index")
	for _, args := range [][]string{{"read-tree", tree}, {"checkout-index", "-a", "--prefix=" + out + "/"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_INDEX_FILE="+index)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, output)
		}
	}
	return out
}

// GoCheck runs go build and then go vet over pkgs (./... for none) in the module at dir, with the
// local toolchain and no network, as legion-carry's own runs are pinned, and returns the first
// failure's output with its error. A test of a tree that must not build reads the error.
func GoCheck(dir string, pkgs ...string) (string, error) {
	if len(pkgs) == 0 {
		pkgs = []string{"./..."}
	}
	for _, verb := range []string{"build", "vet"} {
		cmd := exec.Command("go", append([]string{verb}, pkgs...)...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off", "GOFLAGS=-mod=mod", "GOWORK=off")
		var output bytes.Buffer
		cmd.Stdout = &output
		cmd.Stderr = &output
		if err := cmd.Run(); err != nil {
			return "go " + verb + " " + strings.Join(pkgs, " ") + ":\n" + output.String(), err
		}
	}
	return "", nil
}

// GoBuildVet fails the test where go build or go vet of pkgs (./... for none) fails in the module
// at dir, naming the command and its output.
func GoBuildVet(t testing.TB, dir string, pkgs ...string) {
	t.Helper()
	if output, err := GoCheck(dir, pkgs...); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
}
