package store

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

// readOlderMigrations parses a file of `#` comments and `<file name> <sha256 hex>` lines into a
// map from file name to lowercase SHA-256 hex digest.
func readOlderMigrations(t *testing.T, path string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	older := map[string]string{}
	for lineNo, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			t.Fatalf("%s:%d: expected `<file name> <sha256 hex>`, got %q", path, lineNo+1, line)
		}
		name, sum := fields[0], fields[1]
		if _, dup := older[name]; dup {
			t.Fatalf("%s:%d: duplicate entry for %s", path, lineNo+1, name)
		}
		older[name] = sum
	}
	return older
}

func olderFixtureKeeps(m pgmigrate.Migration, older, olderBodies map[string]string) bool {
	oldSum, ok := older[m.Name]
	oldIdentity := pgmigrate.Identity{Name: m.Name, Checksum: oldSum}
	return ok && (oldIdentity == m.Identity() || slices.Contains(m.Replaces, oldIdentity)) &&
		migrationBodyChecksum(m.SQL) == olderBodies[m.Name]
}

func migrationBodyChecksum(text string) string {
	const sqlSpace = " \t\r\v\f"
	var directives strings.Builder
	for text != "" {
		line, rest, newline := strings.Cut(text, "\n")
		if cr := strings.IndexByte(line, '\r'); cr >= 0 && cr < len(line)-1 {
			break
		}
		trimmed := strings.Trim(line, sqlSpace)
		if trimmed != "" && !strings.HasPrefix(trimmed, "--") {
			break
		}
		if strings.HasPrefix(strings.Trim(strings.TrimPrefix(trimmed, "--"), sqlSpace), "pgmigrate:") {
			directives.WriteString(line)
			if newline {
				directives.WriteByte('\n')
			}
		}
		text = rest
	}
	if directives.Len() == 0 {
		return pgmigrate.Checksum([]byte(text))
	}
	directives.WriteString(text)
	return pgmigrate.Checksum([]byte(directives.String()))
}

func TestMigrationLockFixtureKeepsSQLChangesPending(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name string
		old  string
		now  func(accepting string) string
		kept bool
	}{
		{
			name: "20260101000001_unchanged.up.sql",
			old:  "-- Creates the table.\ncreate table unchanged (id int);\n",
			now:  func(string) string { return "-- Creates the table.\ncreate table unchanged (id int);\n" },
			kept: true,
		},
		{
			name: "20260101000002_header_edit.up.sql",
			old:  "-- Creates the table.\ncreate table header_edit (id int);\n",
			now: func(accepting string) string {
				return "\n-- Creates the table the reader reads.\n" + accepting + "\ncreate table header_edit (id int);\n"
			},
			kept: true,
		},
		{
			name: "20260101000003_wrong_identity.up.sql",
			old:  "-- Creates the table.\ncreate table wrong_identity (id int);\n",
			now: func(string) string {
				return "-- Creates the table the reader reads.\n" +
					"-- replaces: 20260101000003_wrong_identity.up.sql sha256:" + pgmigrate.Checksum([]byte("another text")) + "\n" +
					"create table wrong_identity (id int);\n"
			},
		},
		{
			name: "20260101000004_rewrite.up.sql",
			old:  "create table rewrite (id int);\n",
			now:  func(accepting string) string { return accepting + "create table rewrite (id bigint);\n" },
		},
		{
			name: "20260101000005_inner_comment.up.sql",
			old:  "create table inner_comment (\n  id int -- the key\n);\n",
			now: func(accepting string) string {
				return accepting + "create table inner_comment (\n  id int -- the row's key\n);\n"
			},
		},
		{
			name: "20260101000006_dollar_quote.up.sql",
			old:  "select $x$-- old$x$;",
			now:  func(accepting string) string { return accepting + "select $x$-- new$x$;" },
		},
		{
			name: "20260101000007_string_space.up.sql",
			old:  "select 'a b';",
			now:  func(accepting string) string { return accepting + "select 'a  b';" },
		},
		{
			name: "20260101000008_identifier_space.up.sql",
			old:  `create table "a b" (id int);`,
			now:  func(accepting string) string { return accepting + `create table "a  b" (id int);` },
		},
		{
			name: "20260101000009_directive_added.up.sql",
			old:  "create index concurrently x on y(z);",
			now: func(accepting string) string {
				return "-- pgmigrate:non-transactional\n" + accepting + "create index concurrently x on y(z);"
			},
		},
		{
			name: "20260101000010_directive_header_edit.up.sql",
			old:  "-- pgmigrate:non-transactional\n-- Builds the index.\ncreate index concurrently x on y(z);",
			now: func(accepting string) string {
				return "-- pgmigrate:non-transactional\n-- Builds the index the reader needs.\n" + accepting +
					"create index concurrently x on y(z);"
			},
			kept: true,
		},
		{
			name: "20260101000011_new_version.up.sql",
			now:  func(string) string { return "create table new_version (id int);\n" },
		},
		{
			name: "20260101000012_wrong_name.up.sql",
			old:  "create table wrong_name (id int);\n",
			now: func(accepting string) string {
				return strings.Replace(accepting, "_wrong_name.up.sql", "_other_name.up.sql", 1) +
					"create table wrong_name (id int);\n"
			},
		},
		{
			name: "20260101000013_cr_header_sql.up.sql",
			old:  "select 1;\n",
			now: func(accepting string) string {
				return accepting + "-- header\ralter table projects add column example text;\nselect 1;\n"
			},
		},
		{
			name: "20260101000014_crlf_header_edit.up.sql",
			old:  "-- Original header.\r\nselect 1;\n",
			now: func(accepting string) string {
				return accepting + "\r\n-- Edited header.\r\nselect 1;\n"
			},
			kept: true,
		},
	}

	files := fstest.MapFS{}
	older := map[string]string{}
	olderBodies := map[string]string{}
	kept := map[string]bool{}
	for _, row := range rows {
		oldIdentity := pgmigrate.Identity{Name: row.name, Checksum: pgmigrate.Checksum([]byte(row.old))}
		files["migrations/"+row.name] = &fstest.MapFile{Data: []byte(row.now("-- replaces: " + oldIdentity.String() + "\n"))}
		if row.old != "" {
			older[row.name] = oldIdentity.Checksum
			olderBodies[row.name] = migrationBodyChecksum(row.old)
		}
		kept[row.name] = row.kept
	}
	migrations, err := pgmigrate.LoadBuilt(files, "migrations")
	if err != nil {
		t.Fatalf("load the edited files: %v", err)
	}
	if len(migrations) != len(rows) {
		t.Fatalf("loaded %d migrations of %d files", len(migrations), len(rows))
	}
	for _, m := range migrations {
		if got := olderFixtureKeeps(m, older, olderBodies); got != kept[m.Name] {
			t.Errorf("the fixture keeps %s: %v, want %v", m.Name, got, kept[m.Name])
		}
	}
}

// droppedConcurrentIndex reads the index a marked migration's DROP INDEX CONCURRENTLY names.
var droppedConcurrentIndex = regexp.MustCompile(`(?is)\bdrop\s+index\s+concurrently\s+if\s+exists\s+([\w."]+)`)
