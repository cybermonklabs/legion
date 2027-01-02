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

func writeFile(t *testing.T, file, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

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

func tree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, text := range files {
		writeFile(t, filepath.Join(root, filepath.FromSlash(name)), text)
	}
	t.Chdir(root)
	return root
}

func repository(t *testing.T, files map[string]string) (string, string) {
	t.Helper()
	return tree(t, files), changeBaseOf(t, files)
}

func storeFiles() map[string]string {
	files := map[string]string{}
	for _, store := range stores {
		files[path.Join(store.dir, "0001_init.up.sql")] = "create table " + store.name + "_things (id int);\n"
	}
	return files
}

func TestTheCommandTakesAChangeBase(t *testing.T) {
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
			read := ""
			for _, st := range stores {
				read += st.dir + "/\n"
			}
			writeFile(t, filepath.Join(dir, "paths"), read)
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
			stores = []migrationStore{
				{name: "events", dir: "new/schema", former: row.former, isNew: true},
				{name: "other", dir: "other/migrations"},
			}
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

func TestADeclaredChangeOfAMergedDispatchMigrationPasses(t *testing.T) {
	const dir = "packages/envoy/internal/dispatch/store/migrations"
	const name = "0001_init.up.sql"
	const bound = "-- pgmigrate:statement-timeout 1m\n"
	const build = "create index things_kind on things (kind);\n"
	line := func(text string) string {
		return "-- replaces: " + name + " sha256:" + pgmigrate.Checksum([]byte(text)) + "\n"
	}
	merged := bound + "-- A later note.\n" + build + line(bound+build)
	files := storeFiles()
	files[path.Join(dir, name)] = merged
	root, state := repository(t, files)
	statement := strings.Replace(merged, "(kind)", "(kind, id)", 1)
	directive := strings.Replace(merged, "1m", "2m", 1)
	for _, row := range []struct {
		name, head string
		status     int
		want       string
	}{
		{name: "a changed statement with every line", head: statement + line(merged), want: "0 unchanged, 1 edited accepting what the base records, 0 refused\n"},
		{name: "a changed directive line with every line", head: directive + line(merged), want: "0 unchanged, 1 edited accepting what the base records, 0 refused\n"},
		{name: "a changed statement without the merged text's line", head: statement, status: 1, want: "or add this line after the base's replaces lines: " + strings.TrimSpace(line(merged)) + "\n"},
		{name: "a changed directive line without the merged text's line", head: directive, status: 1, want: "or add this line after the base's replaces lines: " + strings.TrimSpace(line(merged)) + "\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			writeFile(t, filepath.Join(root, filepath.FromSlash(dir), name), row.head)
			var stdout, stderr bytes.Buffer
			status := run([]string{"--base-state", state}, &stdout, &stderr)
			t.Logf("exit %d:\n%s", status, stdout.String())
			if status != row.status || !strings.Contains(stdout.String(), row.want) {
				t.Errorf("exit %d, stdout %q, stderr %q; want %d and %q", status, stdout.String(), stderr.String(), row.status, row.want)
			}
			if named := strings.Contains(stdout.String(), "packages/envoy/internal/dispatch/store/README.md"); named != (row.status == 1) {
				t.Errorf("exit %d and the rule on when to edit named: %t; want it named for a refused edit alone", status, named)
			}
		})
	}
}

func TestAHeadRepairsABaseWithTwoMigrationsOfOneVersion(t *testing.T) {
	const dir = "packages/envoy/internal/dispatch/store/migrations"
	const first, second, down = "create table firsts (id int);\n", "create table seconds (id int);\n", "drop table seconds;\n"
	set := func(parts ...map[string]string) map[string]string {
		files := storeFiles()
		for _, part := range parts {
			for name, text := range part {
				files[path.Join(dir, name)] = text
			}
		}
		return files
	}
	base := map[string]string{"0002_first.up.sql": first, "0002_second.up.sql": second, "0002_second.down.sql": down}
	for _, row := range []struct {
		name       string
		both, head map[string]string
		status     int
		want       string
	}{
		{name: "one renumbered", head: map[string]string{"0002_first.up.sql": first, "0003_second.up.sql": second, "0003_second.down.sql": down},
			want: "edited-migrations: dispatch: NOT COMPARED: the base's 0002_second.up.sql, "},
		{name: "one renumbered and the kept one changed", head: map[string]string{"0002_first.up.sql": second, "0003_second.up.sql": second},
			status: 1, want: "edited-migrations: dispatch: REFUSED 0002_first.up.sql"},
		{name: "the second deleted", head: map[string]string{"0002_first.up.sql": first},
			status: 2, want: "share version 2: "},
		{name: "the first deleted", head: map[string]string{"0002_second.up.sql": second, "0002_second.down.sql": down},
			status: 2, want: "share version 2: "},
		{name: "the first deleted beside another new migration", head: map[string]string{"0002_second.up.sql": second, "0003_third.up.sql": "create table thirds (id int);\n"},
			status: 2, want: "share version 2: "},
		{name: "the second deleted and its title at another version of both", both: map[string]string{"0003_second.up.sql": "create table thirds (id int);\n"},
			head: map[string]string{"0002_first.up.sql": first}, status: 2, want: "share version 2: "},
		{name: "both renumbered", head: map[string]string{"0003_first.up.sql": first, "0004_second.up.sql": second},
			status: 2, want: "load the base's " + dir + ": "},
		{name: "both kept", head: map[string]string{"0002_first.up.sql": first, "0002_second.up.sql": second},
			status: 2, want: "load this tree's " + dir + ": "},
	} {
		t.Run(row.name, func(t *testing.T) {
			tree(t, set(row.both, row.head))
			var stdout, stderr bytes.Buffer
			status := run([]string{"--base-state", changeBaseOf(t, set(row.both, base))}, &stdout, &stderr)
			if status != row.status || !strings.Contains(stdout.String()+stderr.String(), row.want) {
				t.Errorf("exit %d, stdout %q, stderr %q; want %d and %q", status, stdout.String(), stderr.String(), row.status, row.want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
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
			"edited-migrations: events: compared the 1 migrations the base holds: 1 unchanged, 0 edited accepting what the base records, 0 refused\n"}},
		{name: "a statement changed", head: changed, status: 1, want: []string{
			"edited-migrations: events: compared the 1 migrations the base holds: 0 unchanged, 0 edited accepting what the base records, 1 refused\n",
			"edited-migrations: events: REFUSED " + name}},
		{name: "a statement changed under a replaces line", head: declared, status: 0, want: []string{
			"edited-migrations: events: compared the 1 migrations the base holds: 0 unchanged, 1 edited accepting what the base records, 0 refused\n"}},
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
		if strings.Contains(stdout.String(), "packages/envoy/internal/dispatch/store/README.md") {
			t.Errorf("%s: events output includes Dispatch-only edit advice: %s", row.name, &stdout)
		}
	}
}
