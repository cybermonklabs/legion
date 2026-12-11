package tools

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

const golangciTestGoVersion = "go1.27.3"

// stubGolangciGo reports a toolchain and writes the stand-in binary the cache tests inspect.
func stubGolangciGo(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	stub := `#!/bin/sh
[ "$GOWORK" = off ] && [ -z "$GOFLAGS" ] && [ "$(cd "$GOBIN" && pwd -P)" = "$(pwd -P)" ] || exit 1
case "$*" in
	'env GOVERSION') printf '%s\n' '` + golangciTestGoVersion + `' ;;
	'install ` + golangciPackage + `@` + GolangciVersion + `') printf 'installed' > "$GOBIN/golangci-lint" ;;
	*) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
}

func TestGolangciInstallReusesTheBinary(t *testing.T) {
	cache := t.TempDir()
	bin := filepath.Join("golangci-lint-"+GolangciVersion+"-"+golangciTestGoVersion, "golangci-lint")
	testgit.Write(t, cache, map[string]string{bin: "cached"})
	stubGolangciGo(t)
	got, err := golangciInstall(context.Background(), run.Env{Cache: cache})
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(cache, bin); got != want {
		t.Fatalf("golangciInstall = %s, want %s", got, want)
	}
	data, err := os.ReadFile(got)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "cached" {
		t.Fatalf("binary contents = %q, want cached", data)
	}
}

func TestGolangciInstallIgnoresOtherGoVersions(t *testing.T) {
	stubGolangciGo(t)
	key := "golangci-lint-" + GolangciVersion
	for _, staleKey := range []string{key, key + "-go1.26.0"} {
		t.Run(staleKey, func(t *testing.T) {
			cache := t.TempDir()
			testgit.Write(t, cache, map[string]string{filepath.Join(staleKey, "golangci-lint"): "stale"})
			got, err := golangciInstall(context.Background(), run.Env{Cache: cache})
			if err != nil {
				t.Fatal(err)
			}
			want := filepath.Join(cache, key+"-"+golangciTestGoVersion, "golangci-lint")
			if got != want {
				t.Fatalf("golangciInstall = %s, want %s", got, want)
			}
			data, err := os.ReadFile(got)
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != "installed" {
				t.Fatalf("binary contents = %q, want installed", data)
			}
		})
	}
}
