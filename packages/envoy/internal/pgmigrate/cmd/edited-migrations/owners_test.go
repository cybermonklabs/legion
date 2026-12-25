package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

func ownerMetadata(t *testing.T, root string) {
	t.Helper()
	const dir = "packages/envoy/internal/dispatch/tables/"
	writeFile(t, filepath.Join(root, dir, "owners/alpha.yaml"), "owner: alpha\n")
	writeFile(t, filepath.Join(root, dir, "owners/beta.yaml"), "owner: beta\n")
	writeFile(t, filepath.Join(root, dir, "baseline/_cutoff.txt"), "pull-request=100\nmigration=100\n")
}

func TestOwnerLinesCoverAddedAndLandedFiles(t *testing.T) {
	for _, tc := range []struct {
		name, file, text, runNumbers, refusal string
		landed bool
	}{
		{name: "new file needs an owner even with an old version", file: "0002_new.up.sql", text: "select 1;", refusal: "-- owner:"},
		{name: "new file above cutoff", file: "0100_new.up.sql", text: "select 1;", refusal: "-- owner:"},
		{name: "landed file above cutoff", file: "0101_new.up.sql", text: "select 1;", landed: true, refusal: "-- owner:"},
		{name: "unknown owner", file: "0100_new.up.sql", text: "-- owner: unknown\nselect 1;", refusal: "unknown"},
		{name: "older pull request and version", file: "0002_new.up.sql", text: "select 1;", runNumbers: "99\n"},
		{name: "older pull request newer version", file: "0100_new.up.sql", text: "select 1;", runNumbers: "99\n", refusal: "-- owner:"},
		{name: "newer pull request old version", file: "0002_new.up.sql", text: "select 1;", runNumbers: "100\n", refusal: "-- owner:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := storeFiles()
			file := stores[0].dir + "/" + tc.file
			if tc.landed {
				files[file] = tc.text
			}
			root, state := repository(t, files)
			ownerMetadata(t, root)
			writeFile(t, filepath.Join(root, file), tc.text)
			baseRoot := filepath.Join(filepath.Dir(state), "files")
			ownerMetadata(t, baseRoot)
			writeFile(t, filepath.Join(filepath.Dir(state), "tables-state"), "base\n")
			numbers := filepath.Join(t.TempDir(), "pull_requests")
			writeFile(t, numbers, tc.runNumbers)
			t.Setenv("DISPATCH_CHANGE_PULL_REQUESTS", numbers)
			var stdout, stderr bytes.Buffer
			status := run([]string{"--base-state", state, "--tables-base-state", filepath.Join(filepath.Dir(state), "tables-state")}, &stdout, &stderr)
			output := stdout.String() + stderr.String()
			if tc.refusal != "" {
				if status != 1 || !strings.Contains(output, tc.file) || !strings.Contains(output, tc.refusal) {
					t.Fatalf("exit %d, output %s; want refusal of %s naming %s", status, output, tc.file, tc.refusal)
				}
			} else if status != 0 {
				t.Fatalf("exit %d: %s", status, output)
			}
		})
	}
}
