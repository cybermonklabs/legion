package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// A tree object needs no commit or branch: checkStore reads a base's files, not its history.
func TestCheckStoreLeavesHistoricalCensusFilesOutBeforeLoad(t *testing.T) {
	t.Parallel()
	repository := t.TempDir()
	run := func(input string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repository
		cmd.Stdin = strings.NewReader(input)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + repository, "GIT_CONFIG_NOSYSTEM=1"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("", "init", "--quiet")
	const sql = "select 1"
	up := run(sql, "hash-object", "-w", "--stdin")
	census := run("select 0", "hash-object", "-w", "--stdin")
	migrationTree := run("100644 blob "+census+"\t0001_first.census.sql\n100644 blob "+up+"\t0001_first.up.sql\n", "mktree")
	base := run("040000 tree "+migrationTree+"\tmigrations\n", "mktree")
	if err := os.Mkdir(filepath.Join(repository, "migrations"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repository, "migrations", "0001_first.up.sql"), []byte(sql), 0o644); err != nil {
		t.Fatal(err)
	}
	check, err := checkStore(repository, base, "fixture", "migrations", "", pgmigrate.StatementRule)
	if err != nil {
		t.Fatalf("checkStore with a historical census companion: %v", err)
	}
	if check.Compared != 1 || check.Unchanged != 1 || len(check.Refusals) != 0 {
		t.Fatalf("checkStore = %+v; want one unchanged forward migration and no refusal", check)
	}
}
