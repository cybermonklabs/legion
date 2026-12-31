package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestARecordOfMadeUpRowsAimsWritesAtEveryEventAndStartsALoad(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "SEED", 1)
	last := time.Date(2026, 12, 31, 10, 30, 0, 0, time.UTC)
	const event = "loadtest.fixture"
	for i, at := range []time.Time{last.Add(-90 * 24 * time.Hour), last.Add(-25 * time.Hour), last} {
		if _, err := database.Pool.Exec(ctx, `insert into events (project_key, seq, type, actor, payload, notify, created_at)
			values ('SEED', $1, $2, '{"kind":"user","id":"alice"}', '{}', false, $3)`, 1000+i, event, at); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	file, out, credentials := filepath.Join(dir, "database"), filepath.Join(dir, "copy"), filepath.Join(dir, "credentials")
	if err := os.WriteFile(file, []byte(database.Pool.Config().ConnString()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runSeededCopy([]string{"-pg-file", file, "-out", out, "-credentials", credentials}); err != nil {
		t.Fatal(err)
	}
	rec, _, err := readCopyRecordPath(filepath.Join(out, copyRecordFile))
	if err != nil {
		t.Fatalf("a load refuses the record: %v", err)
	}
	var aimed int64
	for _, target := range rec.WriteTargets.Targets {
		if target.Project == "SEED" && target.EventType == event {
			aimed += target.Count
		}
	}
	if aimed != 3 || rec.Multiple != 1 || rec.ReadyAt == nil {
		t.Errorf("the record aims %d of 3 events, with multiple %d, ready at %v", aimed, rec.Multiple, rec.ReadyAt)
	}
	var daemons map[string]string
	raw, err := os.ReadFile(filepath.Join(credentials, "daemon-broker-tokens.json"))
	if err != nil || json.Unmarshal(raw, &daemons) != nil || daemons["SEED"] == "" {
		t.Errorf("the project has no credential of its own: %v", err)
	}

	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	err = writeRestoreSource(ctx, conn.Conn(), copySource{Kind: copySourceDump, SnapshotTime: last, BuildStartedAt: last})
	conn.Release()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seededCopy(ctx, sameMachineCopyTarget{DSN: database.Pool.Config().ConnString()}, last); err == nil {
		t.Error("a database that was restored from a dump gets a record of made-up rows")
	}
}

func TestOnlyADatabaseOnThisMachineIsOneOfMadeUpRows(t *testing.T) {
	t.Parallel()
	for host, good := range map[string]bool{"127.0.0.1": true, "[::1]": true, "localhost": true, "localhost.example": false, "10.0.0.1": false, "database.example": false} {
		_, err := sameMachineCopyTarget{DSN: "postgres://somebody@" + host + ":5432/dispatch"}.guard(context.Background(), nil)
		if good != (err == nil) || err != nil && !errors.Is(err, errNotSameMachine) {
			t.Errorf("%s: %v", host, err)
		}
	}
}
