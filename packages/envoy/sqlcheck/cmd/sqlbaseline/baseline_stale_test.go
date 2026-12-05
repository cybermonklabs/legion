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
	const lintPackages = envoyPath + "internal/dispatch/tables/" + tables.LintPackagesFile
	const location = "api.txt: place func Handle"
	const remedy = "go run ./sqlcheck/cmd/sqlbaseline -baseline"
	for _, tc := range []struct {
		name             string
		statement        string
		count            int
		rule             string
		writes           string
		dropLintPackages bool
		want             []string
		forbid           string
		wantLowered      string
	}{
		{name: "count exceeds the holder's sites", statement: `_ = "select 1"`, count: 2,
			want: []string{location, "baseline count 2, head count 1", remedy, "run the same command again"}},
		{name: "the holder and package have no sites", count: 1,
			want: []string{location, "baseline count 1, head count 0", remedy}},
		{name: "a table the holder no longer writes", statement: `_ = "insert into agent_tokens (id) values (1)"`, count: 1, writes: "agent_tokens,comments",
			want:        []string{location, "holder no longer writes: comments", remedy},
			wantLowered: "place func Handle sites=1 writes=agent_tokens\n"},
		{name: "an owner with sites no longer writes its listed table", statement: `_ = "insert into agent_tokens (id) values (1)"`, count: 1, rule: "owner", writes: "comments",
			want: []string{"api.txt: owner func Handle", "baseline lists tables the holder no longer writes: comments", remedy}, forbid: "no matching sites"},
		{name: "exact baseline", statement: `_ = "select 1"`, count: 1},
		{name: "the head removed the lint package list", statement: `_ = "select 1"`, count: 1, dropLintPackages: true,
			want: []string{lintPackages, "missing at the head"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := t.TempDir()
			put(t, r, envoyPath+"go.mod", "module example.com/sqlbaseline-fixture\n\ngo 1.27.3\n")
			put(t, r, ".dispatch/architecture/dispatch-server.md", "---\ntitle: Dispatch\n---\nThe server.\n")
			put(t, r, ".dispatch/architecture/dispatch-api.md", "---\nparent: dispatch-server\npaths: [packages/envoy/api]\n---\nThe API.\n")
			put(t, r, lintPackages, "./api/...\n")
			put(t, r, registryPath, "package sqlcheck\nconst placeRule = \"place\"\nconst ownerRule = \"owner\"\n")
			put(t, r, envoyPath+"api/api.go", "package api\nfunc Handle() { "+tc.statement+" }\n")
			rule := tc.rule
			if rule == "" {
				rule = "place"
			}
			line := fmt.Sprintf("%s func Handle sites=%d writes=%s\n", rule, tc.count, tc.writes)
			put(t, r, file, line)
			gitTest(t, r, "init", "--quiet", "--template=")
			gitTest(t, r, "add", ".")
			base := gitTest(t, r, "commit-tree", gitTest(t, r, "write-tree"), "-m", "base")
			if tc.dropLintPackages {
				if err := os.Remove(filepath.Join(r, lintPackages)); err != nil {
					t.Fatal(err)
				}
			}

			var out bytes.Buffer
			err := run(t.Context(), []string{"-check", "-root", r, "-base", base}, &out, &out)
			if len(tc.want) == 0 {
				if err != nil {
					t.Fatalf("-check: %v; output: %s", err, &out)
				}
			} else {
				for _, want := range tc.want {
					if err == nil || !strings.Contains(err.Error(), want) {
						t.Errorf("-check: got %v, want %q; output: %s", err, want, &out)
					}
				}
			}
			if tc.forbid != "" && err != nil && strings.Contains(err.Error(), tc.forbid) {
				t.Errorf("-check: got %v, do not want %q", err, tc.forbid)
			}
			data, err := os.ReadFile(filepath.Join(r, file))
			if err != nil || string(data) != line {
				t.Fatalf("-check changed the baseline: got %q, %v; want %q", data, err, line)
			}
			if tc.wantLowered != "" {
				out.Reset()
				if err := run(t.Context(), []string{"-baseline", "-root", r}, &out, &out); err != nil {
					t.Fatalf("-baseline: %v; output: %s", err, &out)
				}
				data, err := os.ReadFile(filepath.Join(r, file))
				if err != nil || string(data) != tc.wantLowered {
					t.Fatalf("-baseline wrote %q, %v; want %q", data, err, tc.wantLowered)
				}
			}
		})
	}
}
