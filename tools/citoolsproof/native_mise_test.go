//go:build citoolsproof_native

package citoolsproof

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const nmFileLimit = 256 * 1024

type nmRequest struct {
	Method               string `json:"method"`
	Path                 string `json:"path"`
	Status               int    `json:"status"`
	Bytes                int    `json:"bytes"`
	UserAgent            string `json:"user_agent"`
	Client               string `json:"request_client"`
	AuthorizationPresent bool   `json:"authorization_present"`
	BearerMatch          bool   `json:"fixture_bearer_match"`
	PartialFile          string `json:"partial_file,omitempty"`
	PartialBytes         int    `json:"partial_bytes,omitempty"`
}

type nmPermission struct {
	Path       string        `json:"path"`
	Before     os.FileMode   `json:"mode_before"`
	Faulted    os.FileMode   `json:"mode_faulted"`
	WriteErrno syscall.Errno `json:"write_errno"`
}

type nmOrigin struct {
	mu          sync.Mutex
	t           *testing.T
	name        string
	caseDir     string
	payload     []byte
	digest      string
	env         []string
	requests    []*nmRequest
	permissions []nmPermission
	mount       *nmMount
	errors      []string
}

// TestNativeMiseBoundary uses real mise and the production tools step. The archive contains the
// host's true executable, so this proves refusal and fallback behavior, not a release install.
func TestNativeMiseBoundary(t *testing.T) {
	if runtime.GOOS != "linux" || (runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64") {
		t.Fatal("native mise fixtures require Linux amd64 or arm64")
	}
	if value := os.Getenv("CI_TOOLS_TEST_REQUIRE_MOUNTS"); value != "" && value != "0" && value != "1" {
		t.Fatal("CI_TOOLS_TEST_REQUIRE_MOUNTS takes 0 or 1")
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	mise, err := exec.LookPath("mise")
	if err != nil {
		t.Fatal("real pinned mise is required on PATH")
	}
	truePath, err := exec.LookPath("true")
	if err != nil {
		t.Fatal(err)
	}
	native := spRead(t, truePath)
	good, large := nmArchive(t, native, false), nmArchive(t, native, true)
	rowName, platform := "conftest", "linux-x64"
	if runtime.GOARCH == "arm64" {
		rowName, platform = "conftest-aarch64", "linux-arm64"
	}
	parsed := procRun(t, procSpec{Args: []string{"conftest", "parse", "--parser", "yaml", filepath.Join(root, ".github/ci-tools.yaml")}, Dir: root, Env: []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}, Timeout: 10 * time.Second})
	if parsed.Status != 0 || parsed.TimedOut {
		t.Fatalf("manifest parse exit=%d: %s", parsed.Status, parsed.Stderr)
	}
	var manifest struct {
		Tools []map[string]any `json:"tools"`
	}
	if err := json.Unmarshal(parsed.Stdout, &manifest); err != nil {
		t.Fatal(err)
	}
	var row map[string]any
	for _, candidate := range manifest.Tools {
		if candidate["name"] == rowName {
			row = candidate
		}
	}
	if row == nil {
		t.Fatalf("manifest has no %s row", rowName)
	}
	for _, name := range []string{"healthy", "checksum", "archive", "local-write", "permission-denied", "partial-write", "full-device", "outage", "unknown", "enospc", "erofs"} {
		t.Run(name, func(t *testing.T) {
			if name == "enospc" || name == "erofs" {
				if !procMountsRequired() {
					spEvidenceJSON(t, "mount-cases.json", map[string]any{"required": false, "case": name, "status": "not-run"})
					t.Skip("NOT RUN: requires the hosted VM's owned tmpfs and passwordless sudo mount/bind; CI_TOOLS_TEST_REQUIRE_MOUNTS is not 1")
				}
				if os.Getenv("GITHUB_ACTIONS") != "true" || os.Getenv("RUNNER_ENVIRONMENT") != "github-hosted" {
					t.Fatal("required mount fixtures run only on the hosted CI VM")
				}
			}
			nmBoundaryCase(t, root, mise, row, platform, name, native, good, large)
		})
	}
}

func nmBoundaryCase(t *testing.T, root, mise string, row map[string]any, platform, name string, native, good, large []byte) {
	t.Helper()
	fault := name
	caseDir := t.TempDir()
	for _, dir := range []string{"bin", "runner", "home", "cache", "data/downloads"} {
		spMkdir(t, filepath.Join(caseDir, dir))
	}
	curl, err := exec.LookPath("curl")
	if err != nil {
		t.Fatal(err)
	}
	spWrite(t, filepath.Join(caseDir, "bin/curl"), []byte("#!/bin/sh\nexec "+spQuote(curl)+" \"$@\" --retry-max-time 1\n"), 0o755)
	payload := good
	if fault == "archive" {
		payload = []byte("checksum-valid but not a gzip archive\n")
	}
	if fault == "partial-write" || fault == "full-device" || fault == "enospc" {
		payload = large
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(payload))
	origin := &nmOrigin{t: t, name: fault, caseDir: caseDir, payload: payload, digest: digest, requests: make([]*nmRequest, 0)}
	server := httptest.NewServer(http.HandlerFunc(origin.serveHTTP))
	defer server.Close()
	fixtureRow := maps.Clone(row)
	fixtureRow["digest"], fixtureRow["max_time"] = digest, 2
	fixture, err := json.Marshal(map[string]any{"registry": "ghcr.io/example/fixture/ci", "tools": []map[string]any{fixtureRow}})
	if err != nil {
		t.Fatal(err)
	}
	spWrite(t, filepath.Join(caseDir, "ci-tools.yaml"), fixture, 0o600) // JSON is a YAML document.
	version, primary, rowName := row["version"].(string), row["primary"].(string), row["name"].(string)
	spec := "aqua:open-policy-agent/conftest@" + version
	spWrite(t, filepath.Join(caseDir, "mise.toml"), []byte(fmt.Sprintf("[tools]\n\"aqua:open-policy-agent/conftest\" = %q\n[settings]\nregistry_floating = false\n[settings.aqua]\nbaked_registry = true\nregistries = []\n", version)), 0o600)
	lock := fmt.Sprintf("[[tools.\"aqua:open-policy-agent/conftest\"]]\nversion = %q\nbackend = \"aqua:open-policy-agent/conftest\"\n", version)
	if fault != "unknown" {
		lock += fmt.Sprintf("[tools.\"aqua:open-policy-agent/conftest\".\"platforms.%s\"]\nchecksum = \"sha256:%s\"\nurl = %q\n", platform, digest, primary)
	}
	spWrite(t, filepath.Join(caseDir, "mise.lock"), []byte(lock), 0o600)
	replacements, _ := json.Marshal(map[string]string{`regex:^https://github\.com/`: server.URL + "/github/", `regex:^https://api\.github\.com/`: "http://127.0.0.1:9/", `regex:^https://mise-versions\.jdx\.dev/`: server.URL + "/versions/"})
	env := []string{
		"PATH=" + filepath.Join(caseDir, "bin") + ":" + os.Getenv("PATH"), "HOME=" + filepath.Join(caseDir, "home"), "CI=true",
		"TMPDIR=" + filepath.Join(caseDir, "runner"), "RUNNER_TEMP=" + filepath.Join(caseDir, "runner"),
		"GITHUB_ACTION_PATH=" + filepath.Join(root, ".github/actions/install-mise"), "TOOL_ROWS=" + rowName,
		"CONFIG=" + caseDir,
		"CI_TOOLS_MANIFEST=" + filepath.Join(caseDir, "ci-tools.yaml"), "CI_TOOLS_GITHUB_BASE=" + server.URL + "/github", "CI_TOOLS_GHCR_BASE=" + server.URL + "/ghcr",
		"MISE_DATA_DIR=" + filepath.Join(caseDir, "data"), "MISE_CACHE_DIR=" + filepath.Join(caseDir, "cache"), "MISE_CONFIG_DIR=" + filepath.Join(caseDir, "config"), "MISE_STATE_DIR=" + filepath.Join(caseDir, "state"),
		"MISE_TRUSTED_CONFIG_PATHS=" + caseDir, "MISE_YES=1", "MISE_COLOR=1", "MISE_URL_REPLACEMENTS=" + string(replacements),
		"http_proxy=http://127.0.0.1:9", "https_proxy=http://127.0.0.1:9", "HTTP_PROXY=http://127.0.0.1:9", "HTTPS_PROXY=http://127.0.0.1:9", "no_proxy=127.0.0.1", "NO_PROXY=127.0.0.1",
	}
	for _, file := range []string{"GITHUB_OUTPUT", "GITHUB_PATH", "GITHUB_ENV"} {
		path := filepath.Join(caseDir, file)
		spWrite(t, path, nil, 0o600)
		env = append(env, file+"="+path)
	}
	spEvidenceJSON(t, "environment.json", env)
	origin.env = env
	defer func() {
		server.Close()
		origin.restorePermissions(t)
		if origin.mount != nil {
			origin.mount.cleanup(t, env, caseDir)
		}
		spEvidenceJSON(t, "requests.json", origin.requests)
		spEvidenceJSON(t, "permission.json", origin.permissions)
		if len(origin.errors) != 0 {
			t.Errorf("fixture observations: %v", origin.errors)
		}
		err := filepath.WalkDir(caseDir, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.Type().IsRegular() && filepath.Dir(path) == caseDir {
				data := spRead(t, path)
				if entry.Name() == "trace.log" {
					// Xtrace prints shell variables, including the bearer, only because this test enables it.
					procEvidence(t, entry.Name(), procRedact(data, spBearer))
				} else {
					spEvidence(t, filepath.Base(path), data)
				}
			}
			return nil
		})
		if err != nil {
			t.Errorf("scan case artifacts: %v", err)
		}
	}()
	if fault == "local-write" {
		// A regular file blocks mkdir even for root, independently of directory permissions.
		path := filepath.Join(caseDir, "data/downloads/aqua-open-policy-agent-conftest")
		spWrite(t, path, []byte("a file blocks directory creation\n"), 0o600)
		errno := nmProbeErrno(path, nil)
		spEvidenceJSON(t, "local-write.json", map[string]any{"path": path, "write_errno": int(errno)})
		if errno != syscall.ENOTDIR && errno != syscall.EEXIST {
			t.Fatalf("blocked directory probe errno=%d, want ENOTDIR or EEXIST", errno)
		}
	}
	deviceTarget := filepath.Join(caseDir, "data/downloads/aqua-open-policy-agent-conftest", version, filepath.Base(primary))
	if fault == "full-device" {
		spMkdir(t, filepath.Dir(deviceTarget))
		if err := os.Symlink("/dev/full", deviceTarget); err != nil {
			t.Fatal(err)
		}
	}
	if fault == "enospc" || fault == "erofs" {
		origin.mount = nmNewMount(t, filepath.Join(caseDir, "data/downloads"), env, caseDir)
	}
	versionResult := procRun(t, procSpec{Args: []string{mise, "--version"}, Dir: caseDir, Env: env, Timeout: 10 * time.Second})
	nmProcessEvidence(t, "mise-version", []string{mise, "--version"}, versionResult)
	if versionResult.Status != 0 || versionResult.TimedOut {
		t.Fatal("real mise could not report its version")
	}
	nativeAgent := "mise/" + strings.TrimSpace(string(versionResult.Stdout)) + " bash"
	tracePath := filepath.Join(caseDir, "trace.log")
	trace, err := os.Create(tracePath)
	if err != nil {
		t.Fatal(err)
	}
	defer trace.Close()
	command := []string{"bash", "-x", filepath.Join(root, ".github/actions/install-mise/tools.sh")}
	if fault == "partial-write" {
		command = append([]string{"bash", "-c", `trap "" XFSZ && ulimit -f "$1" && shift && exec "$@"`, "partial-write", fmt.Sprint(nmFileLimit / 1024)}, command...)
	}
	bound := 45 * time.Second
	if fault == "full-device" {
		bound = 12 * time.Second
	}
	result := procRun(t, procSpec{Args: command, Dir: caseDir, Env: append(append([]string(nil), env...), "BASH_XTRACEFD=3"), Files: []*os.File{trace}, Timeout: bound})
	trace.Close()
	nmProcessEvidence(t, "output", command, result)
	fileLimit := 0
	if name == "partial-write" {
		fileLimit = nmFileLimit
	}
	spEvidenceJSON(t, "result.json", map[string]any{
		"command": command, "native_command": []string{mise, "install", "--locked", spec},
		"mise_version": strings.TrimSpace(string(versionResult.Stdout)), "sha256": digest,
		"parent_mise_color": "1", "file_size_limit": fileLimit,
		"exit": result.Status, "signal": int(result.Signal), "timed_out": result.TimedOut,
	})
	server.Close() // Join every handler before restoring permissions or removing a mount.
	origin.restorePermissions(t)
	if origin.mount != nil {
		if fault == "enospc" {
			origin.mount.observeFull(t)
		}
		origin.mount.cleanup(t, env, caseDir)
	}
	where := procRun(t, procSpec{Args: []string{mise, "where", spec}, Dir: caseDir, Env: env, Timeout: 10 * time.Second})
	nmProcessEvidence(t, "where", []string{mise, "where", spec}, where)
	lockAfter := spRead(t, filepath.Join(caseDir, "mise.lock"))
	spEvidence(t, "mise.lock.before", []byte(lock))
	spEvidence(t, "mise.lock.after", lockAfter)
	if !bytes.Equal(lockAfter, []byte(lock)) {
		t.Error("the action changed mise.lock")
	}
	var primaries, copies []*nmRequest
	for _, request := range origin.requests {
		if strings.HasPrefix(request.Path, "/github/") {
			primaries = append(primaries, request)
		}
		if strings.HasPrefix(request.Path, "/ghcr/") {
			copies = append(copies, request)
		}
	}
	output := string(result.Stdout) + string(result.Stderr)
	refused := name == "checksum" || name == "archive" || name == "local-write" || name == "permission-denied" || name == "partial-write" || name == "enospc" || name == "erofs"
	if name == "full-device" {
		refused = nmHasLine(string(result.Stdout), "mise ERROR Failed to install "+spec+": No space left on device (os error 28)")
		target, linkErr := os.Readlink(deviceTarget)
		spEvidenceJSON(t, "device.json", map[string]any{"target": deviceTarget, "symlink_after": linkErr == nil, "target_after": target, "native_enospc": refused, "timed_out": result.TimedOut, "invocation_requests": primaries})
		if len(copies) != 0 {
			t.Error("the device probe read the copy")
		}
		for _, request := range primaries {
			if request.UserAgent != nativeAgent {
				t.Error("the device probe made a non-native primary request")
			}
		}
		if !refused {
			t.Log("UNAVAILABLE: /dev/full ordinary download-target route produced no native ENOSPC; ENOSPC requires the owned hosted tmpfs case")
		}
	}
	if name != "full-device" || refused {
		want := 0
		if refused {
			want = 1
		}
		if result.TimedOut || result.Status != want {
			t.Errorf("action exit=%d timed_out=%v, want exit=%d\n%s", result.Status, result.TimedOut, want, procRedact([]byte(output), spBearer))
		}
	}
	installed := ""
	if where.Status == 0 && !where.TimedOut {
		installed = filepath.Join(strings.TrimSpace(string(where.Stdout)), "conftest")
	}
	installedPaths := nmInstalledPaths(t, filepath.Join(caseDir, "data/installs"))
	spEvidenceJSON(t, "installed.json", map[string]any{"where_exit": where.Status, "where_timed_out": where.TimedOut, "path": installed, "installed_paths": installedPaths})
	if refused {
		if where.Status == 0 || where.TimedOut || len(installedPaths) != 0 {
			t.Errorf("refused bytes left an installed tool: where=%d paths=%v", where.Status, installedPaths)
		}
		if len(copies) != 0 {
			t.Error("a refusal read the copy")
		}
		if strings.Contains(string(result.Stdout), "\x1b[") {
			t.Error("the captured native install log is coloured")
		}
		if name == "local-write" {
			if len(origin.requests) != 0 {
				t.Errorf("the local fault reached a source: %+v", origin.requests)
			}
			if !bytes.Contains(result.Stdout, []byte("Not a directory (os error 20)")) && !bytes.Contains(result.Stdout, []byte("File exists (os error 17)")) {
				t.Error("the regular-file obstruction produced no ENOTDIR/EEXIST diagnostic")
			}
		} else {
			if len(primaries) == 0 {
				t.Error("refusal observed no native primary request")
			}
			for _, request := range origin.requests {
				if request.UserAgent != nativeAgent {
					t.Errorf("a refusal made a non-native request: %+v", request)
				}
			}
		}
		if (name == "checksum" || name == "archive" || name == "erofs") && len(primaries) != 1 {
			t.Errorf("refusal primary count=%d, want 1", len(primaries))
		}
		if name == "permission-denied" {
			if len(origin.permissions) == 0 {
				t.Error("no denied directory observed")
			}
			for _, directory := range origin.permissions {
				if directory.WriteErrno != syscall.EACCES {
					t.Errorf("permission probe errno=%d, want EACCES", directory.WriteErrno)
				}
			}
		}
		if name == "permission-denied" || name == "erofs" {
			for _, line := range strings.Split(string(spRead(t, tracePath)), "\n") {
				if strings.HasPrefix(strings.TrimLeft(line, "+ "), "ci_tools_fetch ") {
					t.Error("the local write failure called ci_tools_fetch")
				}
			}
		}
		if name == "partial-write" {
			found := false
			for _, request := range primaries {
				found = found || request.PartialBytes == nmFileLimit
			}
			if !found {
				t.Error("native mise wrote no observed 256 KiB prefix")
			}
			if !bytes.Contains(where.Stderr, []byte("\x1b[")) {
				t.Error("the parent did not enable native mise colour")
			}
		}
		nmDiagnostic(t, name, rowName, spec, result)
	} else if !result.TimedOut && result.Status == 0 {
		if installed == "" {
			t.Fatalf("successful action has no installed tool: %s", procRedact(where.Stderr, spBearer))
		}
		installedBytes := spRead(t, installed)
		if !bytes.Equal(installedBytes, native) {
			t.Error("installed bytes differ from the host true fixture")
		}
		spEvidenceJSON(t, "installed-bytes.json", map[string]any{"path": installed, "sha256": fmt.Sprintf("%x", sha256.Sum256(installedBytes)), "bytes": len(installedBytes)})
		info, err := os.Stat(installed)
		if err != nil || info.Mode().Perm()&0o111 == 0 {
			t.Errorf("installed fixture is not executable: %v", err)
		}
		executed := procRun(t, procSpec{Args: []string{installed}, Dir: caseDir, Env: env, Timeout: 5 * time.Second})
		nmProcessEvidence(t, "execute", []string{installed}, executed)
		if executed.Status != 0 || executed.TimedOut {
			t.Error("installed fixture did not execute successfully")
		}
		if name == "outage" {
			failed, blob := false, false
			for _, request := range primaries {
				failed = failed || request.Status == 404
			}
			for _, request := range copies {
				blob = blob || strings.Contains(request.Path, "/blobs/") && request.BearerMatch
			}
			if !failed || !blob {
				t.Error("outage did not observe primary refusal and authenticated copy bytes")
			}
		} else if len(copies) != 0 {
			t.Error("successful non-outage read the copy")
		}
		if name == "healthy" && (len(primaries) != 1 || primaries[0].UserAgent != nativeAgent) {
			t.Error("healthy install did not make exactly one native primary request")
		}
		if name == "unknown" {
			if len(primaries) == 0 {
				t.Error("unknown native failure did not use the helper primary")
			}
			for _, request := range primaries {
				if request.Client != "helper-curl" {
					t.Error("unknown failure did not preserve helper fallback")
				}
			}
		}
	} else if name == "full-device" && where.Status == 0 {
		t.Error("unsuccessful device probe left an installation")
	}
	t.Logf("action exit=%d timed_out=%v; copy read=%v; installed=%v", result.Status, result.TimedOut, len(copies) != 0, installed != "")
}

func (origin *nmOrigin) serveHTTP(w http.ResponseWriter, r *http.Request) {
	origin.mu.Lock()
	defer origin.mu.Unlock()
	path, status, body := r.URL.Path, 404, []byte("Permission denied by the remote origin\n")
	if strings.HasPrefix(path, "/github/") && origin.name != "outage" {
		status, body = 200, origin.payload
		if origin.name == "checksum" {
			body = []byte("not the locked bytes\n")
		}
	} else if path == "/ghcr/token" {
		status, body = 200, []byte(`{"token":"`+spBearer+`"}`)
	} else if path == "/ghcr/v2/example/fixture/ci/blobs/sha256:"+origin.digest {
		status, body = 200, origin.payload
	}
	client := "other"
	if strings.HasPrefix(r.UserAgent(), "mise/") {
		client = "native-mise"
	} else if strings.HasPrefix(r.UserAgent(), "curl/") {
		client = "helper-curl"
	}
	request := &nmRequest{Method: r.Method, Path: path, Status: status, Bytes: len(body), UserAgent: r.UserAgent(), Client: client, AuthorizationPresent: r.Header.Get("Authorization") != "", BearerMatch: r.Header.Get("Authorization") == "Bearer "+spBearer}
	origin.requests = append(origin.requests, request)
	if strings.HasPrefix(path, "/github/") && client == "native-mise" {
		if origin.name == "permission-denied" {
			err := filepath.WalkDir(filepath.Join(origin.caseDir, "data/downloads"), func(path string, entry os.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if entry.IsDir() && path != filepath.Join(origin.caseDir, "data/downloads") {
					return origin.denyDirectory(path)
				}
				return nil
			})
			if err != nil {
				origin.errors = append(origin.errors, err.Error())
			}
		}
		if origin.name == "erofs" && !origin.mount.overlaid {
			origin.mount.readOnly(origin.t, origin.env, origin.caseDir)
		}
	}
	w.Header().Set("Content-Length", fmt.Sprint(len(body)))
	w.WriteHeader(status)
	if (origin.name == "partial-write" || origin.name == "full-device") && strings.HasPrefix(path, "/github/") && client == "native-mise" {
		watch, err := nmWatchDownloads(filepath.Join(origin.caseDir, "data/downloads"))
		if err != nil {
			origin.errors = append(origin.errors, err.Error())
			return
		}
		defer watch.Close()
		if _, err := w.Write(body[:nmFileLimit]); err != nil {
			return
		}
		if flush, ok := w.(http.Flusher); ok {
			flush.Flush()
		}
		prefix, err := nmAwaitPrefix(watch, filepath.Join(origin.caseDir, "data/downloads"), body[:nmFileLimit])
		if err == nil {
			request.PartialFile, request.PartialBytes = prefix, nmFileLimit
		} else if origin.name == "partial-write" {
			origin.errors = append(origin.errors, err.Error())
		}
		_, _ = w.Write(body[nmFileLimit:])
		return
	}
	_, _ = w.Write(body)
}

func nmDiagnostic(t *testing.T, name, row, spec string, result procResult) {
	t.Helper()
	var native string
	switch name {
	case "permission-denied":
		native = "Permission denied (os error 13)"
	case "partial-write":
		native = "File too large (os error 27)"
	case "enospc", "full-device":
		native = "No space left on device (os error 28)"
	case "erofs":
		native = "Read-only file system (os error 30)"
	}
	if native != "" {
		line := "mise ERROR Failed to install " + spec + ": " + native
		if !nmHasLine(string(result.Stdout), line) {
			t.Errorf("missing exact native diagnostic %q", line)
		}
		if name == "erofs" && bytes.Contains(result.Stdout, []byte("failed create_dir_all")) {
			t.Error("EROFS was only a directory-creation failure")
		}
	}
	var action string
	if name == "checksum" {
		action = "::error::install-mise: " + row + ": mise refused the bytes github-release served for " + spec + ", which are not the tarball mise.lock pins (its words above), so this step reads no copy"
	} else {
		marker, wording := "failed create_dir_all", "mise stopped on a local filesystem error while it installed "+spec+", in its words: "
		if name == "archive" {
			marker, wording = "failed to extract", "mise could not extract the archive it downloaded for "+spec+", in its words: "
		}
		for _, line := range strings.Split(string(result.Stdout), "\n") {
			if strings.HasPrefix(line, "mise ERROR ") && (strings.Contains(line, marker) || native != "" && line == "mise ERROR Failed to install "+spec+": "+native) {
				action = "::error::install-mise: " + row + ": " + wording + line + "; this step reads no copy"
			}
		}
	}
	if action == "" || !nmHasLine(string(result.Stderr), action) {
		t.Errorf("missing exact action refusal diagnostic\n%s", procRedact(result.Stderr, spBearer))
	}
}

func nmArchive(t *testing.T, native []byte, padded bool) []byte {
	t.Helper()
	var packed bytes.Buffer
	gz := gzip.NewWriter(&packed)
	archive := tar.NewWriter(gz)
	members := []struct {
		name string
		body []byte
		mode int64
	}{{"conftest", native, 0o755}}
	if padded {
		padding := make([]byte, 1024*1024)
		_, _ = rand.NewChaCha8([32]byte{}).Read(padding)
		members = append(members, struct {
			name string
			body []byte
			mode int64
		}{"padding", padding, 0o644})
	}
	for _, member := range members {
		if err := archive.WriteHeader(&tar.Header{Name: member.name, Size: int64(len(member.body)), Mode: member.mode}); err != nil {
			t.Fatal(err)
		}
		if _, err := archive.Write(member.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return packed.Bytes()
}

func (origin *nmOrigin) denyDirectory(path string) error {
	for _, record := range origin.permissions {
		if record.Path == path {
			return nil
		}
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	before := info.Mode().Perm()
	if err := os.Chmod(path, before&^0o222); err != nil {
		return err
	}
	origin.permissions = append(origin.permissions, nmPermission{Path: path, Before: before, Faulted: before &^ 0o222, WriteErrno: nmProbeErrno(path, nil)})
	return nil
}

func (origin *nmOrigin) restorePermissions(t *testing.T) {
	t.Helper()
	for _, record := range origin.permissions {
		if err := os.Chmod(record.Path, record.Before); err != nil && !os.IsNotExist(err) {
			t.Errorf("restore %s: %v", record.Path, err)
		}
		if info, err := os.Stat(record.Path); err == nil && info.Mode().Perm() != record.Before {
			t.Errorf("permission not restored: %s", record.Path)
		}
	}
}

func nmProbeErrno(dir string, body []byte) syscall.Errno {
	path := filepath.Join(dir, "write-probe")
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		_, err = file.Write(body)
		closeErr := file.Close()
		if err == nil {
			err = closeErr
		}
		_ = os.Remove(path)
	}
	if err == nil {
		return 0
	}
	if pathErr, ok := err.(*os.PathError); ok {
		if errno, ok := pathErr.Err.(syscall.Errno); ok {
			return errno
		}
	}
	return syscall.EIO
}

func nmInstalledPaths(t *testing.T, root string) []string {
	t.Helper()
	var paths []string
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if entry.Name() == "conftest" && !entry.IsDir() {
			paths = append(paths, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return paths
}

func nmHasLine(stream, line string) bool {
	return slices.Contains(strings.Split(stream, "\n"), line)
}
func nmProcessEvidence(t *testing.T, label string, command []string, result procResult) {
	t.Helper()
	spEvidenceJSON(t, label+".command.json", map[string]any{"command": command, "exit": result.Status, "signal": int(result.Signal), "timed_out": result.TimedOut})
	spEvidence(t, label+".log", result.Stdout)
	spEvidence(t, label+".stderr.log", result.Stderr)
}

// The inotify descriptor observes the download file's writes, not a timing guess about when a
// network flush has reached mise. Each newly made private directory joins the same watch.
func nmWatchDownloads(root string) (*os.File, error) {
	fd, err := syscall.InotifyInit1(syscall.IN_CLOEXEC | syscall.IN_NONBLOCK)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), "mise-download-events")
	if err := nmWatchDirectories(fd, root); err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}
func nmWatchDirectories(fd int, root string) error {
	return filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if entry.IsDir() {
			_, err = syscall.InotifyAddWatch(fd, path, syscall.IN_CREATE|syscall.IN_MODIFY|syscall.IN_MOVED_TO|syscall.IN_CLOSE_WRITE)
		}
		return err
	})
}
func nmAwaitPrefix(watch *os.File, root string, prefix []byte) (string, error) {
	deadline := time.Now().Add(10 * time.Second)
	if err := watch.SetReadDeadline(deadline); err != nil {
		return "", err
	}
	connection, err := watch.SyscallConn()
	if err != nil {
		return "", err
	}
	buffer := make([]byte, 64*1024)
	for {
		found := ""
		err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if os.IsNotExist(err) {
				return nil
			}
			if err != nil {
				return err
			}
			if entry.Type().IsRegular() {
				info, err := entry.Info()
				if os.IsNotExist(err) {
					return nil
				}
				if err != nil {
					return err
				}
				if info.Size() == int64(len(prefix)) {
					data, err := os.ReadFile(path)
					if err == nil && bytes.Equal(data, prefix) {
						found = path
					}
				}
			}
			return nil
		})
		if err != nil || found != "" {
			return found, err
		}
		var watchErr error
		if err := connection.Control(func(fd uintptr) {
			watchErr = nmWatchDirectories(int(fd), root)
		}); err != nil {
			return "", err
		}
		if watchErr != nil {
			return "", watchErr
		}
		if _, err := watch.Read(buffer); err != nil {
			return "", fmt.Errorf("waiting for native 256 KiB prefix: %w", err)
		}
	}
}
