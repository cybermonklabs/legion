package pgmigrate

import (
	"os"
	"path/filepath"
	"runtime/pprof"
	"testing"
	"time"
)

func TestProfileDispatchMigrationLoader(t *testing.T) {
	root := os.Getenv("I8275_LOADER_ROOT")
	out := os.Getenv("I8275_LOADER_PROFILE")
	if root == "" || out == "" {
		t.Skip("diagnostic requires explicit source and output")
	}
	profile, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	defer profile.Close()
	if err := pprof.StartCPUProfile(profile); err != nil {
		t.Fatal(err)
	}
	defer pprof.StopCPUProfile()
	started := time.Now()
	for range 6 {
		set, err := LoadBuilt(os.DirFS(filepath.Join(root, "packages/envoy/internal/dispatch/store")), "migrations")
		if err != nil {
			t.Fatal(err)
		}
		if len(set) == 0 {
			t.Fatal("no migrations loaded")
		}
	}
	t.Logf("LoadBuilt six reads: %s", time.Since(started))
}
