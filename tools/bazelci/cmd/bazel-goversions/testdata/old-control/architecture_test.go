package main

import (
	"bytes"
	"strings"
	"testing"
)

// Run beside the old main.go and architecture_fixture_test.go, not as a production test.
// It must fail: the old comparator lists linux/amd64 twice and reports agreement.
func TestArchitectureOnlyDependencyControl(t *testing.T) {
	root := architectureFixture(t)
	t.Setenv("GOARCH", "amd64")
	t.Setenv("GOWORK", "off")
	r := recipe{
		Name: "architecture-only", Dir: "packages/envoy", Work: workOff, Cgo: "0",
		GOOS: []string{"linux", "linux"}, Packages: []string{"./cmd/listener"},
	}
	var out, errs bytes.Buffer
	scratch := t.TempDir()
	code := runWith(nil, &out, &errs, []recipe{r}, sources{
		goList:   func(r recipe, goos string) (string, error) { return goList(root, scratch, r, goos) },
		showRepo: func([]string) (string, error) { return architectureBazel(), nil },
	})
	t.Logf("stdout:\n%sstderr:\n%sexit %d", out.String(), errs.String(), code)
	if code != 1 || !strings.Contains(out.String(), architectureModule+"@v1.0.0") {
		t.Fatalf("architecture-only dependency drift was missed: exit %d, stdout %q", code, out.String())
	}
}
