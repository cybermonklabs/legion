package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// TestARestoreThatStoppedAfterItsLoadIsFinishedWithoutItsDump loads a dump and stops before the
// restore's analyze, as a run whose restore was cut off there does. The database then records the
// load and no source, so no copy takes it for restored. With the dump's directory gone, loadgen
// restore -finish analyzes the database and records the source as an uncut restore does, its
// stages ending with analyze; a second -finish answers the same record and changes nothing.
func TestARestoreThatStoppedAfterItsLoadIsFinishedWithoutItsDump(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	snapshot := restoreRecentSnapshot()
	dump := writeRestoreTestDump(t, snapshot)
	target := restoreTestTarget(t)
	start := time.Now().UTC()
	if err := loadDump(ctx, target, restoreOptions{Dir: dump.dir, DumpPrefix: "dumps/test/", Start: start, Jobs: 2}, newLogger("restore")); err != nil {
		t.Fatalf("loadDump: %v", err)
	}
	conn, err := pgx.Connect(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(ctx) })
	if _, ok, err := readRestoreSource(ctx, conn); err != nil || ok {
		t.Fatalf("a restore that stopped before its analyze records a source (%t, %v); a copy would take it for finished", ok, err)
	}
	if err := os.RemoveAll(dump.dir); err != nil {
		t.Fatal(err)
	}
	dsnFile := filepath.Join(t.TempDir(), "dsn")
	if err := os.WriteFile(dsnFile, []byte(target), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runRestore([]string{"-finish", "-dsn-file", dsnFile}); err != nil {
		t.Fatalf("restore -finish: %v", err)
	}
	rec, ok, err := readRestoreSource(ctx, conn)
	if err != nil || !ok {
		t.Fatalf("restore -finish recorded no source: %t, %v", ok, err)
	}
	var stages []string
	for _, s := range rec.Stages {
		stages = append(stages, s.Name)
	}
	if want := []string{restoreStageChecksum, restoreStageLoad, restoreStageAnalyze}; !slices.Equal(stages, want) {
		t.Errorf("the finished restore records the stages %v, want %v", stages, want)
	}
	if !rec.SnapshotTime.Equal(snapshot) || !rec.BuildStartedAt.Equal(start) || rec.RestoredAt == nil || rec.DumpPrefix != "dumps/test/" || rec.CopyServerVersion == "" {
		t.Errorf("the finished restore records %+v; want the dump's snapshot %s, the restore's own start %s, its end and its versions", rec, snapshot, start)
	}
	var analyzed bool
	if err := conn.QueryRow(ctx, `select last_analyze is not null from pg_stat_user_tables where relid = 'public.issues'::regclass`).Scan(&analyzed); err != nil {
		t.Fatal(err)
	}
	if !analyzed {
		t.Error("restore -finish did not analyze the database: issues was never analyzed")
	}
	again, err := finishRestoreAt(ctx, target, newLogger("restore"))
	if err != nil || again.RestoredAt == nil || !again.RestoredAt.Equal(*rec.RestoredAt) {
		t.Errorf("a second -finish answers %+v, %v; want the first one's record of %s", again.RestoredAt, err, rec.RestoredAt)
	}
}

// TestARestoreThatNeverEndedItsLoadIsNotFinished runs -finish on a database that records no
// finished load: it refuses, saying that the dump must be restored again, and records no source.
func TestARestoreThatNeverEndedItsLoadIsNotFinished(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	target := restoreTestTarget(t)
	if _, err := finishRestoreAt(ctx, target, newLogger("restore")); !errors.Is(err, errRestoreNotLoaded) {
		t.Fatalf("finishing a database that records no finished load answers %v; want a refusal", err)
	}
	conn, err := pgx.Connect(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, ok, err := readRestoreSource(ctx, conn); err != nil || ok {
		t.Errorf("the refused finish recorded a source: %t, %v", ok, err)
	}
}

func TestRestoreFinishTakesNoDump(t *testing.T) {
	t.Parallel()
	err := runRestore([]string{"-finish", "-dsn-file", "x", "-dump", "y"})
	if err == nil || !strings.Contains(err.Error(), "-finish takes no flag but -dsn-file") {
		t.Fatalf("restore -finish -dump answers %v; want a refusal", err)
	}
}

func recordRestoreSource(t *testing.T, conn *pgx.Conn, rec restoreRecord) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), conn, func(tx pgx.Tx) error {
		return writeRestoreRecord(t.Context(), tx, restoreRecordSource, rec)
	}); err != nil {
		t.Fatal(err)
	}
}
