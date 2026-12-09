package tools

import (
	"archive/zip"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

// golangciStandIn is a tiny command served at the pinned module path by the offline install
// test. Like the pinned linter, it uses the stamped version only when a build date is set;
// otherwise a build in the module's own tree reports (devel).
const golangciStandIn = `package main

import (
	"fmt"
	"os"
	"runtime/debug"
)

var (
	version = "dev"
	date    = ""
)

func main() {
	if len(os.Args) != 3 || os.Args[1] != "version" || os.Args[2] != "--short" {
		os.Exit(3)
	}
	if date == "" {
		info, _ := debug.ReadBuildInfo()
		version = info.Main.Version
	}
	fmt.Println(version)
}
`

// A report builds golangci-lint at its pin from the module cache alone: a cold cache downloads
// the module once, and a later report with GOPROXY=off, as in an outage of the proxy, builds it
// from the cache's tree, where `go install <package>@<version>` would also ask the proxy for the
// module's latest version. A stand-in module at the pinned path and version is served from a
// GOPROXY directory.
func TestGolangciInstallBuildsThePinFromTheModuleCacheOffline(t *testing.T) {
	mod := "module " + golangciModule + "\n\ngo 1.21\n"
	proxy := t.TempDir()
	versions := filepath.Join(proxy, filepath.FromSlash(golangciModule), "@v")
	testgit.Write(t, versions, map[string]string{
		"list":                    GolangciVersion + "\n",
		GolangciVersion + ".info": `{"Version":"` + GolangciVersion + `","Time":"2026-01-01T00:00:00Z"}` + "\n",
		GolangciVersion + ".mod":  mod,
	})
	archive, err := os.Create(filepath.Join(versions, GolangciVersion+".zip"))
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(archive)
	for name, text := range map[string]string{"go.mod": mod, "cmd/golangci-lint/main.go": golangciStandIn} {
		w, err := z.Create(golangciModule + "@" + GolangciVersion + "/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(z.Close(), archive.Close()); err != nil {
		t.Fatal(err)
	}
	modcache := t.TempDir()
	// The module cache's files are read-only, which t.TempDir's removal cannot delete.
	t.Cleanup(func() {
		clean := exec.Command("go", "clean", "-modcache")
		clean.Env = append(os.Environ(), "GOMODCACHE="+modcache, "GOFLAGS=")
		if out, err := clean.CombinedOutput(); err != nil {
			t.Errorf("go clean -modcache: %v\n%s", err, out)
		}
	})
	for key, value := range map[string]string{
		"GOCACHE":    t.TempDir(),
		"GOMODCACHE": modcache, "GOSUMDB": "off", "GONOSUMDB": "", "GOPRIVATE": "", "GONOPROXY": "", "GOTOOLCHAIN": "local",
	} {
		t.Setenv(key, value)
	}
	ctx := context.Background()
	for _, goproxy := range []string{"file://" + filepath.ToSlash(proxy), "off"} {
		t.Setenv("GOPROXY", goproxy)
		bin, err := golangciInstall(ctx, run.Env{Cache: t.TempDir(), Temp: t.TempDir()})
		if err != nil {
			t.Fatalf("GOPROXY=%s: %v", goproxy, err)
		}
		version, err := golangciVersionOf(ctx, bin)
		if err != nil {
			t.Fatal(err)
		}
		if want := strings.TrimPrefix(GolangciVersion, "v"); version != want {
			t.Fatalf("GOPROXY=%s: the built golangci-lint reports %q, want the pin %q", goproxy, version, want)
		}
	}
}
