package main

import (
	"bytes"
	"strings"
	"testing"
)

// golangci-lint drops every issue on a line under a //nolint directive and in a
// file with a generated-code header, so a new one of either lets a new SQL site
// or pgx import pass the blocking step with no baseline line. R1 of
// dispatch://INFRA-7373 lets a site of today pass only while the baseline lists
// it, and the baseline step is the step that holds the baseline to the base's.
func TestTheBaselineStepRefusesANewLintEscape(t *testing.T) {
	const handler = "packages/envoy/internal/dispatch/api/handler.go"
	const plain = "package api\n\nfunc Handle() string {\n\treturn \"delete from entries\"\n}\n"
	silenced := func(directive string) string {
		return strings.Replace(plain, `"delete from entries"`, `"delete from entries" `+directive, 1)
	}
	const pgx = "package api\n\nimport _ \"github.com/jackc/pgx/v5\" //nolint:depguard\n"
	for _, tc := range []struct{ name, base, head, want string }{
		{name: "nolint of sqlowner", base: plain, head: silenced("//nolint:sqlowner"), want: "internal/dispatch/api/handler.go"},
		{name: "nolint of sqlowner beside another linter", base: plain, head: silenced("//nolint:errcheck,sqlowner // reason"), want: "internal/dispatch/api/handler.go"},
		{name: "nolint of every linter", base: plain, head: silenced("//nolint"), want: "internal/dispatch/api/handler.go"},
		{name: "nolint of all", base: plain, head: silenced("//nolint:all"), want: "internal/dispatch/api/handler.go"},
		{name: "nolint of depguard on a pgx import", base: "package api\n", head: pgx, want: "internal/dispatch/api/handler.go"},
		{name: "nolint of another linter", base: plain, head: silenced("//nolint:unconvert")},
		{name: "nolint the base holds", base: silenced("//nolint:sqlowner"), head: silenced("//nolint:sqlowner")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := t.TempDir()
			gitTest(t, r, "init", "--quiet", "--template=")
			put(t, r, registryPath, "package sqlcheck\nconst placeRule = \"place\"\n")
			put(t, r, boundariesPath, `linters:
  settings:
    depguard:
      rules:
        dispatch-pgx-in-stores:
          files:
            - '$all'
            # baseline
`)
			put(t, r, ".dispatch/architecture/dispatch-server.md", "---\ntitle: Dispatch\n---\nThe server.\n")
			put(t, r, ".dispatch/architecture/dispatch-api.md", "---\nparent: dispatch-server\npaths: [packages/envoy/internal/dispatch/api]\n---\nThe API.\n")
			put(t, r, handler, tc.base)
			gitTest(t, r, "add", ".")
			base := gitTest(t, r, "commit-tree", gitTest(t, r, "write-tree"), "-m", "base")
			put(t, r, handler, tc.head)
			var out bytes.Buffer
			err := run(t.Context(), []string{"-check", "-root", r, "-base", base}, &out, &out)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("-check: got %v, want %q; output: %s", err, tc.want, out.String())
			}
		})
	}
}
