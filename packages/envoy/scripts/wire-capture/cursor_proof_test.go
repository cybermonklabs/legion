//go:build wirecapture

package wirecapture

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testnats/wirerecord"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// migrationsVariable is the directory wire-capture.sh writes each commit's migration files naming
// outbox_kept_expiry_cursor into, as cursor-migration.<side>.sql.
const migrationsVariable = "WIRE_CAPTURE_CURSOR_MIGRATIONS"

// TestCursorCreationProof runs each compared commit's own migration program on a fresh database of
// its own and records what creating outbox_kept_expiry_cursor adds to its statistics. TestWireCapture
// takes the measurement from this run's file and from nowhere else.
func TestCursorCreationProof(t *testing.T) {
	run, path, migrations, admin := os.Getenv(runVariable), os.Getenv(cursorProofVariable), os.Getenv(migrationsVariable), os.Getenv(postgresVariable)
	if run == "" || path == "" || migrations == "" || admin == "" {
		t.Fatalf("%s, %s, %s and %s must be set: run scripts/wire-capture.sh", runVariable, cursorProofVariable, migrationsVariable, postgresVariable)
	}
	proof := cursorProof{RunID: run}
	for _, side := range []struct {
		name, binsVariable, commitVariable string
		creation                           *wirerecord.CursorCreation
	}{{"base", baseBinsVariable, baseCommitVariable, &proof.Base}, {"head", headBinsVariable, headCommitVariable, &proof.Head}} {
		commit := os.Getenv(side.commitVariable)
		migration, err := os.ReadFile(filepath.Join(migrations, "cursor-migration."+side.name+".sql"))
		if err != nil {
			t.Fatalf("read the %s commit's cursor migration text: %v", side.name, err)
		}
		dsn := testdb.DatabaseOn(t, admin, "", "wire_capture_cursor_"+side.name)
		ctx := testnats.Context(t)
		before, err := wirerecord.ReadCursorStatistics(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		migrate := exec.CommandContext(ctx, filepath.Join(os.Getenv(side.binsVariable), "wire-capture-migrate"), dsn)
		if output, err := migrate.CombinedOutput(); err != nil {
			t.Fatalf("migrate a fresh database with the %s commit's migrations: %v\n%s", side.name, err, output)
		}
		after := testwait.Until(t, "every migration backend to exit", func() (wirerecord.CursorStatistics, bool) {
			statistics, err := wirerecord.ReadCursorStatistics(ctx, dsn)
			if err != nil {
				t.Fatal(err)
			}
			return statistics, statistics.OtherBackends == 0
		})
		*side.creation = wirerecord.CursorCreation{RunID: run, Commit: commit, Migration: string(migration), Before: before, After: after}
	}
	writeFile(t, filepath.Dir(path), filepath.Base(path), proof)
	for _, side := range []struct {
		name     string
		creation wirerecord.CursorCreation
	}{{"base", proof.Base}, {"head", proof.Head}} {
		if contribution, err := side.creation.Contribution(run, side.creation.Commit); err != nil {
			t.Errorf("the %s commit's cursor creation refuses the kept-expiry class: %v (raw %+v)", side.name, err, side.creation)
		} else {
			t.Logf("the %s commit's cursor creation adds %d scan and no tuple write", side.name, contribution)
		}
	}
	if proof.Base.Migration != proof.Head.Migration {
		t.Errorf("the compared commits' migration statements for outbox_kept_expiry_cursor differ")
	}
}
