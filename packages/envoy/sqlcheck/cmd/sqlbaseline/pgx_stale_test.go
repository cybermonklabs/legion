package main

import (
	"io"
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

// A dispatch-pgx-in-stores baseline glob exempts a file that imports pgx today
// (dispatch://INFRA-7373 R1, "The pgx rule"). A glob that outlives that file,
// or that file's pgx import, exempts whatever later takes the path: a new file
// there imports pgx outside a store with no new glob, and the step that holds
// the globs to the base's sees no growth.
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
