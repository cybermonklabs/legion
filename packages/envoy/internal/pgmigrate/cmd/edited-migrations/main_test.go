package main

import (
	"bytes"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// writeFile writes text to file, making its directory.
func writeFile(t *testing.T, file, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// storePaths are the paths the check's change-base repository reads, as MODULE.bazel's
// envoy_migrations_base names them: each store's directory and former directory.
func storePaths() []string {
	var paths []string
	for _, store := range stores {
		paths = append(paths, store.dir+"/")
		if store.former != "" {
			paths = append(paths, store.former+"/")
		}
	}
	return paths
}

// changeBaseOf writes the change-base repository change_base.bzl and change-base.sh write under the
// state base for a base whose tree is files, each a path below its root and its text: files/ holds
// each file below a path the repository reads (storePaths), paths names those paths, names the
// pattern *.up.sql, and named every path of files whose name matches it, each followed by a NUL
// byte, in byte order. It answers the state file's path.
func changeBaseOf(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	paths := storePaths()
	var named []string
	for name, text := range files {
		if strings.HasSuffix(path.Base(name), ".up.sql") {
			named = append(named, name)
		}
		for _, read := range paths {
			if strings.HasPrefix(name, read) {
				writeFile(t, filepath.Join(dir, "files", filepath.FromSlash(name)), text)
				break
			}
		}
	}
	slices.Sort(named)
	var listing strings.Builder
	for _, name := range named {
		listing.WriteString(name + "\x00")
	}
	writeFile(t, filepath.Join(dir, "state"), "base\n")
	writeFile(t, filepath.Join(dir, "paths"), strings.Join(paths, "\n")+"\n")
	writeFile(t, filepath.Join(dir, "names"), forwardNames+"\n")
	writeFile(t, filepath.Join(dir, "named"), listing.String())
	return filepath.Join(dir, "state")
}

// tree writes files, each a path below a new directory and its text, and runs the test from that
// directory, as the check runs from the root of the tree it checks. It answers the directory.
func tree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, text := range files {
		writeFile(t, filepath.Join(root, filepath.FromSlash(name)), text)
	}
	t.Chdir(root)
	return root
}

// repository is a tree of files and the change-base repository of a base that holds the same
// files. It answers the tree's directory and the base's state file.
func repository(t *testing.T, files map[string]string) (string, string) {
	t.Helper()
	return tree(t, files), changeBaseOf(t, files)
}

// storeFiles is one forward migration of each store.
func storeFiles() map[string]string {
	files := map[string]string{}
	for _, store := range stores {
		files[path.Join(store.dir, "0001_init.up.sql")] = "create table " + store.name + "_things (id int);\n"
	}
	return files
}

// TestTheCommandTakesAChangeBase: the command takes --base-state, the state file of a change-base
// repository. It refuses, before it compares anything, a missing or blank --base-state, an
// argument beside it, a state file it cannot read, the state unset (no LEGION_BASE_SHA) and any
// state but base and none, and a repository under base that does not read a store's directory or
// former directory, whose names lack *.up.sql, or that lacks its names or named file, naming each.
func TestTheCommandTakesAChangeBase(t *testing.T) {
	// A tree whose base is itself, where a command that read the repository would compare and pass.
	_, state := repository(t, storeFiles())
	const usage = "usage: edited-migrations --base-state <the change-base repository's state file>\n"
	for _, tc := range []struct {
		args    []string
		refusal string
	}{
		{args: []string{}, refusal: usage},
		{args: []string{"--base-state", ""}, refusal: usage},
		{args: []string{"--base-state", "  "}, refusal: usage},
		{args: []string{"--base-state", state, "extra"}, refusal: usage},
	} {
		var stdout, stderr bytes.Buffer
		if status := run(tc.args, &stdout, &stderr); status != 2 || stdout.Len() != 0 {
			t.Errorf("%q: exit %d, stdout %q; want 2 and no verdict", tc.args, status, stdout.String())
		}
		if stderr.String() != tc.refusal {
			t.Errorf("%q: stderr %q; want %q", tc.args, stderr.String(), tc.refusal)
		}
	}

	paths := storePaths()
	for _, tc := range []struct {
		name    string
		change  func(dir string)
		refusal string
	}{
		{"no state file", func(dir string) { _ = os.Remove(filepath.Join(dir, "state")) }, "edited-migrations: read the change-base repository's state file: "},
		{"unset", func(dir string) { writeFile(t, filepath.Join(dir, "state"), "unset\n") }, "edited-migrations: no change base: LEGION_BASE_SHA is unset in Bazel's environment, which the change-base repository reads."},
		{"another state", func(dir string) { writeFile(t, filepath.Join(dir, "state"), "commit\n") }, `holds "commit", not base, none or unset`},
		{"NONE", func(dir string) { writeFile(t, filepath.Join(dir, "state"), "NONE\n") }, `holds "NONE", not base, none or unset`},
		{"a store's directory unread", func(dir string) {
			writeFile(t, filepath.Join(dir, "paths"), strings.Join(paths[1:], "\n")+"\n")
		}, "and not " + paths[0] + ", a store's directory: name it in the paths of MODULE.bazel's envoy_migrations_base"},
		{"a former directory unread", func(dir string) {
			writeFile(t, filepath.Join(dir, "paths"), stores[0].dir+"/\n"+stores[1].dir+"/\n"+stores[2].dir+"/\n")
		}, "and not " + stores[1].former + "/, a store's directory"},
		{"names without *.up.sql", func(dir string) { writeFile(t, filepath.Join(dir, "names"), "*.sql\n") }, `lists the base's files named ["*.sql"], not *.up.sql`},
		{"no names", func(dir string) { _ = os.Remove(filepath.Join(dir, "names")) }, "read the change-base repository's names: "},
		{"no named", func(dir string) { _ = os.Remove(filepath.Join(dir, "named")) }, "read the change-base repository's named: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := changeBaseOf(t, storeFiles())
			tc.change(filepath.Dir(state))
			var stdout, stderr bytes.Buffer
			if status := run([]string{"--base-state", state}, &stdout, &stderr); status != 2 || stdout.Len() != 0 {
				t.Errorf("exit %d, stdout %q; want 2 and no verdict", status, stdout.String())
			}
			if !strings.Contains(stderr.String(), tc.refusal) {
				t.Errorf("stderr %q; want it to hold %q", stderr.String(), tc.refusal)
			}
		})
	}
}

// TestTheNoBaseFactComparesNothingAndLoadsTheHead: under the state none, the no-base fact
// CI_COMPARISON_KIND=none, the command compares no migration and invents no base set: it exits 0
// where every store's set loads, saying each store has no base, and 2 where a set does not load.
// The same tree with a base, here itself, compares each store's migration and exits 0.
func TestTheNoBaseFactComparesNothingAndLoadsTheHead(t *testing.T) {
	root, state := repository(t, storeFiles())
	var stdout, stderr bytes.Buffer
	if status := run([]string{"--base-state", state}, &stdout, &stderr); status != 0 {
		t.Fatalf("a base that is the tree: exit %d: %s%s", status, &stdout, &stderr)
	}

	none := filepath.Join(t.TempDir(), "state")
	writeFile(t, none, "none\n")
	stdout.Reset()
	stderr.Reset()
	if status := run([]string{"--base-state", none}, &stdout, &stderr); status != 0 {
		t.Fatalf("state none: exit %d: %s%s", status, &stdout, &stderr)
	}
	for _, store := range stores {
		if want := "edited-migrations: " + store.name + ": NO BASE: this run has no base (CI_COMPARISON_KIND=none), so none of this tree's 1 migrations is compared\n"; !strings.Contains(stdout.String(), want) {
			t.Errorf("state none printed %q, which lacks %q", stdout.String(), want)
		}
	}
	if !strings.HasSuffix(stdout.String(), "edited-migrations: no base: nothing compared\n") {
		t.Errorf("state none printed %q, which does not end saying nothing was compared", stdout.String())
	}

	// A file of no migration's name in one store: that set does not load.
	writeFile(t, filepath.Join(root, filepath.FromSlash(stores[0].dir), "notes.txt"), "notes\n")
	stdout.Reset()
	stderr.Reset()
	if status := run([]string{"--base-state", none}, &stdout, &stderr); status != 2 {
		t.Errorf("state none over a set that does not load: exit %d, want 2: %s%s", status, &stdout, &stderr)
	}
	if want := "edited-migrations: " + stores[0].name + ": load this tree's " + stores[0].dir + ": "; !strings.Contains(stderr.String(), want) {
		t.Errorf("state none over a set that does not load said %q, which lacks %q", stderr.String(), want)
	}
}

// A store marked new that the base lacks, the event store's before the change that adds it, is
// said to be new and compares nothing, and the command passes; a store not marked new that the base
// lacks still stops it, as a base it cannot read does.
func TestAStoreTheBaseLacksIsNewOnlyWhereMarked(t *testing.T) {
	for _, store := range stores {
		t.Run(store.name, func(t *testing.T) {
			files := storeFiles()
			tree(t, files)
			delete(files, path.Join(store.dir, "0001_init.up.sql"))
			state := changeBaseOf(t, files)
			var stdout, stderr bytes.Buffer
			status := run([]string{"--base-state", state}, &stdout, &stderr)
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
// the command stops and names where the base holds the file, which the change-base repository's
// named listing gives from the whole base though it reads no file there; moved with its former
// named, the set is compared from there and passes. A file of the set's name in another store's
// directory is that store's own, so the set is new. Each row replaces the store list with the new
// store and one other, so the command reads those stores alone.
func TestANewStoreTheBaseHoldsElsewhereIsComparedOrRefused(t *testing.T) {
	const text = "create table events_things (id int);\n"
	for _, row := range []struct {
		name, former, held string
		status             int
		want               string
	}{
		{name: "moved without former", held: "old/schema/0001_init.up.sql", status: 2, want: "the base holds old/schema/0001_init.up.sql, a migration of this tree's new/schema at another path"},
		{name: "moved with former", former: "old/schema", held: "old/schema/0001_init.up.sql", status: 0, want: "edited-migrations: ok"},
		{name: "another store's file of the name", held: "other/migrations/0001_init.up.sql", status: 0, want: "edited-migrations: events: NEW: the base has no new/schema, so none of this tree's 1 migrations is compared"},
	} {
		t.Run(row.name, func(t *testing.T) {
			saved := stores
			t.Cleanup(func() { stores = saved })
			stores = stores[:0:0]
			stores = append(stores, struct {
				name, dir, former string
				rule              pgmigrate.EditRule
				isNew             bool
			}{"events", "new/schema", row.former, pgmigrate.ReplacesRule, true}, struct {
				name, dir, former string
				rule              pgmigrate.EditRule
				isNew             bool
			}{"other", "other/migrations", "", pgmigrate.ReplacesRule, false})
			tree(t, map[string]string{"new/schema/0001_init.up.sql": text, "other/migrations/0001_init.up.sql": text})
			state := changeBaseOf(t, map[string]string{row.held: text, "other/migrations/0001_init.up.sql": text})
			var stdout, stderr bytes.Buffer
			status := run([]string{"--base-state", state}, &stdout, &stderr)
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
	root, state := repository(t, files)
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
		writeFile(t, filepath.Join(root, filepath.FromSlash(dir), name), row.head)
		var stdout, stderr bytes.Buffer
		status := run([]string{"--base-state", state}, &stdout, &stderr)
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

// checkStore reads a base's files, not its history, and leaves a historical census companion out
// before Load, which refuses one in a tree. It reads each file through a link, as a runfiles tree
// links to the change-base repository's files, and refuses a directory inside the set's.
func TestCheckStoreLeavesHistoricalCensusFilesOutBeforeLoad(t *testing.T) {
	t.Parallel()
	const sql = "select 1"
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "migrations", "0001_first.up.sql"), sql)
	targets := t.TempDir()
	writeFile(t, filepath.Join(targets, "0001_first.up.sql"), sql)
	writeFile(t, filepath.Join(targets, "0001_first.census.sql"), "select 0")
	files := t.TempDir()
	if err := os.Mkdir(filepath.Join(files, "migrations"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"0001_first.up.sql", "0001_first.census.sql"} {
		if err := os.Symlink(filepath.Join(targets, name), filepath.Join(files, "migrations", name)); err != nil {
			t.Fatal(err)
		}
	}
	base := &changeBase{files: os.DirFS(files)}
	check, err := checkStore(root, base, "fixture", "migrations", "", pgmigrate.StatementRule)
	if err != nil {
		t.Fatalf("checkStore with a historical census companion: %v", err)
	}
	if check.Compared != 1 || check.Unchanged != 1 || len(check.Refusals) != 0 {
		t.Fatalf("checkStore = %+v; want one unchanged forward migration and no refusal", check)
	}

	if err := os.Mkdir(filepath.Join(files, "migrations", "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := checkStore(root, base, "fixture", "migrations", "", pgmigrate.StatementRule); err == nil || !strings.Contains(err.Error(), "read the base's migrations/nested: it is a d") {
		t.Fatalf("checkStore over a base with a directory in the set's: %v; want it refused as no file", err)
	}
}
