//go:build !race && testhooks

package issues_test

import (
	"fmt"
	"io/fs"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	var dynamicInventory []string
	bridgeInABaseline := false
	type migration struct{ name, sql string }
	var suspects []migration
	var texts []string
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
		for i, write := range report.writes {
			if !write.held {
				t.Logf("migration %s: %s: no column it sets is one a tuple projects", name, write.clause)
				continue
			}
			if repeatsTheBridgesWrite(suspect.sql, report.writes, i) {
				bridgeInABaseline = true
				continue
			}
			writes = append(writes, name+": "+write.clause)
		}
		statements := unresolvedDynamicSQL(migrationsReadByHand[name], suspect.sql, report)
		for i, unresolved := range statements {
			if changesRolesOfARequest(name, suspect.sql, statements, i) {
				dynamicInventory = append(dynamicInventory, fmt.Sprintf("%s: rights and policies of dispatch_open (%s)", name, unresolved))
				continue
			}
			t.Errorf("migration %s holds unresolved dynamic SQL: %s", name, unresolved)
		}
	}
	if bridgeInABaseline && len(writes) == 0 {
		writes = append(writes, bridgeProjectionWrites["migration"]...)
	}
	requireOnlyTheBridgeWritesAProjection(t, "migration", writes)
	if read == 0 || upCount == 0 || downCount == 0 {
		t.Fatalf("incomplete migration inventory: read=%d up=%d down=%d", read, upCount, downCount)
	}
	t.Logf("%d migrations read (%d up, %d down), %d of them parsed, %d dynamic DDL commands verified and accounted for:\n  %s",
		read, upCount, downCount, len(suspects), len(dynamicInventory), strings.Join(dynamicInventory, "\n  "))
}
