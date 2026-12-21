package store

import (
	"fmt"
	"io/fs"
	"path"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// unclassifiedAlters names each alter table subcommand of set's forward migrations (set laid out as
// the embedded one, its files under migrations/) that the statement reader reads as
// pgmigrate.UnclassifiedAlter, with its file and its words, and each file the reader refuses: the
// guard refuses such a subcommand on a large table, so none reaches it unread.
func unclassifiedAlters(set fs.FS) []string {
	names, err := fs.Glob(set, "migrations/*.up.sql")
	if err != nil {
		return []string{err.Error()}
	}
	var entries []string
	for _, name := range names {
		text, err := fs.ReadFile(set, name)
		if err != nil {
			entries = append(entries, fmt.Sprintf("%s: %v", path.Base(name), err))
			continue
		}
		statements, err := pgmigrate.ReadStatements(string(text))
		if err != nil {
			entries = append(entries, fmt.Sprintf("%s: the reader refuses it: %v", path.Base(name), err))
			continue
		}
		for _, st := range statements {
			if alter, ok := st.(pgmigrate.UnclassifiedAlter); ok {
				entries = append(entries, path.Base(name)+": "+alter.Words)
			}
		}
	}
	return entries
}

// Every alter table subcommand of the embedded set reads as a kind the guard judges, so the guard's
// fail-closed refusal of a subcommand it does not know never meets one first on a deployed
// database. A set with a migration added that sets a table's tablespace, which the reader does not
// classify, gives one entry naming the file and the subcommand.
func TestEveryAlterTableSubcommandOfTheEmbeddedSetIsClassified(t *testing.T) {
	t.Parallel()
	if entries := unclassifiedAlters(migrationFiles); len(entries) != 0 {
		t.Fatalf("alter table subcommands the reader does not classify, each to be classified in pgmigrate's reader with its test:\n%s", strings.Join(entries, "\n"))
	}
	t.Run("the embedded set and an added set tablespace", func(t *testing.T) {
		t.Parallel()
		const added = "99999999999999_issues_tablespace.up.sql"
		set := migrationSubset(t, migrationFiles, func(int) bool { return true })
		set["migrations/"+added] = &fstest.MapFile{Data: []byte("alter table issues set tablespace pg_default;\n")}
		entries := unclassifiedAlters(set)
		if len(entries) != 1 || !strings.HasPrefix(entries[0], added+": ") || !strings.Contains(entries[0], "set tablespace") {
			t.Fatalf("entries %q; want one naming %s and set tablespace", entries, added)
		}
	})
}
