package main

import (
	"strings"
	"testing"
	"testing/fstest"
)

func TestLintEscapesSkipTheFilesTheLintDoesNotLoad(t *testing.T) {
	for _, tc := range []struct {
		path string
		skip bool
	}{
		{path: "sqlcheck/testdata/repo/handler.go", skip: true},
		{path: "sqlcheck/.hidden/handler.go", skip: true},
		{path: "sqlcheck/_ignored/handler.go", skip: true},
		{path: "sqlcheck/regular/handler.go"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			name := envoyPath + tc.path
			repo := fstest.MapFS{
				".dispatch/architecture/dispatch-server.md": {Data: []byte("---\ntitle: Dispatch\n---\nThe server.\n")},
				".dispatch/architecture/dispatch-sqlcheck.md": {
					Data: []byte("---\nparent: dispatch-server\npaths: [packages/envoy/sqlcheck]\n---\nThe SQL checker.\n"),
				},
				name: {Data: []byte("package fixture\n\n//nolint:sqlowner\nfunc Handle() {}\n")},
			}
			err := checkLintEscapes(repo, "base", func(...string) ([]byte, error) { return nil, nil })
			if tc.skip {
				if err != nil {
					t.Fatalf("checkLintEscapes: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), name+": lint escape count rose") {
				t.Fatalf("checkLintEscapes: got %v, want a lint escape in %s", err, name)
			}
		})
	}
}
