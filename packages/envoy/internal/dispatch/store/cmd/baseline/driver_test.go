package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// driverCommitEnv names the commit TestTheDriverBuildsAtACommit builds: a release the proof pins,
// such as the one production runs.
const driverCommitEnv = "BASELINE_DRIVER_COMMIT"

// The proof's driver builds from an archive of a commit of this checkout's history, and its run
// migrates an empty database through every file of that commit's set, which then owes no version
// and refuses none. It builds the commit driverCommitEnv names, and skips without it: a build of
// an earlier commit is the proof's own work, which a test of the package's other parts does not
// repeat.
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
	if err := runDriver(ctx, driver, database.url); err != nil {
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
	conn, err := connect(ctx, database.url)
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
