//go:build citoolsproof_native

package citoolsproof

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// TestPrepareConftestCache runs the production preparer with verified local Conftest bytes.
// Each independent cache must fetch its own archive; spellings must not hide a symlink root.
func TestPrepareConftestCache(t *testing.T) {
	prepRepo, prepErr := filepath.Abs("../..")
	if prepErr != nil {
		t.Fatal(prepErr)
	}
	prepRoot := t.TempDir()
	prepEnv := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + prepRoot, "TMPDIR=" + prepRoot, "RUNNER_TEMP=" + prepRoot, "NO_PROXY=*", "no_proxy=*", "LC_ALL=C"}
	for _, prepPath := range []string{".github/actions/install-model-tools/prepare-conftest.sh", ".github/scripts/ci-tools.sh"} {
		prepDestination := filepath.Join(prepRoot, prepPath)
		if prepErr := os.MkdirAll(filepath.Dir(prepDestination), 0o700); prepErr != nil {
			t.Fatal(prepErr)
		}
		prepResult := procRun(t, procSpec{Args: []string{"cp", "--", filepath.Join(prepRepo, prepPath), prepDestination}, Dir: prepRoot, Env: prepEnv, Timeout: 10 * time.Second})
		if prepResult.Status != 0 || prepResult.TimedOut {
			t.Fatalf("copy preparer dependency: %+v", prepResult)
		}
	}
	prepExecutable, prepErr := exec.LookPath("conftest")
	if prepErr != nil {
		t.Fatal(prepErr)
	}
	prepExecutableDigest := ppDigest(t, prepExecutable)
	prepArchive := filepath.Join(prepRoot, "conftest.tar.gz")
	ppArchive(t, prepArchive, prepExecutable)
	prepDigest := ppDigest(t, prepArchive)
	prepRow := "conftest"
	if runtime.GOARCH == "arm64" {
		prepRow += "-aarch64"
	} else if runtime.GOARCH != "amd64" {
		t.Fatalf("no Conftest row for %s", runtime.GOARCH)
	}
	var prepRequests atomic.Int64
	prepOrigin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		prepRequests.Add(1)
		http.ServeFile(w, r, prepArchive)
	}))
	t.Cleanup(prepOrigin.Close)
	prepEnv = append(prepEnv, "CI_TOOLS_GITHUB_BASE="+prepOrigin.URL, "CI_TOOLS_GHCR_BASE="+prepOrigin.URL)
	prepManifest, prepErr := json.Marshal(map[string]any{"tools": []map[string]any{{
		"name": prepRow, "version": "1.2.3", "digest": prepDigest, "max_time": 2,
		"primary_source": "github-release", "primary": "https://github.com/example/conftest/releases/download/v1.2.3/conftest.tar.gz",
		"primary_digest": "", "primary_member": "",
		"second_source": "ghcr-mirror", "registry": "ghcr.io/example/fixture/ci",
	}}})
	if prepErr != nil {
		t.Fatal(prepErr)
	}
	if prepErr := os.WriteFile(filepath.Join(prepRoot, ".github/ci-tools.yaml"), append(prepManifest, '\n'), 0o600); prepErr != nil {
		t.Fatal(prepErr)
	}
	prepScript := filepath.Join(prepRoot, ".github/actions/install-model-tools/prepare-conftest.sh")
	prepRun := func(t *testing.T, cache string) procResult {
		t.Helper()
		return procRun(t, procSpec{Args: []string{"bash", prepScript, cache}, Dir: prepRoot, Env: prepEnv, Timeout: 20 * time.Second})
	}
	prepRefuses := func(t *testing.T, cache, diagnostic string) {
		t.Helper()
		prepBefore := prepRequests.Load()
		prepResult := prepRun(t, cache)
		if prepResult.Status != 1 || prepResult.TimedOut || len(prepResult.Stdout) != 0 || !strings.Contains(string(prepResult.Stderr), diagnostic) {
			t.Fatalf("cache %q: status=%d timeout=%v stdout=%q stderr=%s", cache, prepResult.Status, prepResult.TimedOut, prepResult.Stdout, prepResult.Stderr)
		}
		if prepRequests.Load() != prepBefore {
			t.Fatal("refused cache attempted a download")
		}
	}
	for _, prepDir := range []string{"real", "a", "dot/child", "parent/child", "parent/cache"} {
		if prepErr := os.MkdirAll(filepath.Join(prepRoot, prepDir), 0o700); prepErr != nil {
			t.Fatal(prepErr)
		}
	}
	if prepErr := os.Symlink("real", filepath.Join(prepRoot, "link")); prepErr != nil {
		t.Fatal(prepErr)
	}
	for _, prepSpelling := range []string{"link", "link/", "link/.", "link//", "link/./", "a/../link", "./link"} {
		t.Run("symlink/"+prepSpelling, func(t *testing.T) {
			prepRefuses(t, prepSpelling, "must be a directory you own, not a symlink")
		})
	}
	for _, prepSpelling := range []string{"plain", "trailing/", "dot/./child/./cache/.", "parent/child/../cache"} {
		t.Run("independent/"+prepSpelling, func(t *testing.T) {
			prepBefore := prepRequests.Load()
			prepResult := prepRun(t, prepSpelling)
			prepPath := strings.TrimSuffix(string(prepResult.Stdout), "\n")
			if prepResult.Status != 0 || prepResult.TimedOut || bytes.Count(prepResult.Stdout, []byte("\n")) != 1 || !filepath.IsAbs(prepPath) {
				t.Fatalf("status=%d timeout=%v stdout=%q stderr=%s", prepResult.Status, prepResult.TimedOut, prepResult.Stdout, prepResult.Stderr)
			}
			prepInfo, prepErr := os.Stat(prepPath)
			if prepErr != nil || !prepInfo.Mode().IsRegular() || prepInfo.Mode().Perm()&0o111 == 0 {
				t.Fatalf("prepared path is not an executable regular file: %v", prepErr)
			}
			if ppDigest(t, prepPath) != prepExecutableDigest || prepRequests.Load() != prepBefore+1 {
				t.Fatal("independent cache did not fetch and prepare the pinned Conftest executable")
			}
			prepVersion := procRun(t, procSpec{Args: []string{prepPath, "--version"}, Dir: prepRoot, Env: prepEnv, Timeout: 10 * time.Second})
			if prepVersion.Status != 0 || prepVersion.TimedOut || !bytes.Contains(prepVersion.Stdout, []byte("Conftest")) {
				t.Fatalf("prepared executable did not run: %+v", prepVersion)
			}
		})
	}
	for prepName, prepMode := range map[string]os.FileMode{"group-writable": 0o775, "other-writable": 0o707} {
		t.Run(prepName, func(t *testing.T) {
			prepCache := filepath.Join(prepRoot, prepName)
			if prepErr := os.Mkdir(prepCache, 0o700); prepErr != nil {
				t.Fatal(prepErr)
			}
			if prepErr := os.Chmod(prepCache, prepMode); prepErr != nil {
				t.Fatal(prepErr)
			}
			prepRefuses(t, prepCache, "must not be writable by group or others")
		})
	}
	t.Run("not-owned", func(t *testing.T) {
		prepInfo, prepErr := os.Stat("/")
		if prepErr != nil {
			t.Fatal(prepErr)
		}
		if prepInfo.Sys().(*syscall.Stat_t).Uid == uint32(os.Getuid()) {
			t.Skip("no unowned cache directory available without changing filesystem ownership")
		}
		// The ownership refusal occurs before staging, so this touches no root-owned object.
		prepRefuses(t, "/", "must be a directory you own, not a symlink")
	})
	for _, prepKind := range []string{"stale", "directory", "symlink"} {
		t.Run("archive/"+prepKind, func(t *testing.T) {
			prepCache := filepath.Join(prepRoot, "archive-"+prepKind)
			if prepErr := os.Mkdir(prepCache, 0o700); prepErr != nil {
				t.Fatal(prepErr)
			}
			prepEntry := filepath.Join(prepCache, prepRow+"-"+prepDigest+".tar.gz")
			prepDiagnostic := "must be a regular file, not a symlink"
			var prepErr error
			switch prepKind {
			case "stale":
				prepErr = os.WriteFile(prepEntry, []byte("stale archive\n"), 0o600)
				prepDiagnostic = "sha256"
			case "directory":
				prepErr = os.Mkdir(prepEntry, 0o700)
			case "symlink":
				prepErr = os.Symlink(prepArchive, prepEntry)
			}
			if prepErr != nil {
				t.Fatal(prepErr)
			}
			prepRefuses(t, prepCache, prepDiagnostic)
		})
	}
}
