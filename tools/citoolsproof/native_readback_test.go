//go:build citoolsproof_native

package citoolsproof

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// spClosedProxy is a loopback port nothing listens on, so a request that escapes the case's
// own origin is refused rather than reaching a network.
const spClosedProxy = "http://127.0.0.1:9"

// spHost is what the readback case reads: the checkout, this machine's row suffix, and the root
// manifest as Conftest's YAML parser reads it at run time. The manifest stays the one authority;
// nothing here copies it.
type spHost struct {
	Root, Suffix string
	Manifest     struct {
		Tools []map[string]any `json:"tools"`
	}
}

func spNewHost(t *testing.T) *spHost {
	t.Helper()
	if runtime.GOOS != "linux" || (runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64") {
		t.Fatal("the native cases need Linux on amd64 or arm64, the two CI runner machines")
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	host := &spHost{Root: root}
	if runtime.GOARCH == "arm64" {
		host.Suffix = "-aarch64"
	}
	parsed := spParse(t, root, "yaml", filepath.Join(root, ".github/ci-tools.yaml"))
	if err := json.Unmarshal(parsed, &host.Manifest); err != nil {
		t.Fatalf("the manifest Conftest parsed is not one JSON document: %v", err)
	}
	return host
}

// spParse runs the pinned Conftest's parser over one file and returns its JSON document.
func spParse(t *testing.T, root, parser, file string) []byte {
	t.Helper()
	result := procRun(t, procSpec{Args: []string{"conftest", "parse", "--parser", parser, file}, Dir: root, Env: []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}, Timeout: 20 * time.Second})
	if result.Status != 0 || result.TimedOut {
		t.Fatalf("conftest parse --parser %s %s: exit=%d timed_out=%v: %s", parser, file, result.Status, result.TimedOut, result.Stderr)
	}
	return result.Stdout
}

// row is the manifest row of that name; a row the manifest lacks fails the case.
func (host *spHost) row(t *testing.T, name string) map[string]any {
	t.Helper()
	for _, row := range host.Manifest.Tools {
		if row["name"] == name {
			return row
		}
	}
	t.Fatalf(".github/ci-tools.yaml holds no row %s", name)
	return nil
}

func spField(t *testing.T, row map[string]any, field string) string {
	t.Helper()
	value, ok := row[field].(string)
	if !ok {
		t.Fatalf("row %v has no string %s", row["name"], field)
	}
	return value
}

// spPack writes one executable member into a gzip-compressed tar archive, the layout of the
// Conftest release tarball.
func spPack(t *testing.T, member string, body []byte) []byte {
	t.Helper()
	var raw bytes.Buffer
	archive := tar.NewWriter(&raw)
	if err := archive.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: member, Mode: 0o755, Size: int64(len(body)), ModTime: time.Unix(0, 0)}); err != nil {
		t.Fatal(err)
	}
	if _, err := archive.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	var packed bytes.Buffer
	compressed := gzip.NewWriter(&packed)
	if _, err := compressed.Write(raw.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	return packed.Bytes()
}

func spDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// spLines splits captured text into newline-delimited lines, dropping the final newline.
func spLines(data []byte) []string {
	text := strings.TrimSuffix(string(data), "\n")
	if text == "" {
		return []string{}
	}
	return strings.Split(text, "\n")
}

func spRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func spWrite(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatal(err)
	}
}

func spMkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
}

func spEvidenceJSON(t *testing.T, name string, value any) {
	t.Helper()
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	procEvidence(t, name, append(data, '\n'))
}

func spProcessEvidence(t *testing.T, label string, result procResult) {
	t.Helper()
	spEvidenceJSON(t, label+".status.json", map[string]any{"exit": result.Status, "signal": int(result.Signal), "timed_out": result.TimedOut})
	procEvidence(t, label+".stdout.log", result.Stdout)
	procEvidence(t, label+".stderr.log", result.Stderr)
}

// mprConftest is the executable the fixture Conftest release holds.
var mprConftest = []byte("#!/bin/sh\nexit 0\n")

// mprRequest is one request the loopback release origin answered, with the moment it arrived.
type mprRequest struct {
	Method string    `json:"method"`
	Path   string    `json:"path"`
	Status int       `json:"status"`
	Bytes  int       `json:"bytes"`
	At     time.Time `json:"at"`
}

// mprOrigin serves the fixture Conftest release at its GitHub release path and nothing else.
type mprOrigin struct {
	mu       sync.Mutex
	path     string
	payload  []byte
	requests []mprRequest
}

func (origin *mprOrigin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	at := time.Now().UTC()
	status, body := http.StatusNotFound, []byte("not served\n")
	if r.Method == http.MethodGet && r.URL.Path == origin.path {
		status, body = http.StatusOK, origin.payload
	}
	origin.mu.Lock()
	origin.requests = append(origin.requests, mprRequest{Method: r.Method, Path: r.URL.Path, Status: status, Bytes: len(body), At: at})
	origin.mu.Unlock()
	w.Header().Set("Content-Length", fmt.Sprint(len(body)))
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// TestModelPrerequisiteReadback runs the real prepare-conftest.sh against a loopback release
// and checks the canonical path it prints and the executable bytes it prepares.
func TestModelPrerequisiteReadback(t *testing.T) {
	host := spNewHost(t)
	row := host.row(t, "conftest"+host.Suffix)
	payload := spPack(t, "conftest", mprConftest)
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	// prepare-conftest.sh reads the manifest beside its own directory, so the fixture tree holds
	// copies of the script and its helper beside a manifest whose row pins the fixture archive.
	for _, sub := range []string{"tree/.github/actions/install-model-tools", "tree/.github/scripts", "runner", "home"} {
		spMkdir(t, filepath.Join(dir, sub))
	}
	script := filepath.Join(tree, ".github/actions/install-model-tools/prepare-conftest.sh")
	spWrite(t, script, spRead(t, filepath.Join(host.Root, ".github/actions/install-model-tools/prepare-conftest.sh")), 0o755)
	spWrite(t, filepath.Join(tree, ".github/scripts/ci-tools.sh"), spRead(t, filepath.Join(host.Root, ".github/scripts/ci-tools.sh")), 0o644)
	name, primary := spField(t, row, "name"), spField(t, row, "primary")
	digest := spDigest(payload)
	fixed := maps.Clone(row)
	fixed["digest"], fixed["max_time"] = digest, 2
	manifest, err := json.MarshalIndent(map[string]any{"registry": "ghcr.io/example/fixture/ci", "tools": []any{fixed}}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	spWrite(t, filepath.Join(tree, ".github/ci-tools.yaml"), manifest, 0o600) // JSON is a YAML document.
	address, ok := strings.CutPrefix(primary, "https://github.com/")
	if !ok {
		t.Fatalf("%s's primary is no GitHub release asset: %s", name, primary)
	}
	origin := &mprOrigin{path: "/github/" + address, payload: payload}
	server := httptest.NewServer(origin)
	defer server.Close()
	env := []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + filepath.Join(dir, "home"),
		"TMPDIR=" + filepath.Join(dir, "runner"), "RUNNER_TEMP=" + filepath.Join(dir, "runner"),
		"CI_TOOLS_GITHUB_BASE=" + server.URL + "/github", "CI_TOOLS_GHCR_BASE=" + server.URL + "/ghcr",
		"http_proxy=" + spClosedProxy, "https_proxy=" + spClosedProxy, "HTTP_PROXY=" + spClosedProxy, "HTTPS_PROXY=" + spClosedProxy,
		"no_proxy=127.0.0.1", "NO_PROXY=127.0.0.1",
	}
	cache := filepath.Join(dir, "runner/model-tools-prerequisites")
	defer func() {
		origin.mu.Lock()
		requests := origin.requests
		origin.mu.Unlock()
		spEvidenceJSON(t, "requests.json", requests)
	}()
	prepared := procRun(t, procSpec{Args: []string{"bash", script, cache}, Dir: dir, Env: env, Timeout: 60 * time.Second})
	spProcessEvidence(t, "prepare-conftest", prepared)
	if prepared.Status != 0 || prepared.TimedOut {
		t.Fatalf("prepare-conftest.sh exit=%d timed_out=%v:\n%s", prepared.Status, prepared.TimedOut, prepared.Stderr)
	}
	canonical, err := filepath.EvalSymlinks(cache)
	if err != nil {
		t.Fatal(err)
	}
	prerequisite := filepath.Join(canonical, name+"-"+digest)
	if lines := spLines(prepared.Stdout); len(lines) != 1 || lines[0] != prerequisite {
		t.Fatalf("prepare-conftest.sh printed %q, want the one path %s", lines, prerequisite)
	}
	if got := spRead(t, prerequisite); !bytes.Equal(got, mprConftest) {
		t.Fatalf("the prepared Conftest is not the release's conftest member: %q", got)
	}
}
