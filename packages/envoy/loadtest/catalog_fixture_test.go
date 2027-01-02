package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

var catalogTestNow = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

const (
	catalogTestRunMs      = 85.5
	catalogTestDatabaseMs = 12.5
	catalogTestRunFor     = 30 * time.Second
)

func catalogTestRelation(schema, name string, size, inserts, updates, deletes int64) catalogSnapshotRelation {
	return catalogSnapshotRelation{Schema: schema, Name: name, Kind: catalogKindTable, Size: new(size), Inserts: new(inserts), Updates: new(updates), Deletes: new(deletes),
		Columns: []catalogSnapshotColumn{{Name: "id", Type: "bigint", NotNull: true}}}
}

func catalogTestIndex(schema, name, table string, size int64, definition string) catalogSnapshotIndex {
	return catalogSnapshotIndex{Schema: schema, Name: name, Table: table, Size: new(size), Definition: definition}
}

func catalogTestConstraint(schema, name, table, definition string) catalogSnapshotConstraint {
	return catalogSnapshotConstraint{Schema: schema, Name: name, Table: table, Definition: definition}
}

func catalogTestRead(name string, relations ...catalogSnapshotRelation) catalogSnapshotDatabase {
	return catalogSnapshotDatabase{Name: name, State: catalogStateRead, Size: new(int64(1 << 20)), StatementMs: new(catalogTestDatabaseMs), Relations: relations}
}

func catalogTestUnreadable(name, reason string) catalogSnapshotDatabase {
	return catalogSnapshotDatabase{Name: name, State: catalogStateNotReadable, Reason: reason}
}

func catalogTestMissed(name, reason string) catalogSnapshotDatabase {
	return catalogSnapshotDatabase{Name: name, State: catalogStateMissed, Reason: reason}
}

func catalogTestSnapshot(at time.Time, databases ...catalogSnapshotDatabase) catalogSnapshot {
	return catalogSnapshot{Started: at.UTC(), Ended: new(at.UTC().Add(catalogTestRunFor)), Complete: true, StatementMs: new(catalogTestRunMs), Databases: databases}
}

func catalogTestFileName(at time.Time) string { return at.UTC().Format(time.RFC3339) + ".json" }

func writeCatalogTestSnapshots(t *testing.T, dir string, snapshots ...catalogSnapshot) string {
	t.Helper()
	if dir == "" {
		dir = t.TempDir()
	}
	for _, s := range snapshots {
		b, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, catalogTestFileName(s.Started)), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}
