//go:build testhooks

package store

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const overlayProbeMigration = "20991231235959_overlay_probe.up.sql"

func overlayProbe(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, overlayProbeMigration), []byte("select 1;\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func unreadMigrations(t *testing.T) {
	t.Helper()
	migrationsMu.Lock()
	saved, read := migrations, migrationsRead
	migrations, migrationsRead = migrationFiles, false
	migrationsMu.Unlock()
	t.Cleanup(func() {
		migrationsMu.Lock()
		migrations, migrationsRead = saved, read
		migrationsMu.Unlock()
	})
}

//nolint:paralleltest // it replaces the migrations every other test of the package reads.
func TestTheMigrationsOverlayIsRefusedOnceAMigrationWasRead(t *testing.T) {
	unreadMigrations(t)
	if _, err := fs.ReadDir(Migrations(), "migrations"); err != nil {
		t.Fatal(err)
	}
	digest, err := UseMigrationsOverlay(overlayProbe(t))
	if err == nil || !strings.Contains(err.Error(), "read before the overlay") {
		t.Fatalf("UseMigrationsOverlay after a read = %q, %v; want a refusal", digest, err)
	}
	if _, err := fs.Stat(Migrations(), "migrations/"+overlayProbeMigration); err == nil {
		t.Error("the refused overlay's migration is served")
	}

	unreadMigrations(t)
	if _, err := UseMigrationsOverlay(overlayProbe(t)); err != nil {
		t.Fatalf("UseMigrationsOverlay before any read: %v", err)
	}
	if _, err := fs.Stat(Migrations(), "migrations/"+overlayProbeMigration); err != nil {
		t.Errorf("the applied overlay's migration is not served: %v", err)
	}
}
