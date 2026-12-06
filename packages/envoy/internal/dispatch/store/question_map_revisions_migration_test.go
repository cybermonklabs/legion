package store

import (
	"context"
	"io/fs"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// OpenLatestMigratedTestStore returns a store on a fresh database carrying every embedded
// migration, cloned from the package's template cache. External store_test tests call this
// because package store's TestMain manages migratedTemplates rather than storetest.Main.
func OpenLatestMigratedTestStore(t *testing.T) *Store {
	t.Helper()
	entries, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("read embedded migrations: %v", err)
	}
	latest := 0
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".up.sql") {
			continue
		}
		digits, _, _ := strings.Cut(entry.Name(), "_")
		number, err := strconv.Atoi(digits)
		if err != nil {
			t.Fatalf("%s: %v", entry.Name(), err)
		}
		if number > latest {
			latest = number
		}
	}
	if latest == 0 {
		t.Fatal("no embedded up migration found")
	}
	return openMigratedTestStore(t, latest)
}

// The question-map revisions migration creates four new tables, their indexes, plpgsql functions
// and triggers on nine existing tables, replaces the body of one plpgsql function, and reads or
// rewrites no stored row. With TableLimit at one byte, every touched existing table is above the
// limit, yet the census admits the migration by its statement kinds and counts 0; adding one DML
// statement (`insert … select` from asks) voids the exemption and is refused on size.
func TestCensusExemptsTheQuestionMapRevisionsFromTheTableLimit(t *testing.T) {
	t.Parallel()
	entries, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("read embedded migrations: %v", err)
	}
	var targetVersion int
	var targetUp string
	var versions []int
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".up.sql") {
			continue
		}
		digits, _, _ := strings.Cut(name, "_")
		number, err := strconv.Atoi(digits)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		versions = append(versions, number)
		if strings.HasSuffix(name, "_question_map_revisions.up.sql") {
			targetVersion = number
			targetUp = name
		}
	}
	if targetVersion == 0 {
		t.Fatal("no embedded *_question_map_revisions.up.sql migration found")
	}
	beforeVersion := 0
	for _, v := range versions {
		if v < targetVersion && v > beforeVersion {
			beforeVersion = v
		}
	}
	if beforeVersion == 0 {
		t.Fatalf("no embedded migration precedes %d", targetVersion)
	}

	database := openMigratedTestStore(t, beforeVersion)
	set := migrationsThrough(t, targetVersion)
	report, err := census(context.Background(), database.Pool.Config().ConnString(), set, pgmigrate.CensusOptions{TableLimit: 1})
	if err != nil {
		t.Fatalf("census: %v", err)
	}
	if report.Refused() {
		t.Errorf("the question-map revisions migration was refused: %v", refusals(report))
	}
	if len(report.Pending) != 1 || report.Pending[0].Migration.Version != targetVersion {
		t.Fatalf("pending = %+v, want %s alone", report.Pending, targetUp)
	}
	pending := report.Pending[0]
	if pending.Count == nil || *pending.Count != 0 {
		t.Errorf("census count = %v, want 0", pending.Count)
	}
	const wantExemption = "set and create table and create index and create function and create trigger"
	if pending.TableSizeExemption != wantExemption {
		t.Errorf("TableSizeExemption = %q, want %q", pending.TableSizeExemption, wantExemption)
	}
	if out := reportText(report); !strings.Contains(out, "touches artifact_versions: ") ||
		!strings.Contains(out, "from which the migration is exempt because its statements are only "+wantExemption) {
		t.Errorf("report:\n%s", out)
	}

	// Negative control: adding one `insert … select` from asks voids the catalog-only exemption,
	// so the census refuses the migration on size.
	withDML := migrationsThrough(t, targetVersion)
	orig := withDML["migrations/"+targetUp]
	mutated := append([]byte(nil), orig.Data...)
	mutated = append(mutated, []byte("\ninsert into question_document_revisions (artifact_id, weight) select block_artifact_id, 1 from asks where block_artifact_id is not null;\n")...)
	withDML["migrations/"+targetUp] = &fstest.MapFile{Data: mutated}
	control, err := census(context.Background(), database.Pool.Config().ConnString(), withDML, pgmigrate.CensusOptions{TableLimit: 1})
	if err != nil {
		t.Fatalf("negative control census: %v", err)
	}
	if !control.Refused() {
		t.Fatalf("negative control with insert…select was not refused; report:\n%s", reportText(control))
	}
	if len(control.Pending) != 1 {
		t.Errorf("negative control pending = %d migrations (%+v), want %s alone", len(control.Pending), control.Pending, targetUp)
	} else if control.Pending[0].TableSizeExemption != "" {
		t.Errorf("negative control TableSizeExemption = %q, want empty", control.Pending[0].TableSizeExemption)
	}
	if got := strings.Join(refusals(control), "\n"); !strings.Contains(got, "above the ") {
		t.Errorf("negative control refusals = %q, want a table-size refusal", got)
	}
}

// questionMapTriggeredTables are the nine tables the question-map revisions migration puts a
// trigger on, in the alphabetical order it creates the triggers in.
var questionMapTriggeredTables = []string{
	"artifact_versions", "artifacts", "asks", "comments", "document_blocks",
	"graph_nodes", "graph_tuples", "project_access", "projects",
}

// questionMapRevisionsUp is the text of the question-map revisions migration, found by its name.
func questionMapRevisionsUp(t *testing.T) string {
	t.Helper()
	entries, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("read embedded migrations: %v", err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), "_question_map_revisions.up.sql") {
			sql, err := migrationFiles.ReadFile("migrations/" + entry.Name())
			if err != nil {
				t.Fatalf("read %s: %v", entry.Name(), err)
			}
			return string(sql)
		}
	}
	t.Fatal("no embedded *_question_map_revisions.up.sql migration found")
	return ""
}

// The migration locks the nine tables that carry its triggers, and names its own four tables for
// their indexes, and no other table. messages is not among them: the first text of the migration
// created two triggers on messages, and each `create trigger` there waited on every open writer of
// messages, so the release's migration run stopped behind the old release's writes. The migration
// moves messages' revisions through the body of messages_search_items_queue(), which it replaces
// with no lock on messages.
func TestTheQuestionMapRevisionsMigrationTouchesOnlyWhatItMustLock(t *testing.T) {
	t.Parallel()
	want := append(slices.Clone(questionMapTriggeredTables),
		"question_document_revisions", "question_owner_revisions", "question_project_revisions", "question_version_revisions")
	if touched := pgmigrate.TouchedTables(questionMapRevisionsUp(t)); !slices.Equal(touched, want) {
		t.Fatalf("the migration touches %v, want %v", touched, want)
	}
}

// The migration creates its triggers in the alphabetical order of their tables, so that it takes
// its nine locks in one order, and two migrations written to the rule cannot each hold a lock the
// other waits for. The order is the migration's own claim about itself, and this holds the file
// to it.
func TestTheQuestionMapRevisionTriggersLockTheirTablesInOneOrder(t *testing.T) {
	t.Parallel()
	var tables []string
	for _, match := range regexp.MustCompile(`(?m)^create trigger \w+ after [^;]*? on (\w+)\s`).FindAllStringSubmatch(questionMapRevisionsUp(t), -1) {
		tables = append(tables, match[1])
	}
	if !slices.IsSorted(tables) {
		t.Fatalf("the migration creates its triggers on %v, which is not the alphabetical order of their tables", tables)
	}
	if distinct := slices.Compact(slices.Clone(tables)); !slices.Equal(distinct, questionMapTriggeredTables) {
		t.Fatalf("the migration creates triggers on %v, want %v", distinct, questionMapTriggeredTables)
	}
}
