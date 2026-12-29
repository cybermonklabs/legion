package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
)

const driverCommitEnv = "BASELINE_DRIVER_COMMIT"

func TestTheDriverBuildsAtACommit(t *testing.T) {
	t.Parallel()
	commit := os.Getenv(driverCommitEnv)
	if commit == "" {
		t.Skipf("set %s to a commit of main to build its driver and migrate an empty database with it", driverCommitEnv)
	}
	server := testServer(t)
	repo := checkoutRoot(t)
	ctx := context.Background()
	dir := t.TempDir()
	began := time.Now()
	driver, err := buildDriver(ctx, repo, commit, filepath.Join(dir, "driver"))
	if err != nil {
		t.Fatalf("build the driver of %s: %v", commit, err)
	}
	t.Logf("built the driver of %s in %s", commit, time.Since(began).Round(time.Millisecond))
	database := testDatabase(t, server)
	began = time.Now()
	if err := runDriver(ctx, driver, database.URL()); err != nil {
		t.Fatalf("the driver of %s: %v", commit, err)
	}
	t.Logf("the driver of %s migrated an empty database in %s", commit, time.Since(began).Round(time.Millisecond))
	files, err := archivedSet(ctx, repo, commit, filepath.Join(dir, "set"))
	if err != nil {
		t.Fatal(err)
	}
	set, err := pgmigrate.LoadBuilt(files, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := testdb.Connect(ctx, urlFlag, database.URL())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	check, err := pgmigrate.CheckVersions(ctx, conn, set, "schema_migrations")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d versions recorded of %d files", check.Recorded, len(set))
	if !check.OK() || len(check.Pending) > 0 || len(check.Refusals) > 0 {
		t.Errorf("the driver's database: %d pending (%v), %d refused (%v), OK %t; want none, none and true", len(check.Pending), check.Pending, len(check.Refusals), check.Refusals, check.OK())
	}
}
