//go:build citoolsproof_native

package citoolsproof

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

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
	payload := spPack(t, "conftest", mprConftest, false)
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
