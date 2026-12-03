package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

// The baseline stays exact (dispatch://INFRA-7373 R1, Verification v10's
// "Stale allowances"). A line keys its holder's sites and the tables they
// write. A line that still names a table its holder no longer writes lets that
// holder write the table again with no new line, so the step refuses it as it
// refuses a count above the holder's sites.
func TestTheBaselineStepRefusesALineThatNamesATableItsHolderNoLongerWrites(t *testing.T) {
	const file = tables.BaselineDir + "/api.txt"
	const lintPackages = envoyPath + "internal/dispatch/tables/" + tables.LintPackagesFile
	const remedy = "go run ./sqlcheck/cmd/sqlbaseline -baseline"
	for _, tc := range []struct {
		name, lines string
		want        []string
	}{
		{name: "exact writes",
			lines: "owner func Handle sites=1 writes=agent_tokens\nplace func Handle sites=1 writes=agent_tokens\n"},
		{name: "a write the holder no longer makes",
			lines: "owner func Handle sites=1 writes=agent_tokens,comments\nplace func Handle sites=1 writes=agent_tokens\n",
			want:  []string{"api.txt: owner func Handle", remedy}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := t.TempDir()
			put(t, r, envoyPath+"go.mod", "module example.com/sqlbaseline-fixture\n\ngo 1.27.3\n")
			put(t, r, ".dispatch/architecture/dispatch-server.md", "---\ntitle: Dispatch\n---\nThe server.\n")
			put(t, r, ".dispatch/architecture/dispatch-api.md", "---\nparent: dispatch-server\npaths: [packages/envoy/api]\n---\nThe API.\n")
			put(t, r, lintPackages, "./api/...\n")
			put(t, r, registryPath, "package sqlcheck\nconst placeRule = \"place\"\nconst ownerRule = \"owner\"\n")
			put(t, r, envoyPath+"api/api.go", "package api\nfunc Handle() { _ = \"insert into agent_tokens (id) values (1)\" }\n")
			put(t, r, file, tc.lines)
			gitTest(t, r, "init", "--quiet", "--template=")
			gitTest(t, r, "add", ".")
			base := gitTest(t, r, "commit-tree", gitTest(t, r, "write-tree"), "-m", "base")

			var out bytes.Buffer
			err := run(t.Context(), []string{"-check", "-root", r, "-base", base}, &out, &out)
			if len(tc.want) == 0 {
				if err != nil {
					t.Fatalf("-check: %v; output: %s", err, &out)
				}
				return
			}
			for _, want := range tc.want {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("-check: got %v, want %q; output: %s", err, want, &out)
				}
			}
		})
	}
}
