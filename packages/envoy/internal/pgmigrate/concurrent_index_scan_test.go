package pgmigrate

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// marked is sql as a marked migration's file holds it: the marker on its first line.
func marked(sql string) string { return nonTransactionalMarker + "\n" + sql }

// scannerReadsAlike requires both readers to admit sql and return the same statement. The reader
// is a parameter, scan, so negative controls exercise this same comparison.
func scannerReadsAlike(sql string, scan func(string) (concurrentStatement, error)) (concurrentStatement, error) {
	want, err := concurrentIndex(sql)
	if err != nil {
		return concurrentStatement{}, fmt.Errorf("concurrentIndex refuses %q: %w", sql, err)
	}
	got, err := scan(sql)
	if err != nil {
		return got, fmt.Errorf("scanner refuses %q, which concurrentIndex reads as %+v: %w", sql, want, err)
	}
	if got != want {
		return got, fmt.Errorf("scanner and concurrentIndex disagree on %q: scanner reads %+v, concurrentIndex reads %+v", sql, got, want)
	}
	return got, nil
}

func readsAlike(t *testing.T, sql string) concurrentStatement {
	t.Helper()
	got, err := scannerReadsAlike(sql, scanConcurrentIndex)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// scannerRefusesAlike requires concurrentIndex to refuse sql, and scan to refuse it with a refusal
// that says "non-transactional migration".
func scannerRefusesAlike(sql string, scan func(string) (concurrentStatement, error)) error {
	if got, err := concurrentIndex(sql); err == nil {
		return fmt.Errorf("concurrentIndex reads %q as %+v: want a refusal", sql, got)
	}
	got, err := scan(sql)
	if err == nil {
		return fmt.Errorf("scanner admits %q as %+v, which concurrentIndex refuses", sql, got)
	}
	if !strings.Contains(err.Error(), "non-transactional migration") {
		return fmt.Errorf("scanner refusal for %q does not say non-transactional migration: %w", sql, err)
	}
	return nil
}

// ExecNonTransactional reads a marked migration with the scanner, and Load reads it with
// libpg_query (concurrentIndex), so the scanner must read the same statement.
// For a build, dropOwnLeftover needs the same index
// name, schema and table: a name read otherwise than Postgres reads it would leave the leftover
// in place, or find another relation. Each marked migration of Dispatch's set is read by both,
// and so is each crafted row. The CREATE rows also assert their names explicitly: quoted
// identifiers, mixed-case unquoted names, byte-length boundaries, schema qualification and ONLY
// with and without parentheses; and whether the build is unique. The DROP rows compare acceptance
// and the Drop discriminator, not names. Controls alter each CREATE field, read a unique build as
// not unique, or refuse every DROP, and must fail this same equivalence comparison.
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
			got := readsAlike(t, marked(tc.sql)).Build
			if got.Idxname != tc.index || got.Relation.Schemaname != tc.schema || got.Relation.Relname != tc.table || got.Unique {
				t.Errorf("both readers read index %q on %q.%q, unique %t, want index %q on %q.%q, not unique", got.Idxname, got.Relation.Schemaname, got.Relation.Relname, got.Unique, tc.index, tc.schema, tc.table)
			}
		})
	}
	// A unique build: both readers read it alike, and read it as unique, which the runner's
	// leftover check and its report of a duplicate key read (dropOwnLeftover, uniqueBuildError).
	for _, tc := range []struct {
		name, sql            string
		index, schema, table string
	}{
		{"a unique build", "create unique index concurrently if not exists things_kind on things (kind)", "things_kind", "", "things"},
		{"a unique build of two columns, in capitals, on a schema's table", "CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS Events_Key_Project ON public.events (key, project_key)", "events_key_project", "public", "events"},
		{"a unique build with a comment between UNIQUE and INDEX", "create unique /* key */ index concurrently if not exists things_kind on only (things) (kind)", "things_kind", "", "things"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := readsAlike(t, marked(tc.sql)).Build
			if got.Idxname != tc.index || got.Relation.Schemaname != tc.schema || got.Relation.Relname != tc.table || !got.Unique {
				t.Errorf("both readers read index %q on %q.%q, unique %t, want index %q on %q.%q, unique", got.Idxname, got.Relation.Schemaname, got.Relation.Relname, got.Unique, tc.index, tc.schema, tc.table)
			}
		})
	}
	for name, sql := range map[string]string{
		"unqualified":                           "drop index concurrently if exists things_kind",
		"qualified":                             "drop index concurrently if exists public.things_kind",
		"catalog qualified":                     "drop index concurrently if exists catalog.public.things_kind",
		"quoted names":                          `drop index concurrently if exists "My Schema"."My ""Index"""`,
		"quoted punctuation":                    `drop index concurrently if exists "a.;--/*"."index,; cascade"`,
		"long unquoted name":                    "drop index concurrently if exists " + strings.Repeat("Schema", 16) + "." + strings.Repeat("Kind", 20),
		"long quoted UTF-8 name":                `drop index concurrently if exists "` + strings.Repeat("é", 40) + `"`,
		"explicit restrict":                     "drop index concurrently if exists things_kind restrict",
		"semicolon and a comment":               "drop index concurrently if exists things_kind; -- done\n",
		"with comments and mixed-case keywords": "DROP /* a /* nested */ comment */ Index -- a line\nConcurrently IF Exists \"My Schema\" . \"My \"\"Index\"\"\" ReStRiCt; -- done\n",
	} {
		t.Run("drop "+name, func(t *testing.T) {
			t.Parallel()
			readsAlike(t, marked(sql))
		})
	}
	t.Run("control: changed CREATE readings fail equivalence", func(t *testing.T) {
		t.Parallel()
		sql := marked(`create index concurrently if not exists "Things Kind" on "My Schema"."My Table" (kind)`)
		// Both readers admit sql alike, so an error below can only be the disagreement each change makes.
		readsAlike(t, sql)
		for name, change := range map[string]func(*concurrentStatement){
			"index name": func(s *concurrentStatement) { s.Build.Idxname = "another_index" },
			"schema":     func(s *concurrentStatement) { s.Build.Relation.Schemaname = "another_schema" },
			"table":      func(s *concurrentStatement) { s.Build.Relation.Relname = "another_table" },
			"concurrent": func(s *concurrentStatement) { s.Build.Concurrent = false },
			"idempotent": func(s *concurrentStatement) { s.Build.IfNotExists = false },
			"unique":     func(s *concurrentStatement) { s.Build.Unique = true },
			"drop":       func(s *concurrentStatement) { s.Drop = true },
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				scan := func(sql string) (concurrentStatement, error) {
					got, err := scanConcurrentIndex(sql)
					if err == nil {
						change(&got)
					}
					return got, err
				}
				if _, err := scannerReadsAlike(sql, scan); err == nil {
					t.Fatalf("changed %s: equivalence passed, want differing readings detected", name)
				}
			})
		}
	})
	t.Run("control: a unique build read as not unique fails equivalence", func(t *testing.T) {
		t.Parallel()
		sql := marked("create unique index concurrently if not exists things_kind on things (kind)")
		// Both readers admit sql alike, so an error below can only be the disagreement the change makes.
		readsAlike(t, sql)
		scan := func(sql string) (concurrentStatement, error) {
			got, err := scanConcurrentIndex(sql)
			if err == nil {
				got.Build.Unique = false
			}
			return got, err
		}
		if _, err := scannerReadsAlike(sql, scan); err == nil {
			t.Fatal("a unique build read as not unique: equivalence passed, want differing readings detected")
		}
	})
	t.Run("control: refusing every DROP fails equivalence", func(t *testing.T) {
		t.Parallel()
		refused := errors.New("control refuses every DROP")
		scan := func(sql string) (concurrentStatement, error) {
			got, err := scanConcurrentIndex(sql)
			if err == nil && got.Drop {
				return got, refused
			}
			return got, err
		}
		_, err := scannerReadsAlike(marked(`drop index concurrently if exists "My Schema"."My Index" restrict;`), scan)
		if !errors.Is(err, refused) {
			t.Fatalf("DROP-refusing control: equivalence error = %v, want the scanner's refusal detected", err)
		}
	})
}

// Each shape below, concurrentIndex refuses and the scanner refuses too, before
// ExecNonTransactional runs anything of it, with the words its callers and
// TestExecNonTransactionalRefusesWhatLoadRefuses read: a unique build without CONCURRENTLY, a
// build without CONCURRENTLY, without IF NOT EXISTS or without a name, an unsafe DROP, two
// statements, and other statement kinds. A build's fault after its head, such as a missing column
// list, passes the scanner and Postgres refuses it when it runs. DROP has no unread tail.
// Controls that admit unsafe DROPs must fail the same refusal comparison.
func TestTheScannerRefusesEachShapeConcurrentIndexRefuses(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"a unique build without concurrently":     "create unique index if not exists things_kind on things (kind)",
		"a unique build without if not exists":    "CREATE UNIQUE INDEX CONCURRENTLY things_kind ON things (kind)",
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
		"a drop with no name":                     "drop index concurrently if exists",
		"a drop with an empty quoted name":        `drop index concurrently if exists ""`,
		"a drop with an empty quoted schema":      `drop index concurrently if exists "".things_kind`,
		"a drop with an unterminated name":        `drop index concurrently if exists "things_kind`,
		"a drop with an unterminated name part":   `drop index concurrently if exists public."things_kind`,
		"a drop with no name after its dot":       "drop index concurrently if exists public.",
		"a drop with two restrict clauses":        "drop index concurrently if exists things_kind restrict restrict",
		"a drop with a quoted restrict clause":    `drop index concurrently if exists things_kind "restrict"`,
		"a drop without concurrently":             "drop index if exists things_kind",
		"a drop without if exists":                "drop index concurrently things_kind",
		"a drop with cascade":                     "drop index concurrently if exists public.things_kind cascade",
		"a drop of two indexes":                   `drop index concurrently if exists "My Schema"."My Index", other`,
		"a drop of another object":                "drop table if exists things_kind",
		"a drop and another statement":            "drop index concurrently if exists things_kind; select 1",
	}
	for name, sql := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			text := marked(sql)
			if err := scannerRefusesAlike(text, scanConcurrentIndex); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("control: admitting an unsafe DROP fails refusal", func(t *testing.T) {
		t.Parallel()
		admit := func(string) (concurrentStatement, error) {
			return concurrentStatement{Drop: true}, nil
		}
		for _, name := range []string{"a drop of two indexes", "a drop with cascade", "a drop without concurrently"} {
			text := marked(cases[name])
			// The real scanner passes first, so concurrentIndex's refusal of text is established.
			if err := scannerRefusesAlike(text, scanConcurrentIndex); err != nil {
				t.Fatal(err)
			}
			if err := scannerRefusesAlike(text, admit); err == nil || !strings.Contains(err.Error(), "scanner admits") {
				t.Fatalf("%s: DROP-admitting control: refusal error = %v, want the scanner's admission detected", name, err)
			}
		}
	})
}
