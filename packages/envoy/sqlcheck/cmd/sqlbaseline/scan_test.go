package main

import (
	"bytes"
	"path"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

// A move can leave a committed pattern of lint-packages.txt whose root is absent, and the next
// write drops it; until then go list gives that pattern an error package. So a scan of the whole
// list loads only the patterns that cover a package, as the lint step's
// go run ./cmd/dispatch-modules patterns prints them.
func TestScanPackagesSkipsAnAbsentRoot(t *testing.T) {
	root := t.TempDir()
	put(t, root, "packages/envoy/go.mod", "module example.com/sqlbaseline-fixture\n\ngo 1.27.3\n")
	put(t, root, ".dispatch/architecture/dispatch-server.md", "---\ntitle: Dispatch\n---\nThe server.\n")
	put(t, root, ".dispatch/architecture/dispatch-api.md", "---\nparent: dispatch-server\npaths: [packages/envoy/internal/dispatch/api]\n---\nThe API.\n")
	put(t, root, "packages/envoy/internal/dispatch/api/api.go", "package api\n\nfunc Find() { _ = \"select 1\" }\n")
	list := []string{"./internal/dispatch/api/...", "./internal/dispatch/zzgone/..."}
	put(t, root, path.Join(path.Dir(tables.BaselineDir), tables.LintPackagesFile), strings.Join(list, "\n")+"\n")

	var out bytes.Buffer
	if err := run(t.Context(), []string{"-root", root, "-list"}, &out, &out); err != nil || !strings.Contains(out.String(), `func Find "select 1"`) {
		t.Errorf("-list over the list: %v\n%s\nwant the statement of the real package, and no failure for ./internal/dispatch/zzgone/..., whose root is absent", err, &out)
	}

	// The same list read whole, as the scan read it before it took the covering patterns.
	out.Reset()
	if err := run(t.Context(), append([]string{"-root", root, "-list"}, list...), &out, &out); err == nil || !strings.Contains(err.Error(), "zzgone") {
		t.Errorf("-list over the list's every pattern: %v\n%s\nwant a failure naming ./internal/dispatch/zzgone/...", err, &out)
	}
}
