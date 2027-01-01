package dsntext

import (
	"errors"
	"os/exec"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

// dsntext imports only Go's standard library, so a program that reads a DSN through it, such as the
// legion command, links no Postgres driver, pgx's pgconn among them. A listing that names no
// package, this one included, has read nothing and fails as UNKNOWN.
func TestDsntextImportsOnlyTheStandardLibrary(t *testing.T) {
	t.Parallel()
	const self = "github.com/sjawhar/envoy/pgdsn/dsntext"
	list := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}} {{.Standard}}", ".")
	list.Dir = testcheckout.Dir(t)
	out, err := list.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			t.Fatalf("go list -deps: %v: %s", err, exit.Stderr)
		}
		t.Fatalf("go list -deps: %v", err)
	}
	listed, found := 0, false
	for line := range strings.Lines(string(out)) {
		path, standard, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			t.Fatalf("go list printed %q, want an import path and whether it is standard", line)
		}
		listed++
		switch {
		case path == self:
			found = true
		case standard != "true":
			t.Errorf("dsntext reaches %s, which is not of Go's standard library, so each program that reads a DSN through dsntext links it", path)
		}
	}
	if listed == 0 || !found {
		t.Fatalf("UNKNOWN: go list -deps in %s listed %d packages, and %s among them: %t", list.Dir, listed, self, found)
	}
}
