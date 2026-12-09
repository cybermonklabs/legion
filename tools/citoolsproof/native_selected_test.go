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
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// spTools are the installer subjects with two-source rows on the native base.
// row.sh maps their names to this machine's rows.
var spTools = []string{"conftest", "oras", "jv"}

// spBearer is the dummy anonymous-pull token both native installer origins hand out;
// evidence carries none of its spellings.
const spBearer = "fixture-anonymous-pull"

// spClosedProxy is a loopback port nothing listens on, so a request that escapes the case's
// own origin is refused rather than reaching a network.
const spClosedProxy = "http://127.0.0.1:9"

// spHost is what every native case of this file reads: the checkout, the real pinned mise, this
// machine's row suffix and lock platform, and the root manifest as Conftest's YAML
// parser reads it at run time. The manifest stays the one authority; nothing here copies it.
type spHost struct {
	Root, Mise, Suffix, Platform string
	Manifest                     spManifest
}

type spManifest struct {
	Registry string           `json:"registry"`
	Tools    []map[string]any `json:"tools"`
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
	host := &spHost{Root: root, Suffix: "", Platform: "linux-x64"}
	if runtime.GOARCH == "arm64" {
		host.Suffix, host.Platform = "-aarch64", "linux-arm64"
	}
	if host.Mise, err = exec.LookPath("mise"); err != nil {
		t.Fatal("the real pinned mise is required on PATH as a declared carrier input")
	}
	parsed := spParse(t, root, "yaml", filepath.Join(root, ".github/ci-tools.yaml"))
	if err := json.Unmarshal(parsed, &host.Manifest); err != nil {
		t.Fatalf("the manifest Conftest parsed is not one JSON document: %v", err)
	}
	version := procRun(t, procSpec{Args: []string{host.Mise, "--version"}, Dir: root, Env: []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}, Timeout: 10 * time.Second})
	if err := CheckVersion(spField(t, host.row(t, "mise"+host.Suffix), "version"), version.Status, version.Stdout, version.Stderr); err != nil || version.TimedOut {
		t.Fatalf("the real mise does not answer its manifest pin: %v: %s%s", err, version.Stdout, version.Stderr)
	}
	spProcessEvidence(t, "mise-version", version)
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

// spFixture is one row's release tarball in the release's own layout: its executable prints the
// row's version and appends each call to CI_TOOLS_TEST_CALLS.
type spFixture struct {
	Tool, Row, Repo, Version, Binary, Spec, Path, Digest string
	Payload                                              []byte
}

// spSelected stages release fixtures and disposable mise configuration from the
// canonical manifest rows, with only the fixture archive digests substituted.
type spSelected struct {
	host                 *spHost
	fixtures             []*spFixture
	manifest, toml, lock []byte
	curl                 string
}

// spMember is the executable at the archive root of each installer's release tarball.
func spMember(repo string) (string, error) {
	switch repo {
	case "open-policy-agent/conftest":
		return "conftest", nil
	case "oras-project/oras":
		return "oras", nil
	case "santhosh-tekuri/jsonschema":
		return "jv", nil
	}
	return "", fmt.Errorf("no release layout for %s", repo)
}

func spNewSelected(t *testing.T, host *spHost) *spSelected {
	t.Helper()
	sel := &spSelected{host: host}
	var err error
	if sel.curl, err = exec.LookPath("curl"); err != nil {
		t.Fatal("real curl is required on PATH")
	}
	rows := []map[string]any{host.row(t, "mise"+host.Suffix)}
	var toml, lock strings.Builder
	toml.WriteString("[tools]\n")
	for _, tool := range spTools {
		row := host.row(t, tool+host.Suffix)
		primary, version := spField(t, row, "primary"), spField(t, row, "version")
		address, ok := strings.CutPrefix(primary, "https://github.com/")
		if !ok {
			t.Fatalf("%s's primary is no GitHub release asset: %s", tool, primary)
		}
		repo, _, _ := strings.Cut(address, "/releases/")
		archive := address[strings.LastIndexByte(address, '/')+1:]
		member, err := spMember(repo)
		if err != nil {
			t.Fatal(err)
		}
		binary := member[strings.LastIndexByte(member, '/')+1:]
		body := "#!/bin/sh\nprintf '%s %s\\n' " + spQuote(binary) + " \"$*\" >> \"${CI_TOOLS_TEST_CALLS:-/dev/null}\"\nprintf '%s\\n' " + spQuote(version) + "\n"
		payload := spPack(t, member, []byte(body), strings.HasSuffix(archive, ".tar.xz"))
		fixture := &spFixture{Tool: tool, Row: spField(t, row, "name"), Repo: repo, Version: version, Binary: binary, Spec: "aqua:" + repo + "@" + version, Path: "/github/" + address, Digest: spDigest(payload), Payload: payload}
		sel.fixtures = append(sel.fixtures, fixture)
		fixed := maps.Clone(row)
		fixed["digest"], fixed["max_time"] = fixture.Digest, 2
		rows = append(rows, fixed)
		fmt.Fprintf(&toml, "%q = %q\n", "aqua:"+repo, version)
		fmt.Fprintf(&lock, "[[tools.%q]]\nversion = %q\nbackend = %q\n[tools.%q.%q]\nchecksum = %q\nurl = %q\n", "aqua:"+repo, version, "aqua:"+repo, "aqua:"+repo, "platforms."+host.Platform, "sha256:"+fixture.Digest, primary)
	}
	toml.WriteString("[settings]\nregistry_floating = false\n[settings.aqua]\nbaked_registry = true\nregistries = []\n")
	if sel.manifest, err = json.MarshalIndent(map[string]any{"registry": "ghcr.io/example/fixture/ci", "tools": rows}, "", "  "); err != nil {
		t.Fatal(err)
	}
	sel.toml, sel.lock = []byte(toml.String()), []byte(lock.String())
	return sel
}

// spPack writes one executable member into a tar archive, compressed as the release compresses
// it: gzip in Go, xz through the standard xz command.
func spPack(t *testing.T, member string, body []byte, xz bool) []byte {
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
	if xz {
		if _, err := exec.LookPath("xz"); err != nil {
			t.Fatal("xz is required on PATH to pack a .tar.xz release fixture")
		}
		file := filepath.Join(t.TempDir(), "archive.tar")
		spWrite(t, file, raw.Bytes(), 0o600)
		packed := procRun(t, procSpec{Args: []string{"xz", "--format=xz", "--threads=1", "--stdout", file}, Dir: filepath.Dir(file), Env: []string{"PATH=" + os.Getenv("PATH")}, Timeout: 20 * time.Second})
		if packed.Status != 0 || packed.TimedOut || len(packed.Stdout) == 0 {
			t.Fatalf("xz exit=%d: %s", packed.Status, packed.Stderr)
		}
		return packed.Stdout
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

// rowsOf is the tool_rows value the row step writes for these tools: their rows, in the
// action's order whatever the list's, each once.
func (sel *spSelected) rowsOf(tools []string) string {
	var rows []string
	for _, fixture := range sel.fixtures {
		if slices.Contains(tools, fixture.Tool) {
			rows = append(rows, fixture.Row)
		}
	}
	return strings.Join(rows, " ")
}

func (sel *spSelected) fixture(tool string) *spFixture {
	for _, fixture := range sel.fixtures {
		if fixture.Tool == tool {
			return fixture
		}
	}
	return nil
}

// spRequest is one request the loopback origin answered, in the phase the case was in.
type spRequest struct {
	Phase                string `json:"phase"`
	Method               string `json:"method"`
	Path                 string `json:"path"`
	Status               int    `json:"status"`
	Client               string `json:"request_client"`
	AuthorizationPresent bool   `json:"authorization_present"`
}

// spOrigin serves each fixture's release path and its copy-service blob. A row's fault is
// `outage` (its release path answers 404) or `checksum` (its release path serves other bytes).
type spOrigin struct {
	mu       sync.Mutex
	phase    string
	fault    map[string]string
	served   map[string]*spFixture
	copies   map[string]*spFixture
	requests []spRequest
}

func (origin *spOrigin) setPhase(phase string) {
	origin.mu.Lock()
	defer origin.mu.Unlock()
	origin.phase = phase
}

func (origin *spOrigin) snapshot() []spRequest {
	origin.mu.Lock()
	defer origin.mu.Unlock()
	return slices.Clone(origin.requests)
}

func (origin *spOrigin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if r.Method == http.MethodConnect {
		path = r.Host
	}
	origin.mu.Lock()
	status, body := http.StatusNotFound, []byte("not served\n")
	if fixture := origin.served[path]; fixture != nil && origin.fault[fixture.Row] != "outage" {
		status, body = http.StatusOK, fixture.Payload
		if origin.fault[fixture.Row] == "checksum" {
			body = []byte("not the locked bytes\n")
		}
	} else if path == "/ghcr/token" {
		status, body = http.StatusOK, []byte(`{"token":"`+spBearer+`"}`)
	} else if fixture := origin.copies[path]; fixture != nil {
		status, body = http.StatusOK, fixture.Payload
	}
	client := "other"
	if strings.HasPrefix(r.UserAgent(), "mise/") {
		client = "native-mise"
	} else if strings.HasPrefix(r.UserAgent(), "curl/") {
		client = "helper-curl"
	}
	origin.requests = append(origin.requests, spRequest{Phase: origin.phase, Method: r.Method, Path: path, Status: status, Client: client, AuthorizationPresent: r.Header.Get("Authorization") != ""})
	origin.mu.Unlock()
	w.Header().Set("Content-Length", fmt.Sprint(len(body)))
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

type spObserved struct {
	Tools         string            `json:"tools"`
	Fault         map[string]string `json:"fault"`
	RowExit       int               `json:"row_exit"`
	RowTimedOut   bool              `json:"row_timed_out"`
	RowLog        string            `json:"row_log"`
	Outputs       map[string]string `json:"outputs"`
	ToolStepRuns  bool              `json:"tool_step_runs"`
	ToolsExit     *int              `json:"tools_exit"`
	ToolsTimedOut bool              `json:"tools_timed_out"`
	ToolsLog      string            `json:"tools_log"`
	Trace         string            `json:"-"`
	Installed     map[string]bool   `json:"installed"`
	Usable        map[string]bool   `json:"usable"`
	Installs      []string          `json:"installs"`
	Requests      []spRequest       `json:"requests"`
}

// spRunCase gives the action's row step this `tools` value with GITHUB_OUTPUT a real file, then,
// where the row step succeeded and the composite's `if: inputs.tools != 'none'` holds, the tool
// step on what the row step wrote (`tool_rows`, `url_replacements`), as the composite hands them.
// Each case owns fresh mise data, cache, config and state directories, HOME and a loopback origin;
// every other proxy route goes to a closed port. Then `mise where` checks each subject
// offline, and each installed tool runs through mise.
func spRunCase(t *testing.T, sel *spSelected, tools string, fault map[string]string) *spObserved {
	t.Helper()
	host := sel.host
	dir := t.TempDir()
	for _, sub := range []string{"runner", "home", "bin", "subject"} {
		spMkdir(t, filepath.Join(dir, sub))
	}
	spWrite(t, filepath.Join(dir, "ci-tools.yaml"), sel.manifest, 0o600) // JSON is a YAML document.
	config := filepath.Join(dir, "subject")
	spWrite(t, filepath.Join(config, "mise.toml"), sel.toml, 0o600)
	spWrite(t, filepath.Join(config, "mise.lock"), sel.lock, 0o600)
	// Only curl's retry wait is shortened, as the fetch helper's own harness does; curl itself
	// does every transfer.
	spWrite(t, filepath.Join(dir, "bin/curl"), []byte("#!/bin/sh\nexec "+spQuote(sel.curl)+" \"$@\" --retry-max-time 1\n"), 0o755)
	origin := &spOrigin{phase: "row", fault: fault, served: map[string]*spFixture{}, copies: map[string]*spFixture{}}
	for _, fixture := range sel.fixtures {
		origin.served[fixture.Path] = fixture
		origin.copies["/ghcr/v2/example/fixture/ci/blobs/sha256:"+fixture.Digest] = fixture
	}
	server := httptest.NewServer(origin)
	defer server.Close()
	env := map[string]string{
		"PATH": filepath.Join(dir, "bin") + ":" + os.Getenv("PATH"), "HOME": filepath.Join(dir, "home"), "CI": "true",
		"TMPDIR": filepath.Join(dir, "runner"), "RUNNER_TEMP": filepath.Join(dir, "runner"),
		"GITHUB_ACTION_PATH":   filepath.Join(host.Root, ".github/actions/install-mise"),
		"CI_TOOLS_MANIFEST":    filepath.Join(dir, "ci-tools.yaml"),
		"CI_TOOLS_GITHUB_BASE": server.URL + "/github", "CI_TOOLS_GHCR_BASE": server.URL + "/ghcr",
		"CI_TOOLS_TEST_CALLS": filepath.Join(dir, "calls.log"),
		"MISE_DATA_DIR":       filepath.Join(dir, "data"), "MISE_CACHE_DIR": filepath.Join(dir, "cache"),
		"MISE_CONFIG_DIR": filepath.Join(dir, "config"), "MISE_STATE_DIR": filepath.Join(dir, "state"),
		"MISE_TRUSTED_CONFIG_PATHS": dir + ":" + host.Root, "MISE_YES": "1",
		"http_proxy": spClosedProxy, "https_proxy": spClosedProxy, "HTTP_PROXY": spClosedProxy, "HTTPS_PROXY": spClosedProxy,
		"no_proxy": "127.0.0.1", "NO_PROXY": "127.0.0.1",
	}
	observed := &spObserved{Tools: tools, Fault: fault, Installed: map[string]bool{}, Usable: map[string]bool{}}
	defer func() {
		server.Close()
		observed.Requests = origin.snapshot()
		spEvidenceJSON(t, "observed.json", observed)
		// Xtrace prints shell variables, including the bearer, only because this test enables it.
		procEvidence(t, "trace.log", procRedact([]byte(observed.Trace), spBearer))
		if data, err := os.ReadFile(filepath.Join(dir, "calls.log")); err == nil {
			spEvidence(t, "calls.log", data)
		}
	}()

	output := filepath.Join(dir, "github-output")
	for _, commandFile := range []string{"GITHUB_PATH", "GITHUB_ENV"} {
		path := filepath.Join(dir, commandFile)
		spWrite(t, path, nil, 0o600)
		env[commandFile] = path
	}
	spWrite(t, output, nil, 0o600)
	rowEnv := maps.Clone(env)
	rowEnv["TOOLS"], rowEnv["GITHUB_OUTPUT"] = tools, output
	row := procRun(t, procSpec{Args: []string{"bash", filepath.Join(host.Root, ".github/actions/install-mise/row.sh")}, Dir: dir, Env: spEnvList(rowEnv), Timeout: 15 * time.Second})
	observed.RowExit, observed.RowTimedOut, observed.RowLog = row.Status, row.TimedOut, string(row.Stdout)+string(row.Stderr)
	spProcessEvidence(t, "row", row)
	observed.Outputs = map[string]string{}
	for _, line := range spLines(spRead(t, output)) {
		key, value, _ := strings.Cut(line, "=")
		observed.Outputs[key] = value
	}
	// GitHub compares expression strings ignoring case.
	observed.ToolStepRuns = row.Status == 0 && !row.TimedOut && !strings.EqualFold(tools, "none")
	if observed.ToolStepRuns {
		origin.setPhase("tools")
		toolEnv := maps.Clone(env)
		toolEnv["CONFIG"] = config
		toolEnv["TOOL_ROWS"], toolEnv["MISE_URL_REPLACEMENTS"] = observed.Outputs["tool_rows"], observed.Outputs["url_replacements"]
		toolEnv["BASH_XTRACEFD"] = "3"
		traceFile := filepath.Join(dir, "trace.log")
		trace, err := os.Create(traceFile)
		if err != nil {
			t.Fatal(err)
		}
		defer trace.Close()
		toolStep := procRun(t, procSpec{Args: []string{"bash", "-x", filepath.Join(host.Root, ".github/actions/install-mise/tools.sh")}, Dir: dir, Env: spEnvList(toolEnv), Files: []*os.File{trace}, Timeout: 60 * time.Second})
		if err := trace.Close(); err != nil {
			t.Fatal(err)
		}
		status := toolStep.Status
		observed.ToolsExit, observed.ToolsTimedOut, observed.ToolsLog = &status, toolStep.TimedOut, string(toolStep.Stdout)+string(toolStep.Stderr)
		observed.Trace = string(spRead(t, traceFile))
		spProcessEvidence(t, "tools", toolStep)
	}
	origin.setPhase("observe")
	offline := maps.Clone(env)
	offline["MISE_OFFLINE"], offline["MISE_EXEC_AUTO_INSTALL"] = "1", "false"
	// Where the tool step did not run, the installs directory read below shows that nothing was
	// installed, and mise is asked nothing.
	for _, fixture := range sel.fixtures {
		if !observed.ToolStepRuns {
			break
		}
		where := procRun(t, procSpec{Args: []string{host.Mise, "-C", config, "where", fixture.Spec}, Dir: dir, Env: spEnvList(offline), Timeout: 15 * time.Second})
		observed.Installed[fixture.Tool] = where.Status == 0 && !where.TimedOut
		if observed.Installed[fixture.Tool] {
			used := procRun(t, procSpec{Args: []string{host.Mise, "-C", config, "exec", fixture.Spec, "--", fixture.Binary, "--version"}, Dir: dir, Env: spEnvList(offline), Timeout: 15 * time.Second})
			observed.Usable[fixture.Tool] = used.Status == 0 && !used.TimedOut && slices.Equal(spLines(used.Stdout), []string{fixture.Version})
		}
	}
	if !bytes.Equal(spRead(t, filepath.Join(config, "mise.lock")), sel.lock) {
		t.Error("the action changed the caller-staged mise.lock")
	}
	for _, name := range []string{"mise.toml", "mise.lock"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("the action wrote %s in the caller's working directory: %v", name, err)
		}
	}
	observed.Installs = spInstalls(t, dir)
	return observed
}

// spInstalls lists the tool directories mise holds in the case's data directory.
func spInstalls(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(dir, "data/installs"))
	if os.IsNotExist(err) {
		return []string{}
	}
	if err != nil {
		t.Fatal(err)
	}
	installs := []string{}
	for _, entry := range entries {
		if entry.IsDir() {
			installs = append(installs, entry.Name())
		}
	}
	return installs
}

// spNamed is every request for this fixture: its release path or its copy's digest.
func spNamed(requests []spRequest, fixture *spFixture) []spRequest {
	var named []spRequest
	for _, request := range requests {
		if strings.Contains(request.Path, fixture.Repo) || strings.Contains(request.Path, fixture.Digest) {
			named = append(named, request)
		}
	}
	return named
}

func spInPhase(requests []spRequest, phases ...string) []spRequest {
	var held []spRequest
	for _, request := range requests {
		if slices.Contains(phases, request.Phase) {
			held = append(held, request)
		}
	}
	return held
}

// spPreparedExactly holds the case to this: the row step chose these tools' rows, in the action's
// order, the tool step installed each from its primary alone and each runs at its pin through
// mise, and no other tool was installed or asked of the origin.
func spPreparedExactly(t *testing.T, sel *spSelected, observed *spObserved, expected []string) {
	t.Helper()
	if observed.RowExit != 0 || observed.RowTimedOut {
		t.Fatalf("row step exit=%d timed_out=%v:\n%s", observed.RowExit, observed.RowTimedOut, observed.RowLog)
	}
	if got, want := observed.Outputs["tool_rows"], sel.rowsOf(expected); got != want {
		t.Errorf("tool_rows=%q, want %q", got, want)
	}
	if observed.ToolsExit == nil || *observed.ToolsExit != 0 || observed.ToolsTimedOut {
		t.Fatalf("tool step did not install the selection (exit=%s timed_out=%v):\n%s", spExit(observed.ToolsExit), observed.ToolsTimedOut, procRedact([]byte(observed.ToolsLog), spBearer))
	}
	usable := map[string]bool{}
	for _, fixture := range sel.fixtures {
		if got, want := observed.Installed[fixture.Tool], slices.Contains(expected, fixture.Tool); got != want {
			t.Errorf("%s installed=%v, want %v", fixture.Tool, got, want)
		}
		if slices.Contains(expected, fixture.Tool) {
			usable[fixture.Tool] = true
		}
	}
	if !maps.Equal(observed.Usable, usable) {
		t.Errorf("tools that run at their pin through mise: %v, want %v", observed.Usable, usable)
	}
	prepared := spInPhase(observed.Requests, "tools")
	for _, fixture := range sel.fixtures {
		asked := spNamed(prepared, fixture)
		if !slices.Contains(expected, fixture.Tool) {
			if len(asked) != 0 {
				t.Errorf("%s was asked of the origin: %+v", fixture.Tool, asked)
			}
			continue
		}
		gets := 0
		for _, request := range asked {
			if request.Path != fixture.Path || request.Status != http.StatusOK || request.Client != "native-mise" {
				t.Errorf("%s was not installed from its primary by mise alone: %+v", fixture.Tool, asked)
			}
			if request.Method == http.MethodGet {
				gets++
			}
		}
		if gets != 1 {
			t.Errorf("%s: %d GETs of its primary, want 1: %+v", fixture.Tool, gets, asked)
		}
	}
	for _, request := range prepared {
		if strings.HasPrefix(request.Path, "/ghcr/") {
			t.Errorf("the tool step read the copy service: %+v", request)
		}
	}
	if early := spInPhase(observed.Requests, "row", "observe"); len(early) != 0 {
		t.Errorf("requests outside the tool step: %+v", early)
	}
}

// TestSelectedPreparation drives install-mise's real row and tool steps with the real pinned
// mise against loopback release fixtures: rows, repeated names, none, the nine refused values,
// a primary outage and a checksum refusal.
func TestSelectedPreparation(t *testing.T) {
	host := spNewHost(t)
	sel := spNewSelected(t, host)
	selection := []string{"conftest", "oras", "jv"}

	t.Run("rows", func(t *testing.T) {
		observed := spRunCase(t, sel, "rows", nil)
		spPreparedExactly(t, sel, observed, spTools)
	})

	t.Run("repeated", func(t *testing.T) {
		observed := spRunCase(t, sel, "jv conftest\tjv\n  jv ", nil)
		spPreparedExactly(t, sel, observed, []string{"conftest", "jv"})
	})

	t.Run("none", func(t *testing.T) {
		observed := spRunCase(t, sel, "none", nil)
		if observed.RowExit != 0 || observed.Outputs["tool_rows"] != "" {
			t.Errorf("row step exit=%d tool_rows=%q:\n%s", observed.RowExit, observed.Outputs["tool_rows"], observed.RowLog)
		}
		if _, ok := observed.Outputs["tool_rows"]; !ok {
			t.Error("the row step wrote no tool_rows output")
		}
		if observed.ToolStepRuns {
			t.Error("the tool step ran for none")
		}
		if len(observed.Requests) != 0 || len(observed.Installs) != 0 {
			t.Errorf("none asked %+v and installed %v", observed.Requests, observed.Installs)
		}
	})
	t.Run("no-mise", func(t *testing.T) {
		clientDir := t.TempDir()
		client := filepath.Join(clientDir, "mise")
		if err := os.Symlink(host.Mise, client); err != nil {
			t.Fatal(err)
		}
		path := []string{clientDir}
		for _, directory := range filepath.SplitList(os.Getenv("PATH")) {
			if _, err := os.Stat(filepath.Join(directory, "mise")); os.IsNotExist(err) {
				path = append(path, directory)
			}
		}
		bash, err := exec.LookPath("bash")
		if err != nil {
			t.Fatal(err)
		}
		output := filepath.Join(t.TempDir(), "output")
		spWrite(t, output, nil, 0o600)
		command := procSpec{
			Args: []string{bash, filepath.Join(host.Root, ".github/actions/install-mise/row.sh")},
			Dir:  host.Root,
			Env: []string{"PATH=" + strings.Join(path, string(os.PathListSeparator)), "HOME=" + t.TempDir(), "TMPDIR=" + t.TempDir(),
				"TOOLS=none", "GITHUB_ACTION_PATH=" + filepath.Join(host.Root, ".github/actions/install-mise"), "GITHUB_OUTPUT=" + output},
			Timeout: 15 * time.Second,
		}
		// The same environment must succeed before only the declared client is removed.
		prepared := procRun(t, command)
		spProcessEvidence(t, "with-mise", prepared)
		if prepared.Status != 0 || prepared.TimedOut || len(spRead(t, output)) == 0 {
			t.Fatalf("with mise: exit=%d timed_out=%v:\n%s%s", prepared.Status, prepared.TimedOut, prepared.Stdout, prepared.Stderr)
		}
		if err := os.Remove(client); err != nil {
			t.Fatal(err)
		}
		spWrite(t, output, nil, 0o600)
		result := procRun(t, command)
		spProcessEvidence(t, "no-mise", result)
		if result.Status != 1 || result.TimedOut || !strings.Contains(string(result.Stderr), "::error::install-mise:") {
			t.Errorf("no mise refusal: exit=%d timed_out=%v:\n%s%s", result.Status, result.TimedOut, result.Stdout, result.Stderr)
		}
		if len(spRead(t, output)) != 0 {
			t.Error("the no-mise refusal wrote outputs")
		}
	})

	// Each refusal is a named diagnostic of the action, and a refused word is named in it; the
	// empty and blank values name no word.
	for _, tc := range []struct{ label, value, token string }{
		{"unknown", "jv helm", "helm"},
		{"locked", "locked", "locked"},
		{"empty", "", ""},
		{"blank", " \t\n ", ""},
		{"rows-and-name", "rows jv", "rows"},
		{"name-and-none", "jv none", "none"},
		{"version", "jv@6", "jv@6"},
		{"flag", "--force", "--force"},
		{"assignment", "shellcheck=0.10", "shellcheck=0.10"},
	} {
		t.Run("refused-"+tc.label, func(t *testing.T) {
			observed := spRunCase(t, sel, tc.value, nil)
			if observed.RowExit != 1 || observed.RowTimedOut {
				t.Fatalf("tools=%q: row step exit=%d timed_out=%v, want 1:\n%s", tc.value, observed.RowExit, observed.RowTimedOut, observed.RowLog)
			}
			var diagnostics []string
			for _, line := range strings.Split(observed.RowLog, "\n") {
				if text, ok := strings.CutPrefix(line, "::error::install-mise:"); ok {
					diagnostics = append(diagnostics, text)
				}
			}
			if len(diagnostics) == 0 || slices.ContainsFunc(diagnostics, func(text string) bool { return strings.TrimSpace(text) == "" }) {
				t.Errorf("tools=%q: no named install-mise diagnostic:\n%s", tc.value, observed.RowLog)
			}
			if tc.token != "" {
				// A word of a diagnostic, its quotes and punctuation aside.
				words := map[string]bool{}
				for _, text := range diagnostics {
					for _, word := range strings.Fields(strings.NewReplacer("'", " ", `"`, " ", ",", " ", ";", " ", ":", " ", "(", " ", ")", " ").Replace(text)) {
						words[word] = true
					}
				}
				if !words[tc.token] {
					t.Errorf("tools=%q: the diagnostic does not name %q: %q", tc.value, tc.token, diagnostics)
				}
			}
			if len(observed.Outputs) != 0 || observed.ToolStepRuns || observed.ToolsExit != nil {
				t.Errorf("tools=%q: outputs=%v tool step ran=%v", tc.value, observed.Outputs, observed.ToolStepRuns)
			}
			if len(observed.Requests) != 0 || len(observed.Installs) != 0 {
				t.Errorf("tools=%q: requests=%+v installs=%v before the refusal", tc.value, observed.Requests, observed.Installs)
			}
		})
	}

	t.Run("outage", func(t *testing.T) {
		jv := sel.fixture("jv")
		outageSelection := []string{"conftest", "jv"}
		observed := spRunCase(t, sel, strings.Join(outageSelection, " "), map[string]string{jv.Row: "outage"})
		if observed.ToolsExit == nil || *observed.ToolsExit != 0 {
			t.Fatalf("tool step exit=%s:\n%s", spExit(observed.ToolsExit), procRedact([]byte(observed.ToolsLog), spBearer))
		}
		installed, usable := map[string]bool{}, map[string]bool{}
		for _, tool := range spTools {
			installed[tool] = slices.Contains(outageSelection, tool)
			if installed[tool] {
				usable[tool] = true
			}
		}
		if !maps.Equal(observed.Installed, installed) || !maps.Equal(observed.Usable, usable) {
			t.Errorf("installed=%v usable=%v, want %v and %v", observed.Installed, observed.Usable, installed, usable)
		}
		asked := spNamed(observed.Requests, jv)
		if !slices.ContainsFunc(asked, func(r spRequest) bool {
			return r.Path == jv.Path && r.Status == http.StatusNotFound && r.Client == "native-mise"
		}) {
			t.Errorf("mise did not meet the outage of %s's primary: %+v", jv.Row, asked)
		}
		if !slices.ContainsFunc(asked, func(r spRequest) bool {
			return strings.HasSuffix(r.Path, jv.Digest) && r.Status == http.StatusOK && r.Client == "helper-curl"
		}) {
			t.Errorf("the helper did not read %s's copy: %+v", jv.Row, asked)
		}
		if named := spNamed(observed.Requests, sel.fixture("oras")); len(named) != 0 {
			t.Errorf("ORAS was asked of the origin: %+v", named)
		}
		if !slices.ContainsFunc(strings.Split(observed.Trace, "\n"), func(line string) bool {
			return strings.HasPrefix(strings.TrimLeft(line, "+ "), "ci_tools_fetch "+jv.Row+" ")
		}) {
			t.Errorf("the tool step made no ci_tools_fetch of %s", jv.Row)
		}
	})

	t.Run("checksum", func(t *testing.T) {
		oras := sel.fixture("oras")
		observed := spRunCase(t, sel, strings.Join(selection, " "), map[string]string{oras.Row: "checksum"})
		if observed.ToolsExit == nil || *observed.ToolsExit != 1 {
			t.Fatalf("tool step exit=%s, want 1:\n%s", spExit(observed.ToolsExit), procRedact([]byte(observed.ToolsLog), spBearer))
		}
		if !slices.ContainsFunc(strings.Split(observed.ToolsLog, "\n"), func(line string) bool {
			return strings.HasPrefix(line, "::error::install-mise: "+oras.Row+": mise refused the bytes ")
		}) {
			t.Errorf("no checksum refusal of %s:\n%s", oras.Row, observed.ToolsLog)
		}
		for _, request := range observed.Requests {
			if strings.HasPrefix(request.Path, "/ghcr/") {
				t.Errorf("a copy was read after the checksum refusal: %+v", request)
			}
		}
		// The loop stops at ORAS: Conftest is installed and jv is never requested.
		installed := map[string]bool{}
		for _, tool := range spTools {
			installed[tool] = tool == "conftest"
		}
		if !maps.Equal(observed.Installed, installed) {
			t.Errorf("installed=%v, want %v", observed.Installed, installed)
		}
		if named := spNamed(observed.Requests, sel.fixture("jv")); len(named) != 0 {
			t.Errorf("jv was asked of the origin after the refusal: %+v", named)
		}
	})
}

// spExit says what the tool step's exit was, or that the step did not run.
func spExit(status *int) string {
	if status == nil {
		return "not run"
	}
	return fmt.Sprint(*status)
}

func spDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func spQuote(value string) string { return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'" }

// spLines splits captured text into newline-delimited lines, dropping the final newline.
func spLines(data []byte) []string {
	text := strings.TrimSuffix(string(data), "\n")
	if text == "" {
		return []string{}
	}
	return strings.Split(text, "\n")
}

func spEnvList(env map[string]string) []string {
	list := make([]string, 0, len(env))
	for key, value := range env {
		list = append(list, key+"="+value)
	}
	sort.Strings(list)
	return list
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

// spEvidence scans a case artifact before keeping it with every fixture bearer spelling redacted.
func spEvidence(t *testing.T, name string, data []byte) {
	t.Helper()
	procCanaryEvidence(t, name, data, spBearer)
}

func spEvidenceJSON(t *testing.T, name string, value any) {
	t.Helper()
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	spEvidence(t, name, append(data, '\n'))
}

func spProcessEvidence(t *testing.T, label string, result procResult) {
	t.Helper()
	spEvidenceJSON(t, label+".status.json", map[string]any{"exit": result.Status, "signal": int(result.Signal), "timed_out": result.TimedOut})
	spEvidence(t, label+".stdout.log", result.Stdout)
	spEvidence(t, label+".stderr.log", result.Stderr)
}
