package listenerwire_test

import (
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/envoy/testgo"
)

// listenerwire imports the standard library, httpoutage, the outage rule Outage reads, and
// listenerwire/native, the native delivery contracts whose types the catch-up bodies hold; each of
// the two imports the standard library alone, so a client links no package of the server by
// reading its bodies. The listing is transitive, so a non-standard import either of them gains
// fails here too. A listing that names no package, this one included, has read nothing and fails
// as UNKNOWN.
func TestListenerwireImportsOnlyTheStandardLibraryHttpoutageAndNative(t *testing.T) {
	const self = "github.com/sjawhar/envoy/listenerwire"
	allowed := []string{"github.com/sjawhar/envoy/httpoutage", "github.com/sjawhar/envoy/listenerwire/native"}
	list := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}} {{.Standard}}", ".")
	list.Dir = testcheckout.Dir(t)
	out, err := testgo.Output(list)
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
		case slices.Contains(allowed, path):
		case standard != "true":
			t.Errorf("listenerwire imports %s, which is neither the standard library nor one of %v", path, allowed)
		}
	}
	if listed == 0 || !found {
		t.Fatalf("UNKNOWN: go list -deps listed %d packages and %s among them: %t", listed, self, found)
	}
}
