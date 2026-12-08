package pgmigrate

//ci:reads packages/envoy/internal/dispatch/store/migrations/*.up.sql TestTheScannerReadsEachMarkedMigrationAsConcurrentIndexDoes globs ../dispatch/store/migrations/*.up.sql and reads each file whose first line is the non-transactional marker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// marked is sql as a marked migration's file holds it: the marker on its first line.
func marked(sql string) string { return nonTransactionalMarker + "\n" + sql }

// readsAlike requires scanConcurrentIndex and concurrentIndex to admit sql and to read the same
// index name, schema and table from it, and answers the scanner's reading.
func readsAlike(t *testing.T, sql string) indexStatement {
	t.Helper()
	want, err := concurrentIndex(sql)
	if err != nil {
		t.Fatalf("concurrentIndex refuses %q: %v", sql, err)
	}
	got, err := scanConcurrentIndex(sql)
	if err != nil {
		t.Fatalf("scanConcurrentIndex refuses %q, which concurrentIndex reads as index %q on %q.%q: %v", sql, want.Idxname, want.Relation.Schemaname, want.Relation.Relname, err)
	}
	if got != want {
		t.Fatalf("scanConcurrentIndex(%q) reads index %q on %q.%q (%+v); concurrentIndex reads index %q on %q.%q (%+v)",
			sql, got.Idxname, got.Relation.Schemaname, got.Relation.Relname, got, want.Idxname, want.Relation.Schemaname, want.Relation.Relname, want)
	}
	return got
}

// ExecNonTransactional reads a marked migration with the scanner, and Load reads it with
// libpg_query (concurrentIndex), and the census through concurrentIndexOf on the tree it parsed,
// so the scanner must read the same index name, schema and table:
// dropOwnLeftover drops an INVALID index of that name on that table, and a name read otherwise
// than Postgres reads it would leave the leftover in place, or find another relation. Each marked
// migration of Dispatch's set is read by both, and so is each crafted row, whose reading is also
// written out: quoted identifiers, mixed-case unquoted names, which Postgres downcases, names of
// NAMEDATALEN bytes or more, which it cuts to 63 bytes on a character boundary, a table with and
// without its schema, and ONLY with and without parentheses. A table named without a schema reads
// an empty schema in both.
func TestTheScannerReadsEachMarkedMigrationAsConcurrentIndexDoes(t *testing.T) {
	t.Parallel()
	t.Run("each marked migration of Dispatch's set", func(t *testing.T) {
		t.Parallel()
		files, err := filepath.Glob("../dispatch/store/migrations/*.up.sql")
		if err != nil || len(files) == 0 {
			t.Fatalf("list Dispatch's migrations: %v (%d files)", err, len(files))
		}
		read := 0
		for _, file := range files {
			text, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if !nonTransactionalHeader(string(text)) {
				continue
			}
			read++
			t.Run(filepath.Base(file), func(t *testing.T) {
				readsAlike(t, string(text))
			})
		}
		if read == 0 {
			t.Fatalf("none of the %d migrations of Dispatch's set is marked non-transactional; the test read nothing", len(files))
		}
		t.Logf("read %d marked migrations of the %d of Dispatch's set", read, len(files))
	})
	long := strings.Repeat("Kind", 20)
	for _, tc := range []struct {
		name, sql string
		// index, schema and table are the reading both readers must give.
		index, schema, table string
	}{
		{"quoted identifiers", `create index concurrently if not exists "Things Kind" on "My Schema"."My ""Table""" (kind)`, "Things Kind", "My Schema", `My "Table"`},
		{"a mixed-case unquoted index, schema and table, and keywords in any case", "CREATE Index Concurrently IF NOT Exists Things_Kind ON MySchema.MyTable (kind)", "things_kind", "myschema", "mytable"},
		{"a quoted name longer than 63 bytes", `create index concurrently if not exists "` + long + `" on "` + long + `" (kind)`, long[:63], "", long[:63]},
		{"an unquoted name longer than 63 bytes, downcased and then cut", "create index concurrently if not exists " + long + " on Schema" + long + ".things (kind)", strings.ToLower(long)[:63], strings.ToLower("Schema" + long)[:63], "things"},
		// é is two bytes, so the 32nd of them ends at byte 64 and a cut at 63 bytes keeps 31.
		{"a quoted name of two-byte characters past 63 bytes, cut on a character boundary", `create index concurrently if not exists "` + strings.Repeat("é", 40) + `" on things (kind)`, strings.Repeat("é", 31), "", "things"},
		// € is three bytes: 1 + 3*20 = 61, and a 21st would end at byte 64.
		{"a quoted name of three-byte characters past 63 bytes, cut on a character boundary", `create index concurrently if not exists "a` + strings.Repeat("€", 30) + `" on things (kind)`, "a" + strings.Repeat("€", 20), "", "things"},
		// Postgres lowers A-Z alone under UTF-8, so Ä and É keep their case; 2 + 2*30 = 62.
		{"an unquoted name of multibyte characters past 63 bytes, its capitals past A-Z kept", "create index concurrently if not exists Ä" + strings.Repeat("É", 40) + " on things (kind)", "Ä" + strings.Repeat("É", 30), "", "things"},
		{"a four-byte character name past 63 bytes, cut on a character boundary", `create index concurrently if not exists things_kind on "` + strings.Repeat("😀", 20) + `" (kind)`, "things_kind", "", strings.Repeat("😀", 15)},
		{"a schema-qualified table", "create index concurrently if not exists things_kind on public.things (kind)", "things_kind", "public", "things"},
		{"a table with no schema", "create index concurrently if not exists things_kind on things (kind)", "things_kind", "", "things"},
		{"only without parentheses", "create index concurrently if not exists things_kind on only public.things (kind)", "things_kind", "public", "things"},
		{"only with parentheses", "create index concurrently if not exists things_kind on only (public.things) (kind)", "things_kind", "public", "things"},
		{"only with parentheses around a table with no schema", "create index concurrently if not exists things_kind on ONLY ( Things ) (kind)", "things_kind", "", "things"},
		{"a table followed by *", "create index concurrently if not exists things_kind on things * (kind)", "things_kind", "", "things"},
		{"quoted names that are keywords", `create index concurrently if not exists "on" on "only"."create" (kind)`, "on", "only", "create"},
		{"comments and space between the tokens, and a semicolon at the end", "create /* a /* nested */ comment */ index -- a line\nconcurrently if not exists things_kind\n\ton public . things (kind); -- done\n", "things_kind", "public", "things"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := readsAlike(t, marked(tc.sql))
			if got.Idxname != tc.index || got.Relation.Schemaname != tc.schema || got.Relation.Relname != tc.table {
				t.Errorf("both readers read index %q on %q.%q, want index %q on %q.%q", got.Idxname, got.Relation.Schemaname, got.Relation.Relname, tc.index, tc.schema, tc.table)
			}
		})
	}
}

// Each shape below, concurrentIndex refuses and the scanner refuses too, before
// ExecNonTransactional runs anything of it, with the words its callers and
// TestExecNonTransactionalRefusesWhatLoadRefuses read: a unique index, a build without
// CONCURRENTLY, without IF NOT EXISTS or without a name, two statements, a statement that is not
// an index build, and the other rows. The scanner reads the statement's head alone, so a fault
// after that head, such as a build with no column list, passes it, and Postgres refuses the
// statement when it runs it.
func TestTheScannerRefusesEachShapeConcurrentIndexRefuses(t *testing.T) {
	t.Parallel()
	for name, sql := range map[string]string{
		"a unique index":                          "create unique index concurrently if not exists things_kind on things (kind)",
		"a unique index in capitals":              "CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS things_kind ON things (kind)",
		"no concurrently":                         "create index if not exists things_kind on things (kind)",
		"no if not exists":                        "create index concurrently things_kind on things (kind)",
		"no name":                                 "create index concurrently if not exists on things (kind)",
		"an empty quoted name":                    `create index concurrently if not exists "" on things (kind)`,
		"an unterminated quoted table":            `create index concurrently if not exists things_kind on "things`,
		"two statements":                          "create index concurrently if not exists things_kind on things (kind); create table leaked (id integer)",
		"a statement that is not an index build":  "create table leaked (id integer)",
		"transaction control":                     "begin",
		"no statement":                            "-- nothing\n",
		"only with an unclosed parenthesis":       "create index concurrently if not exists things_kind on only (things (kind)",
		"a head cut short before its table":       "create index concurrently if not exists things_kind on",
		"a concurrent build's head quoted as one": `"create" index concurrently if not exists things_kind on things (kind)`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			text := marked(sql)
			if index, err := concurrentIndex(text); err == nil {
				t.Fatalf("concurrentIndex reads %q as %+v; want it refused", text, index)
			}
			index, err := scanConcurrentIndex(text)
			if err == nil {
				t.Fatalf("scanConcurrentIndex reads %q as %+v, which concurrentIndex refuses; want it refused", text, index)
			}
			if !strings.Contains(err.Error(), "non-transactional migration") {
				t.Errorf("scanConcurrentIndex(%q) = %v, want a refusal that says non-transactional migration", text, err)
			}
		})
	}
}
