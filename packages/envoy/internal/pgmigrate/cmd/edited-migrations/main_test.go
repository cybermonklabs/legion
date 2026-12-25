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

func TestCheckEditsUsesDispatchsDeferredIndexRule(t *testing.T) {
	for _, tc := range []struct {
		name     string
		ordinary bool
	}{
		{name: "20261221100612_unread_index.up.sql", ordinary: true},
		{name: "20261225000000_new_table.up.sql"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const text = "create table things (id integer);\n"
			files := storeFiles()
			file := path.Join(stores[0].dir, tc.name)
			files[file] = text
			root, state := repository(t, files)
			identity := tc.name + " sha256:" + pgmigrate.Checksum([]byte(text))
			writeFile(t, filepath.Join(root, filepath.FromSlash(file)),
				strings.Replace(text, "integer", "bigint", 1)+"-- replaces: "+identity+"\n")
			var stdout, stderr bytes.Buffer
			if status := run([]string{"--base-state", state}, &stdout, &stderr); status != 1 || stderr.Len() != 0 {
				t.Fatalf("exit %d, stdout %q, stderr %q; want a refused edit", status, stdout.String(), stderr.String())
			}
			if tc.ordinary {
				if !strings.Contains(stdout.String(), "ordinary new migration") || strings.Contains(stdout.String(), "-- pgmigrate:supersedes") {
					t.Errorf("report = %q; want an ordinary new migration, not a supersedes line", stdout.String())
				}
			} else if want := "-- pgmigrate:supersedes " + identity; !strings.Contains(stdout.String(), want) {
				t.Errorf("report = %q; want %q", stdout.String(), want)
			}
		})
	}
}

func TestCheckEditsKeepsASupersedesLineInEachStore(t *testing.T) {
	for _, store := range stores {
		t.Run(store.name, func(t *testing.T) {
			files := storeFiles()
			const first = "0001_init.up.sql"
			const next = "0002_next.up.sql"
			line := "-- pgmigrate:supersedes " + first + " sha256:" + pgmigrate.Checksum([]byte(files[path.Join(store.dir, first)]))
			text := line + "\nselect 2;\n"
			file := path.Join(store.dir, next)
			files[file] = text
			root, state := repository(t, files)
			var stdout, stderr bytes.Buffer
			if status := run([]string{"--base-state", state}, &stdout, &stderr); status != 0 {
				t.Fatalf("unchanged set: exit %d: %s%s", status, &stdout, &stderr)
			}
			writeFile(t, filepath.Join(root, filepath.FromSlash(file)),
				"select 2;\n-- replaces: "+next+" sha256:"+pgmigrate.Checksum([]byte(text))+"\n")
			stdout.Reset()
			stderr.Reset()
			if status := run([]string{"--base-state", state}, &stdout, &stderr); status != 1 || stderr.Len() != 0 {
				t.Fatalf("removed line: exit %d, stdout %q, stderr %q; want a refused edit", status, stdout.String(), stderr.String())
			}
			for _, want := range []string{"edited-migrations: " + store.name, "REFUSED " + next, line, "line 1"} {
				if !strings.Contains(stdout.String(), want) {
					t.Errorf("report = %q; want %q", stdout.String(), want)
				}
			}
		})
	}
}
