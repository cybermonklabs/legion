package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func ownerMetadata(t *testing.T, root string) {
	t.Helper()
	const dir = "packages/envoy/internal/dispatch/tables/"
	writeFile(t, filepath.Join(root, dir, "owners/alpha.yaml"), "owner: alpha\n")
	writeFile(t, filepath.Join(root, dir, "owners/beta.yaml"), "owner: beta\n")
	writeFile(t, filepath.Join(root, dir, "baseline/_cutoff.txt"), "pull-request=100\nmigration=100\n")
	writeFile(t, filepath.Join(root, dir, "records/dispatch_things.yaml"), "table: dispatch_things\nowner: alpha\nclass: entity\nlifecycle: lasting\nas_of: shadowed\n")
}

func baselineOfInit() string {
	text := storeFiles()[stores[0].dir+"/0001_init.up.sql"]
	covered := pgmigrate.CoveredRecord(pgmigrate.Migration{Version: 1, Name: "0001_init.up.sql", Checksum: pgmigrate.Checksum([]byte(text))})
	commit := strings.Repeat("a", 40)
	return "-- pgmigrate:baseline\n-- pgmigrate:from " + commit + "\n-- pgmigrate:release " + commit + "\n" + covered.Line() + "\n" + text
}

func TestOwnerLinesCoverAddedAndLandedFiles(t *testing.T) {
	for _, tc := range []struct {
		name, file, text, runNumbers, refusal string
		landed, noBaseCutoff                  bool
	}{
		{name: "new file needs an owner even with an old version", file: "0002_new.up.sql", text: "select 1;", refusal: "-- owner:"},
		{name: "new file above cutoff", file: "0100_new.up.sql", text: "select 1;", refusal: "-- owner:"},
		{name: "landed file above cutoff", file: "0101_new.up.sql", text: "select 1;", landed: true, refusal: "-- owner:"},
		{name: "unknown owner", file: "0100_new.up.sql", text: "-- owner: unknown\nselect 1;", refusal: "unknown"},
		{name: "older pull request and version", file: "0002_new.up.sql", text: "select 1;", runNumbers: "99\n"},
		{name: "older pull request newer version", file: "0100_new.up.sql", text: "select 1;", runNumbers: "99\n", refusal: "-- owner:"},
		{name: "newer pull request old version", file: "0002_new.up.sql", text: "select 1;", runNumbers: "100\n", refusal: "-- owner:"},
		{name: "non-transactional missing owner on line 2", file: "0100_idx.up.sql", text: "-- pgmigrate:non-transactional\ncreate index concurrently if not exists i on dispatch_things(id);", refusal: "line 2"},
		{name: "new baseline file", file: "0102_new.up.sql", text: baselineOfInit()},
		{name: "head cutoff below a migration of the head", file: "0101_new.up.sql", text: "-- owner: alpha\nselect 1;", noBaseCutoff: true, refusal: "_cutoff.txt"},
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
			if !tc.noBaseCutoff {
				ownerMetadata(t, baseRoot)
			}
			writeFile(t, filepath.Join(filepath.Dir(state), "tables-state"), "base\n")
			numbers := filepath.Join(t.TempDir(), "pull_requests")
			writeFile(t, numbers, tc.runNumbers)
			t.Setenv("DISPATCH_CHANGE_PULL_REQUESTS", numbers)
			t.Setenv("DISPATCH_PREVIOUS_RELEASE_TAG", "legion-envoy-v45.0.3")
			args := []string{}
			if tc.name == "older pull request and version" {
				args = append(args, "--postgres", testPostgres(t))
			}
			var stdout, stderr bytes.Buffer
			status := run(append(args, "--base-state", state, "--tables-base-state", filepath.Join(filepath.Dir(state), "tables-state")), &stdout, &stderr)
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
