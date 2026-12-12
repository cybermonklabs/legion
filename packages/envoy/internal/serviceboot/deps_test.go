package serviceboot_test

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

// serviceboot imports the standard library alone, so a program takes its shutdown rules without
// linking another Envoy package. A listing that names no package, this one included, has read
// nothing and fails as UNKNOWN.
func TestServicebootImportsOnlyTheStandardLibrary(t *testing.T) {
	t.Parallel()
	const self = "github.com/sjawhar/envoy/internal/serviceboot"
	list := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}} {{.Standard}}", ".")
	list.Dir = testcheckout.Dir(t)
	out, err := list.Output()
	if err != nil {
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
			t.Errorf("serviceboot imports %s, which is not in the standard library", path)
		}
	}
	if listed == 0 || !found {
		t.Fatalf("UNKNOWN: go list -deps listed %d packages and %s among them: %t", listed, self, found)
	}
}
