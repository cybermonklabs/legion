package main

import (
	"bytes"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/fixtureenv"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// repository makes a git repository of files, each a path below its root and its text, commits
// them and runs the test from its root, as the check runs from the checkout.
func repository(t *testing.T, files map[string]string) string {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root := t.TempDir()
	for name, text := range files {
		file := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"add", "-A"},
		{"-c", "user.name=edited-migrations", "-c", "user.email=edited-migrations@example.invalid", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "base"},
	} {
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %q: %v: %s", args, err, out)
		}
	}
	t.Chdir(root)
	return root
}

// storeFiles is one forward migration of each store.
func storeFiles() map[string]string {
	files := map[string]string{}
	for _, store := range stores {
		files[path.Join(store.dir, "0001_init.up.sql")] = "create table " + store.name + "_things (id int);\n"
	}
	return files
}

// fact sets CI_COMPARISON_KIND to kind for the rest of t, or leaves it unset where set is false.
func fact(t *testing.T, kind string, set bool) {
	t.Helper()
	if !set {
		fixtureenv.Unset(t, "CI_COMPARISON_KIND")
		return
	}
	t.Setenv("CI_COMPARISON_KIND", kind)
}

// TestTheCommandTakesABaseOrTheNoBaseFact: the command takes --base <commit>, or the no-base fact
// CI_COMPARISON_KIND=none and no --base. It refuses, before it reads the repository, a blank
// --base or an argument without the fact, the fact beside --base, given even empty, and
// CI_COMPARISON_KIND of another value, naming each.
func TestTheCommandTakesABaseOrTheNoBaseFact(t *testing.T) {
	// A repository whose base is itself, where a command that read it would compare and pass.
	repository(t, storeFiles())
	const usage = "usage: edited-migrations --base <commit>, or CI_COMPARISON_KIND=none edited-migrations\n"
	for _, tc := range []struct {
		kind    string
		set     bool
		args    []string
		refusal string
	}{
		{args: []string{}, refusal: usage},
		{args: []string{"--base", ""}, refusal: usage},
		{args: []string{"--base", "  "}, refusal: usage},
		{args: []string{"--base", "HEAD", "extra"}, refusal: usage},
		{kind: "none", set: true, args: []string{"extra"}, refusal: usage},
		{kind: "none", set: true, args: []string{"--base", "HEAD"}, refusal: "edited-migrations: --base \"HEAD\" names a base, and CI_COMPARISON_KIND=none says this run has none\n"},
		{kind: "none", set: true, args: []string{"--base", ""}, refusal: "edited-migrations: --base \"\" names a base, and CI_COMPARISON_KIND=none says this run has none\n"},
		{kind: "commit", set: true, args: []string{"--base", "HEAD"}, refusal: "edited-migrations: CI_COMPARISON_KIND is \"commit\": a run with no base passes none, and a run with a base passes no CI_COMPARISON_KIND\n"},
		{kind: "", set: true, args: []string{"--base", "HEAD"}, refusal: "edited-migrations: CI_COMPARISON_KIND is \"\": a run with no base passes none, and a run with a base passes no CI_COMPARISON_KIND\n"},
		{kind: "NONE", set: true, args: []string{}, refusal: "edited-migrations: CI_COMPARISON_KIND is \"NONE\": a run with no base passes none, and a run with a base passes no CI_COMPARISON_KIND\n"},
	} {
		fact(t, tc.kind, tc.set)
		var stdout, stderr bytes.Buffer
		if status := run(tc.args, &stdout, &stderr); status != 2 || stdout.Len() != 0 {
			t.Errorf("CI_COMPARISON_KIND %q (set: %t), %q: exit %d, stdout %q; want 2 and no verdict", tc.kind, tc.set, tc.args, status, stdout.String())
		}
		if stderr.String() != tc.refusal {
			t.Errorf("CI_COMPARISON_KIND %q (set: %t), %q: stderr %q; want %q", tc.kind, tc.set, tc.args, stderr.String(), tc.refusal)
		}
	}
}

// TestTheNoBaseFactComparesNothingAndLoadsTheHead: with CI_COMPARISON_KIND=none the command
// compares no migration and invents no base set: it exits 0 where both stores' sets load, saying
// each store has no base, and 2 where a set does not load. The same tree with a base and no fact,
// here itself, compares each store's migration and exits 0.
func TestTheNoBaseFactComparesNothingAndLoadsTheHead(t *testing.T) {
	root := repository(t, storeFiles())
	fact(t, "", false)
	var stdout, stderr bytes.Buffer
	if status := run([]string{"--base", "HEAD"}, &stdout, &stderr); status != 0 {
		t.Fatalf("--base HEAD: exit %d: %s%s", status, &stdout, &stderr)
	}

	fact(t, "none", true)
	stdout.Reset()
	stderr.Reset()
	if status := run(nil, &stdout, &stderr); status != 0 {
		t.Fatalf("CI_COMPARISON_KIND=none: exit %d: %s%s", status, &stdout, &stderr)
	}
	for _, store := range stores {
		if want := "edited-migrations: " + store.name + ": NO BASE: this run has no base (CI_COMPARISON_KIND=none), so none of this tree's 1 migrations is compared\n"; !strings.Contains(stdout.String(), want) {
			t.Errorf("CI_COMPARISON_KIND=none printed %q, which lacks %q", stdout.String(), want)
		}
	}
	if !strings.HasSuffix(stdout.String(), "edited-migrations: no base: nothing compared\n") {
		t.Errorf("CI_COMPARISON_KIND=none printed %q, which does not end saying nothing was compared", stdout.String())
	}

	// A file of no migration's name in one store: that set does not load.
	if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(stores[0].dir), "notes.txt"), []byte("notes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if status := run(nil, &stdout, &stderr); status != 2 {
		t.Errorf("CI_COMPARISON_KIND=none over a set that does not load: exit %d, want 2: %s%s", status, &stdout, &stderr)
	}
	if want := "edited-migrations: " + stores[0].name + ": load this tree's " + stores[0].dir + ": "; !strings.Contains(stderr.String(), want) {
		t.Errorf("CI_COMPARISON_KIND=none over a set that does not load said %q, which lacks %q", stderr.String(), want)
	}
}

// A store marked new that the base lacks, the event store's before the change that adds it, is
// said to be new and compares nothing, and the command passes; a store not marked new that the base
// lacks still stops it, as a base it cannot read does.
func TestAStoreTheBaseLacksIsNewOnlyWhereMarked(t *testing.T) {
	fact(t, "", false)
	for _, store := range stores {
		t.Run(store.name, func(t *testing.T) {
			files := storeFiles()
			added := path.Join(store.dir, "0001_init.up.sql")
			text := files[added]
			delete(files, added)
			root := repository(t, files)
			if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(store.dir)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(added)), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			status := run([]string{"--base", "HEAD"}, &stdout, &stderr)
			if !store.isNew {
				if status != 2 {
					t.Errorf("a base without %s's set: exit %d, stdout %q; want 2, since the store is not new", store.name, status, stdout.String())
				}
				return
			}
			want := "edited-migrations: " + store.name + ": NEW: the base has no " + store.dir + ", so none of this tree's 1 migrations is compared\n"
			if status != 0 || !strings.Contains(stdout.String(), want) {
				t.Errorf("a base without the new store %s: exit %d, stdout %q, stderr %q; want 0 and %q", store.name, status, stdout.String(), stderr.String(), want)
			}
		})
	}
}

// A new store's set that the base holds under another directory is not new: moved with no former,
// the command stops and names where the base holds the file; moved with its former named, the set
// is compared from there and passes. Each row replaces the store list with one new store, so the
// command reads that store alone.
func TestANewStoreTheBaseHoldsElsewhereIsComparedOrRefused(t *testing.T) {
	fact(t, "", false)
	const text = "create table events_things (id int);\n"
	for _, row := range []struct {
		name, former string
		status       int
		want         string
	}{
		{name: "moved without former", status: 2, want: "the base holds old/schema/0001_init.up.sql, a migration of this tree's new/schema at another path"},
		{name: "moved with former", former: "old/schema", status: 0, want: "edited-migrations: ok"},
	} {
		t.Run(row.name, func(t *testing.T) {
			saved := stores
			t.Cleanup(func() { stores = saved })
			stores = stores[:0:0]
			stores = append(stores, struct {
				name, dir, former string
				rule              pgmigrate.EditRule
				isNew             bool
			}{"events", "new/schema", row.former, pgmigrate.ReplacesRule, true})
			root := repository(t, map[string]string{"old/schema/0001_init.up.sql": text})
			if err := os.MkdirAll(filepath.Join(root, "new", "schema"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "new", "schema", "0001_init.up.sql"), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			status := run([]string{"--base", "HEAD"}, &stdout, &stderr)
			if status != row.status || !strings.Contains(stdout.String()+stderr.String(), row.want) {
				t.Errorf("exit %d, stdout %q, stderr %q; want %d and %q", status, stdout.String(), stderr.String(), row.status, row.want)
			}
		})
	}
}

// The event store's ClickHouse migrations keep the replaces rule, which reads no SQL (the statement
// rule reads Postgres's tokens): a landed migration whose statement changes with no replaces line
// is refused, naming the file, and the run fails. Controls: the file as the base has it passes,
// and the same change with a replaces line naming the base's file passes as an edit the base's
// chain accepts, which the statement rule would refuse.
func TestTheEventStoreRefusesAChangedLandedClickHouseMigration(t *testing.T) {
	fact(t, "", false)
	dir := ""
	for _, store := range stores {
		if store.name == "events" {
			dir = store.dir
		}
	}
	if dir == "" {
		t.Fatal("stores holds no events store")
	}
	const name = "20261217065554_events_store.up.sql"
	const landed = "CREATE TABLE IF NOT EXISTS events.legion_state_events (\n    project String,\n    seq UInt64\n) ENGINE = ReplicatedReplacingMergeTree\nORDER BY (project, seq)\nSETTINGS replicated_deduplication_window = 0;\n"
	changed := strings.Replace(landed, "ORDER BY (project, seq)", "ORDER BY (project)", 1)
	declared := changed + "-- replaces: " + name + " sha256:" + pgmigrate.Checksum([]byte(landed)) + "\n"
	files := storeFiles()
	delete(files, path.Join(dir, "0001_init.up.sql"))
	files[path.Join(dir, name)] = landed
	root := repository(t, files)
	for _, row := range []struct {
		name, head string
		status     int
		want       []string
	}{
		{name: "as landed", head: landed, status: 0, want: []string{
			"edited-migrations: events: replaces rule: compared the 1 migrations the base holds: 1 unchanged, 0 edited accepting what the base records, 0 refused\n"}},
		{name: "a statement changed", head: changed, status: 1, want: []string{
			"edited-migrations: events: replaces rule: compared the 1 migrations the base holds: 0 unchanged, 0 edited accepting what the base records, 1 refused\n",
			"edited-migrations: events: replaces rule: REFUSED " + name}},
		{name: "a statement changed under a replaces line", head: declared, status: 0, want: []string{
			"edited-migrations: events: replaces rule: compared the 1 migrations the base holds: 0 unchanged, 1 edited accepting what the base records, 0 refused\n"}},
	} {
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(dir), name), []byte(row.head), 0o644); err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		status := run([]string{"--base", "HEAD"}, &stdout, &stderr)
		if status != row.status {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; want %d", row.name, status, stdout.String(), stderr.String(), row.status)
		}
		for _, line := range row.want {
			if !strings.Contains(stdout.String(), line) {
				t.Errorf("%s: stdout %q; want it to hold %q", row.name, stdout.String(), line)
			}
		}
	}
}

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
	head, err := loadHead(repository, "migrations")
	if err != nil {
		t.Fatalf("loadHead: %v", err)
	}
	check, err := checkStore(repository, base, "fixture", "migrations", "", pgmigrate.StatementRule, head)
	if err != nil {
		t.Fatalf("checkStore with a historical census companion: %v", err)
	}
	if check.Compared != 1 || check.Unchanged != 1 || len(check.Refusals) != 0 {
		t.Fatalf("checkStore = %+v; want one unchanged forward migration and no refusal", check)
	}
}
