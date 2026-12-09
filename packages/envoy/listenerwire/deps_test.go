package listenerwire_test

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

// listenerwire imports the standard library and httpoutage, the outage rule Outage reads, which
// imports the standard library alone, so a client links no package of the server by reading its
// bodies; and neither imports net/http or a package under it, so a client links no HTTP transport
// or server either. A listing that names no package, this one included, has read nothing and
// fails as UNKNOWN.
func TestListenerwireImportsNoNetHTTPAndOnlyTheStandardLibraryAndHttpoutage(t *testing.T) {
	const self = "github.com/sjawhar/envoy/listenerwire"
	const rule = "github.com/sjawhar/envoy/httpoutage"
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
		case path == "net/http" || strings.HasPrefix(path, "net/http/"):
			t.Errorf("listenerwire imports %s: a wire package imports no net/http", path)
		case path == rule:
		case standard != "true":
			t.Errorf("listenerwire imports %s, which is neither the standard library nor %s", path, rule)
		}
	}
	if listed == 0 || !found {
		t.Fatalf("UNKNOWN: go list -deps listed %d packages and %s among them: %t", listed, self, found)
	}
}
