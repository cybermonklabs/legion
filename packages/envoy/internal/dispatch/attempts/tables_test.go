package attempts_test

import (
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var (
	writesAnAttempt = regexp.MustCompile(`(?i)\b(?:insert\s+into|update|delete\s+from|merge\s+into)\s+(?:only\s+)?(?:public\.)?(?:comment_deliveries|delivery_intents|kept_delivery_expiries)\b`)
	namesAnOldTable = regexp.MustCompile(`\b(?:delivery_intents|kept_delivery_expiries)`)
	// buildsItsTable matches a write that takes the name of its table from a variable, where writesAnAttempt finds no name.
	buildsItsTable = regexp.MustCompile(`(?i)\b(?:insert\s+into|update|delete\s+from|merge\s+into)\s+(?:only\s+)?(?:(?:public\.)?[\x60"]\s*\+\s*[a-z]|public\.%)`)

	// writersOutside are the files outside this package that write an attempt or one of the old tables.
	writersOutside = []string{
		"internal/dispatch/store/attempt_sends_copy.go",
		// It gives the attempts of an old message's comment who wrote their errors.
		"internal/dispatch/store/moved_post_writers.go",
		// It gives each older attempt that reached its session the time at which it did.
		"internal/dispatch/store/person_nodes_fill.go",
	}

	// keyFill are the files of the key fill, which writes the access keys of an attempt without its lock.
	// TestTheKeyFillWritesOnlyTheKeysOfAnAttempt holds it to keyFillColumns.
	keyFill = []string{
		"internal/dispatch/store/key_fill.go",
		"internal/dispatch/store/row_keys.go",
	}

	// buildersOfOtherTables are the other files of Dispatch that write a table whose name a variable holds.
	buildersOfOtherTables = []string{
		// The comparison of two builds repeats the writes of one database in its copy.
		"cmd/dispatch-side-by-side/replay.go",
		// These write no attempt.
		"internal/dispatch/refs/item_blocks.go",
		"internal/dispatch/refs/rebuild.go",
		"internal/dispatch/refs/refs.go",
		"internal/dispatch/store/cmd/baseline/cut.go",
		"internal/dispatch/store/meaning_vectors_partitions.go",
		"internal/dispatch/store/meaning_vectors_private.go",
		"internal/dispatch/store/row_security_issue_names.go",
		"internal/dispatch/store/row_security_propagation.go",
		"internal/dispatch/store/store.go",
	}

	// namersOfTheOldTables are the program's files that still name one of the tables that the attempt's row replaced.
	namersOfTheOldTables = []string{
		"cmd/dispatch-side-by-side/db.go",
		"internal/dispatch/store/attempt_sends_copy.go",
		// Row security keeps the rules of a table for as long as the table exists, and its generated lists follow them.
		"internal/dispatch/store/row_security_classes.go",
		"internal/dispatch/store/row_security_content.go",
		"internal/dispatch/store/row_security_insert_pass.go",
		"internal/dispatch/store/row_security_one_plan.go",
		"internal/dispatch/store/row_security_stamp.go",
		"internal/dispatch/store/sqlfunctions_generated.go",
	}
)

func TestOnlyAttemptsWritesItsTables(t *testing.T) {
	t.Parallel()
	matchesExactly(t, "writes an attempt or its old tables outside internal/dispatch/attempts", writersOutside,
		func(name string, text []byte) bool {
			return path.Dir(name) != "internal/dispatch/attempts" && writesAnAttempt.Match(text)
		})
}

func TestEachWriteOfABuiltTableNameIsKnown(t *testing.T) {
	t.Parallel()
	matchesExactly(t, "builds the name of a table that it writes", slices.Concat(keyFill, buildersOfOtherTables),
		func(name string, text []byte) bool {
			ofDispatch := strings.HasPrefix(name, "internal/dispatch/") || strings.HasPrefix(name, "cmd/dispatch")
			return ofDispatch && path.Dir(name) != "internal/dispatch/attempts" && buildsItsTable.Match(text)
		})
}

func TestNoProgramNamesTheOldTables(t *testing.T) {
	t.Parallel()
	matchesExactly(t, "names delivery_intents or kept_delivery_expiries", namersOfTheOldTables,
		func(_ string, text []byte) bool { return namesAnOldTable.Match(text) })
}

func matchesExactly(t *testing.T, what string, listed []string, matches func(name string, text []byte) bool) {
	t.Helper()
	programs := programFiles(t)
	for _, name := range slices.Sorted(maps.Keys(programs)) {
		switch found := matches(name, programs[name]); {
		case found && !slices.Contains(listed, name):
			t.Errorf("%s %s", name, what)
		case !found && slices.Contains(listed, name):
			t.Errorf("%s no longer %s: take it out of the list", name, what)
		}
	}
	for _, name := range listed {
		if programs[name] == nil {
			t.Errorf("%s is no file of the program: take it out of the list", name)
		}
	}
}

// programFiles are the Go files of packages/envoy that the server or one of its commands is built from, and the SQL that
// those embed. The migrations are not among them: they make the tables and the triggers between them.
func programFiles(t *testing.T) map[string][]byte {
	t.Helper()
	const root = "../../.."
	files := map[string][]byte{}
	if err := filepath.WalkDir(root, func(at string, found fs.DirEntry, err error) error {
		program := strings.HasSuffix(at, ".go") && !strings.HasSuffix(at, "_test.go") ||
			strings.HasSuffix(at, ".sql") && path.Base(path.Dir(filepath.ToSlash(at))) != "migrations"
		if err != nil || found.IsDir() || !program {
			return err
		}
		name, err := filepath.Rel(root, at)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(name)], err = os.ReadFile(at)
		return err
	}); err != nil {
		t.Fatalf("read the sources of packages/envoy: %v", err)
	}
	maps.DeleteFunc(files, func(name string, _ []byte) bool { return servesTests(name) })
	if len(files) < 1000 {
		t.Fatalf("read only %d sources of packages/envoy", len(files))
	}
	return files
}

func servesTests(name string) bool {
	return slices.ContainsFunc(strings.Split(path.Dir(name), "/"), func(directory string) bool {
		return directory == "apitest" || directory == "storetest" || directory == "refstest" || directory == "testdata"
	})
}
