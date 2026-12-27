//go:build testhooks

package store

import (
	"errors"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/store/migrationsoverlay"
)

var appliedOverlay *migrationsoverlay.FS

// UseMigrationsOverlay makes every migration this package reads the embedded set with the
// overlay directory dir layered over it (migrationsoverlay), and answers the overlay's digest. It
// refuses once anything has read the migrations, since that reader holds the embedded set.
func UseMigrationsOverlay(dir string) (digest string, err error) {
	migrationsMu.Lock()
	defer migrationsMu.Unlock()
	if migrationsRead {
		return "", errors.New("the migrations were read before the overlay, so a reader holds the embedded set")
	}
	overlay, err := migrationsoverlay.New(migrationFiles, "migrations", os.DirFS(dir))
	if err != nil {
		return "", err
	}
	migrations, appliedOverlay = overlay, overlay
	return overlay.Digest(), nil
}

// MigrationsOverlayCounts answers how many files the overlay UseMigrationsOverlay applied added,
// replaced and hid. Call it only after UseMigrationsOverlay answered no error.
func MigrationsOverlayCounts() (added, replaced, hidden int) {
	migrationsMu.Lock()
	defer migrationsMu.Unlock()
	return appliedOverlay.Counts()
}
