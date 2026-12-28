package main

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

func TestTheSourceDriverReadsAppliedTextsAtACommit(t *testing.T) {
	t.Parallel()
	commit := os.Getenv("BASELINE_SOURCE_COMMIT")
	if commit == "" {
		t.Skip("set BASELINE_SOURCE_COMMIT to build the pinned source runner and read its applied texts")
	}
	ctx := context.Background()
	repo := checkoutRoot(t)
	dir := t.TempDir()
	began := time.Now()
	driver, err := buildSourceDriver(ctx, repo, commit, filepath.Join(dir, "driver"))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("built source metadata driver of %s in %s", commit, time.Since(began).Round(time.Millisecond))
	applied, err := driverAppliedTexts(ctx, driver)
	if err != nil {
		t.Fatal(err)
	}
	files, err := archivedSet(ctx, repo, commit, filepath.Join(dir, "set"))
	if err != nil {
		t.Fatal(err)
	}
	set, err := pgmigrate.LoadBuilt(files, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	if err := applySourceTexts(set, applied); err != nil {
		t.Fatal(err)
	}
	database := testDatabase(t, testServer(t))
	if err := runDriver(ctx, driver, database.url); err != nil {
		t.Fatal(err)
	}
	rows, err := readVersionRows(ctx, database.url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range set {
		cell, ok := rows.cell(strconv.Itoa(m.Version), "applied_checksum")
		if !ok || cell == nil || *cell != applied[m.Version] {
			t.Errorf("version %d: runner's recorded applied text differs from its metadata", m.Version)
		}
	}
	t.Logf("source runner metadata and database agree on %d applied texts", len(applied))
}
