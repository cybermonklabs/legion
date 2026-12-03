package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

func TestTheBaselineStepRefusesAStaleLine(t *testing.T) {
	const file = tables.BaselineDir + "/api.txt"
	for _, tc := range []struct {
		name      string
		statement string
		count     int
		want      string
	}{
		{name: "count exceeds the holder's sites", statement: `_ = "select 1"`, count: 2, want: "baseline count 2, head count 1"},
		{name: "the holder and package have no sites", count: 1, want: "baseline count 1, head count 0"},
		{name: "exact baseline", statement: `_ = "select 1"`, count: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := t.TempDir()
			put(t, r, envoyPath+"go.mod", "module example.com/sqlbaseline-fixture\n\ngo 1.27.3\n")
			put(t, r, ".dispatch/architecture/dispatch-server.md", "---\ntitle: Dispatch\n---\nThe server.\n")
			put(t, r, ".dispatch/architecture/dispatch-api.md", "---\nparent: dispatch-server\npaths: [packages/envoy/api]\n---\nThe API.\n")
			put(t, r, "packages/envoy/internal/dispatch/tables/"+tables.LintPackagesFile, "./api/...\n")
			put(t, r, registryPath, "package sqlcheck\nconst placeRule = \"place\"\n")
			put(t, r, envoyPath+"api/api.go", "package api\nfunc Handle() { "+tc.statement+" }\n")
			line := fmt.Sprintf("place func Handle sites=%d writes=\n", tc.count)
			put(t, r, file, line)
			gitTest(t, r, "init", "--quiet", "--template=")
			gitTest(t, r, "add", ".")
			base := gitTest(t, r, "commit-tree", gitTest(t, r, "write-tree"), "-m", "base")

			var out bytes.Buffer
			err := run(t.Context(), []string{"-check", "-root", r, "-base", base}, &out, &out)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("-check: %v; output: %s", err, &out)
				}
			} else {
				for _, want := range []string{"api.txt: place func Handle", tc.want, "sqlbaseline -baseline"} {
					if err == nil || !strings.Contains(err.Error(), want) {
						t.Errorf("-check: got %v, want %q; output: %s", err, want, &out)
					}
				}
			}
			data, err := os.ReadFile(filepath.Join(r, file))
			if err != nil || string(data) != line {
				t.Fatalf("-check changed the baseline: got %q, %v; want %q", data, err, line)
			}
		})
	}
}
