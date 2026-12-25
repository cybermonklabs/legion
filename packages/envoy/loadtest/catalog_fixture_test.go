package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

var catalogTestNow = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

func catalogTestTable(schema, name string, bytes, inserts, updates, deletes int64) catalogSnapshotTable {
	return catalogSnapshotTable{Schema: schema, Name: name, Bytes: bytes, Inserts: inserts, Updates: updates, Deletes: deletes,
		Columns: []catalogSnapshotColumn{{Name: "id", Type: "bigint", NotNull: true}}}
}

func catalogTestRead(name string, tables ...catalogSnapshotTable) catalogSnapshotDatabase {
	return catalogSnapshotDatabase{Name: name, State: catalogStateRead, Tables: tables}
}

func catalogTestUnreadable(name, reason string) catalogSnapshotDatabase {
	return catalogSnapshotDatabase{Name: name, State: catalogStateNotReadable, Reason: reason}
}

func catalogTestSnapshot(at time.Time, databases ...catalogSnapshotDatabase) catalogSnapshot {
	return catalogSnapshot{StartedAt: at.UTC(), Complete: true, Databases: databases}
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
		if err := os.WriteFile(filepath.Join(dir, catalogTestFileName(s.StartedAt)), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}
