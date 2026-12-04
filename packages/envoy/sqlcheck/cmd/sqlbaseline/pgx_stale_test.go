package main

import (
	"io"
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

// Each dispatch-pgx-in-stores baseline glob must match a file that imports pgx.
// Otherwise a replacement file could import pgx at that path without adding a glob,
// which the comparison with the base would not detect.
func TestThePGXBaselineHoldsNoGlobOfAFileThatImportsNoPGX(t *testing.T) {
	const glob = "'!${config-path}/api/handler.go'"
	config := []byte(`linters:
  settings:
    depguard:
      rules:
        dispatch-pgx-in-stores:
          files:
            - $all
            # baseline
            - ` + glob + `
`)
	const importsPGX = "package api\n\nimport _ \"github.com/jackc/pgx/v5\"\n"
	for _, tc := range []struct{ name, file, want string }{
		{name: "the file imports pgx", file: importsPGX},
		{name: "the file is gone", want: "api/handler.go"},
		{name: "the file imports no pgx", file: "package api\n", want: "api/handler.go"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := fstest.MapFS{
				boundariesPath: {Data: config},
				".dispatch/architecture/dispatch-server.md": {Data: []byte("---\ntitle: Dispatch\n---\nThe server.\n")},
				".dispatch/architecture/dispatch-api.md":    {Data: []byte("---\nparent: dispatch-server\npaths: [packages/envoy/api]\n---\nThe API.\n")},
			}
			if tc.file != "" {
				repo["packages/envoy/api/handler.go"] = &fstest.MapFile{Data: []byte(tc.file)}
			}
			err := checkPGXExceptions(repo, "base", config, fileAdmission{out: io.Discard}, func() (map[string]string, error) { return nil, nil })
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("checkPGXExceptions: got %v, want %q", err, tc.want)
			}
		})
	}
	t.Run("repository", func(t *testing.T) {
		repo := os.DirFS("../../../../..")
		data, err := fs.ReadFile(repo, boundariesPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := checkPGXExceptions(repo, "base", data, fileAdmission{out: io.Discard}, func() (map[string]string, error) { return nil, nil }); err != nil {
			t.Fatal(err)
		}
	})
}
