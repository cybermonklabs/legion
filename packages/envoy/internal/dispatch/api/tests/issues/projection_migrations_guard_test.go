//go:build !race && testhooks

package issues_test

import (
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate/pgmigratetest"
)

func TestNoMigrationWritesAProjectedTable(t *testing.T) {
	t.Parallel()
	migrations := store.Migrations()
	entries, err := fs.ReadDir(migrations, "migrations")
	if err != nil {
		t.Fatalf("read the migrations: %v", err)
	}
	var writes []string
	read, upCount, downCount := 0, 0, 0
	expectedDynamic := []string{
		"20261221081301_text_trees_legacy_validate.down.sql: alter table public.text_trees add constraint text_trees_legacy_versions %s not valid",
		"20261221081302_text_trees_partitioned.down.sql: alter table public.text_trees add constraint text_trees_legacy_versions %s",
		"20261221081302_text_trees_partitioned.down.sql: drop table public.%I",
	}
	var actualDynamic []string
	var dynamicInventory []string
	type migration struct{ name, sql string }
	var suspects []migration
	var texts []string
	searchBodies := map[string]string{}
	for _, entry := range entries {
		if entry.IsDir() {
			t.Errorf("unexpected subdirectory in migrations: %s", entry.Name())
			continue
		}
		if !strings.HasSuffix(entry.Name(), ".sql") {
			t.Errorf("unexpected non-SQL file in migrations: %s", entry.Name())
			continue
		}
		body, err := fs.ReadFile(migrations, "migrations/"+entry.Name())
		if err != nil {
			t.Fatalf("read migration %s: %v", entry.Name(), err)
		}
		if strings.TrimSpace(string(body)) == "" {
			t.Errorf("migration %s is empty", entry.Name())
		}
		read++
		if strings.HasSuffix(entry.Name(), ".up.sql") {
			upCount++
		} else if strings.HasSuffix(entry.Name(), ".down.sql") {
			downCount++
		}
		if slices.Contains(searchReadFiles, entry.Name()) {
			maps.Copy(searchBodies, functionBodies(string(body)))
		}
		if couldWriteAProjection(string(body)) {
			suspects = append(suspects, migration{entry.Name(), string(body)})
			texts = append(texts, string(body))
		}
	}
	inspect := inspectEachSQL(t, texts)
	for _, suspect := range suspects {
		name := suspect.name
		report, err := inspect(suspect.sql)
		if err != nil {
			t.Errorf("migration %s failed PostgreSQL parse: %v", name, err)
			continue
		}
		for _, write := range report.writes {
			if !write.held {
				t.Logf("migration %s: %s: no column it sets is one a tuple projects", name, write.clause)
				continue
			}
			writes = append(writes, name+": "+write.clause)
		}
		for _, dyn := range report.dynamicResolved {
			dynamicInventory = append(dynamicInventory, fmt.Sprintf("%s: %s (%s; %s)", name, dyn.kind, dyn.command, dyn.operand))
			actualDynamic = append(actualDynamic, name+": "+dyn.command)
		}
		for _, unresolved := range unresolvedDynamicSQL(migrationsReadByHand[name], suspect.sql, report) {
			if name == openRoleFile && openRoleRuns(suspect.sql, unresolved) {
				dynamicInventory = append(dynamicInventory, fmt.Sprintf("%s: rights and policies of dispatch_open (%s)", name, unresolved))
				continue
			}
			if slices.Contains(searchReadFiles, name) && runsJudgedSearchRead(unresolved, searchBodies) {
				dynamicInventory = append(dynamicInventory, fmt.Sprintf("%s: a select of keyword search from search_items (%s)", name, unresolved))
				continue
			}
			t.Errorf("migration %s holds unresolved dynamic SQL: %s", name, unresolved)
		}
	}
	requireOnlyTheBridgeWritesAProjection(t, "migration", writes)
	if read == 0 || upCount == 0 || downCount == 0 {
		t.Fatalf("incomplete migration inventory: read=%d up=%d down=%d", read, upCount, downCount)
	}
	loaded, err := store.EmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	expectedDynamic = slices.DeleteFunc(expectedDynamic, func(site string) bool {
		file, _, _ := strings.Cut(site, ": ")
		return pgmigratetest.CoveredAndGone(loaded, file)
	})
	slices.Sort(actualDynamic)
	if !slices.Equal(actualDynamic, expectedDynamic) {
		t.Errorf("dynamic migration commands = %v, want the verified DDL sites %v", actualDynamic, expectedDynamic)
	}
	t.Logf("%d migrations read (%d up, %d down), %d of them parsed, %d dynamic DDL commands verified and accounted for:\n  %s",
		read, upCount, downCount, len(suspects), len(dynamicInventory), strings.Join(dynamicInventory, "\n  "))
}
