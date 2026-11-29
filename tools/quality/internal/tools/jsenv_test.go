package tools

//ci:reads tools/quality/npm/package.json TestIntegrationNpmToolsInstallsOnceIntoTheCache installs the report's npm tools from it under ../../npm
//ci:reads tools/quality/npm/bun.lock TestIntegrationNpmToolsInstallsOnceIntoTheCache installs the report's npm tools from it under ../../npm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/run"
)

func TestNpmToolsDirIsKeyedByTheLockfile(t *testing.T) {
	lock := []byte(`{"lockfileVersion": 2}`)
	sum := sha256.Sum256(lock)
	want := filepath.Join("/cache", "npm-"+hex.EncodeToString(sum[:]))
	if got := npmToolsDir("/cache", lock); got != want {
		t.Fatalf("npmToolsDir = %s, want %s", got, want)
	}
	if npmToolsDir("/cache", []byte("other")) == want {
		t.Fatal("two lockfiles share one directory")
	}
}

func TestIntegrationNpmToolsInstallsOnceIntoTheCache(t *testing.T) {
	requireTools(t, "bun")
	root := t.TempDir()
	for _, name := range []string{"package.json", "bun.lock"} {
		data, err := os.ReadFile(filepath.Join("..", "..", "npm", name))
		if err != nil {
			t.Fatal(err)
		}
		dst := filepath.Join(root, "tools", "quality", "npm", name)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	env := run.Env{Repo: root, HeadRoot: root, Cache: t.TempDir(), Temp: t.TempDir()}
	dir, err := NpmTools(context.Background(), env)
	if err != nil {
		t.Fatal(err)
	}
	for _, bin := range []string{"ryl", "tsc", "knip", "depcruise", "markdownlint-cli2"} {
		if _, err := os.Stat(filepath.Join(dir, "node_modules", ".bin", bin)); err != nil {
			t.Errorf("the install holds no %s: %v", bin, err)
		}
	}
	marker := filepath.Join(dir, npmInstalledMarker)
	before, err := os.Stat(marker)
	if err != nil {
		t.Fatal(err)
	}
	again, err := NpmTools(context.Background(), env)
	if err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(marker)
	if err != nil {
		t.Fatal(err)
	}
	if again != dir || !after.ModTime().Equal(before.ModTime()) {
		t.Fatalf("the second call installed again: %s at %v, then %s at %v", dir, before.ModTime(), again, after.ModTime())
	}
}
