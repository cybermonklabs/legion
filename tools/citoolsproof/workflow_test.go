//go:build citoolsproof_workflow

// The workflow tests read what the real steps of the tool-fallback jobs left on their runner:
// the installed objects, the origin's request records, the fault proxy's log and the curl
// stand-in's records. The native graph compiles the binary, and each carrier captures
// standard discovery once before its first installation. A reading runs one named test:
//
//	"$CI_TOOLS_WORKFLOW_TEST" -test.list '^Test'
//	"$CI_TOOLS_WORKFLOW_TEST" -test.v -test.run '^TestInstalledTool$'
//
// A precompiled test binary exits 0 for a pattern that matches nothing, so each step first
// requires the exact name from its standard -test.list discovery.
//
// The one environment protocol the tests share:
//
//	RUNNER_TEMP       the work directory is $RUNNER_TEMP/ci-tools-proof (wfDir); the steps and
//	                  the tests share the files listed below.
//	GITHUB_WORKSPACE  the checkout whose manifest, actions and scripts are read; without
//	                  it a test walks up from its working directory to the checkout.
//	CASE              the case a reading is about: one name of the job's case table (wfJob).
//	                  The table, not the step, says which rows, callers and sources the case
//	                  holds, so a step cannot weaken what its case proves.
//	OUTCOME           the actual outcome of the step the case reads, ${{ steps.<id>.outcome }}.
//	INSTALLED         an installed object a caller documents only as a step output.
//	<NAME>, <NAME>_AT the outcome and the start mark (date +%s) of each install of a nowhere
//	                  group: NAME is the install in upper case with '-' written '_'.
//	CI_TOOLS_CONFTEST an absolute, already prepared Conftest; without it the tests prepare one
//	                  with .github/actions/install-model-tools/prepare-conftest.sh.
//	CI_TOOLS_MODELS   the absolute native-declared public models executable.
//	INSTALL_STATUS   the actual process status captured by steps.sh, separate from OUTCOME.
//	INSTALL_STARTED_AT, INSTALL_FINISHED_AT are that process's UTC marks.
//	CI_TOOLS_STEP_LOG the actual composite output, retained only by the test-side carrier.
//	CI_TOOLS_TEST_EVIDENCE_DIR optional, carrier-isolated directory for this reading's raw receipts.
//
// The architecture is the runner's own (runtime.GOARCH). The work directory holds payload/ (the
// staged payload tree), inventory.json (the inventory TestStagePayload derived), corrupt (the
// origin's corruption control), origin.jsonl (the origin's request records), fault.log (the
// fault proxy's output), curl.log (the ladder log; while it exists the stand-in shortens the
// fetches the job arranged to fail), single-corrupt (the declined row whose received bytes the
// stand-in changes), receipts.jsonl and single/ (the stand-in's single-source receipts and
// copies), mark.json (where both request logs stood when the last reading ended), records.jsonl
// (Observation records), cases.jsonl (one wfCaseRecord per passed reading), cached.json (the
// changed cached object of a cached corruption case) and hidden-oci-clients/ (the OCI clients
// the cold bootstrap of ORAS runs without).
//
// The copy of this binary on the job's PATH under the name curl is the stand-in curl (wfCurl).
package citoolsproof

//ci:reads .github/ci-tools.yaml wfManifest and wfDeriveInventory read the manifest through Conftest's YAML parser
//ci:reads .bun-version wfBunReading holds bun and bunx to the pinned version
//ci:reads .github/scripts/ci-tools.sh TestStagePayload fetches every staged row through it, and wfModelFootprint runs its Apalache reader
//ci:reads .github/actions/install-model-tools/* wfConftest prepares Conftest with prepare-conftest.sh, and TestModelConsumers runs install.sh
//ci:reads .github/actions/*/action.yml wfDeriveInventory requires every action caller the consumer mapping names to exist
//ci:reads .github/scripts/release-push.sh wfDeriveInventory requires the declined gitleaks caller to exist
//ci:reads MODULE.bazel wfDeriveInventory requires every caller the consumer mapping names to exist
//ci:reads rules/conftest/quint-pairing/* TestModelConsumers copies the pairing policy into its control checkout
//ci:reads tools/go.mod TestModelConsumers copies it into its control checkout
//ci:reads tools/citoolsproof/testdata/workflow/* wfDeriveInventory reads the consumer mapping and the jq program

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestMain gives the copy of this binary named curl its one role. Every other start runs tests.
func TestMain(m *testing.M) {
	if wfIsCurl() {
		os.Exit(wfCurl(os.Args[1:]))
	}
	os.Exit(m.Run())
}

func wfIsCurl() bool { return filepath.Base(os.Args[0]) == "curl" }

// wfCopyRefusal is what every workflow test asks before it starts a process that can reach the
// stand-in curl: a copy that carries the stand-in's name and runs tests is a build without
// TestMain, and each such test would start more copies.
func wfCopyRefusal() error {
	if wfIsCurl() {
		return errors.New("this process is the stand-in curl, and a stand-in runs no test")
	}
	return nil
}

func TestCopyRefusal(t *testing.T) {
	original := os.Args[0]
	t.Cleanup(func() { os.Args[0] = original })
	for _, name := range []string{"curl", "/tmp/bin/curl"} {
		os.Args[0] = name
		if err := wfCopyRefusal(); err == nil {
			t.Errorf("wfCopyRefusal with os.Args[0]=%q returned nil", name)
		}
	}
	os.Args[0] = "citoolsproof.test"
	if err := wfCopyRefusal(); err != nil {
		t.Errorf("wfCopyRefusal for a non-curl process: %v", err)
	}
}

// TestCopyHelp starts a marked copy with -h so a build without TestMain exits
// through testing's flag parser instead of recursively starting more copies.
func TestCopyHelp(t *testing.T) {
	if err := wfCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	copy := filepath.Join(root, "curl")
	if err := os.Symlink(self, copy); err != nil {
		t.Fatal(err)
	}
	curl, err := wfRealCurl(root)
	if err != nil {
		t.Fatal(err)
	}
	env := []string{"PATH=" + filepath.Dir(curl), "HOME=" + root, "TMPDIR=" + root, "RUNNER_TEMP=" + root, "LC_ALL=C"}
	real := procRun(t, procSpec{Args: []string{curl, "-h"}, Dir: root, Env: env, Timeout: 10 * time.Second})
	marked := procRun(t, procSpec{Args: []string{copy, "-h"}, Dir: root, Env: env, Timeout: 10 * time.Second})
	if real.TimedOut || marked.TimedOut || real.Status != 0 || marked.Status != real.Status || !bytes.Equal(marked.Stdout, real.Stdout) || !bytes.Equal(marked.Stderr, real.Stderr) {
		t.Fatalf("marked -h copy differs from real curl: real exit=%d stdout=%q stderr=%q; copy exit=%d stdout=%q stderr=%q", real.Status, real.Stdout, real.Stderr, marked.Status, marked.Stdout, marked.Stderr)
	}
}

// wfDir is the work directory every step and test of a fallback job shares.
func wfDir() string {
	if os.Getenv("RUNNER_TEMP") == "" {
		return ""
	}
	return filepath.Join(os.Getenv("RUNNER_TEMP"), "ci-tools-proof")
}

// wfMachine is the runner's machine word, the one the install actions pick their rows by.
func wfMachine(t testing.TB) string {
	t.Helper()
	machine, err := obsSelectedMachine("")
	if err != nil {
		t.Fatal(err)
	}
	return machine
}

// wfRoot is the checkout the job runs from.
func wfRoot(t testing.TB) string {
	t.Helper()
	if root := os.Getenv("GITHUB_WORKSPACE"); root != "" {
		if _, err := os.Stat(filepath.Join(root, ".github/ci-tools.yaml")); err == nil {
			return root
		}
	}
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, ".github/ci-tools.yaml")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no checkout holding .github/ci-tools.yaml above the working directory, and GITHUB_WORKSPACE names none")
		}
		dir = parent
	}
}

// wfExec runs one real process with this test's environment plus extra, and returns its exit
// status apart from its two streams.
func wfExec(t testing.TB, bound time.Duration, dir string, extra []string, args ...string) procResult {
	t.Helper()
	return procRun(t, procSpec{Args: args, Dir: dir, Env: append(os.Environ(), extra...), Timeout: bound})
}

// wfOutcomeExit reads the actual step status when the carrier supplies it, and keeps
// the independent Actions outcome consistent. Direct fixtures can supply the outcome alone.
func wfOutcomeExit(t testing.TB) int {
	t.Helper()
	if text := os.Getenv("INSTALL_STATUS"); text != "" {
		status, err := strconv.Atoi(text)
		if err != nil || status < 0 || status > 255 {
			t.Fatalf("INSTALL_STATUS is not a process status: %q", text)
		}
		if (status == 0) != (os.Getenv("OUTCOME") == "success") {
			t.Fatal("the recorded process status disagrees with the Actions outcome")
		}
		return status
	}
	switch outcome := os.Getenv("OUTCOME"); outcome {
	case "success":
		return 0
	case "failure":
		return 1
	default:
		t.Fatalf("OUTCOME is %q, which is no outcome of a step that ran", outcome)
		return -1
	}
}

func wfSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func wfAppendJSON(path string, value any) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	encodeErr := json.NewEncoder(file).Encode(value)
	closeErr := file.Close()
	return errors.Join(encodeErr, closeErr)
}

func wfWriteJSON(path string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	temporary := path + ".new"
	if err := os.WriteFile(temporary, append(data, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(temporary, path)
}

// wfEvidence uses the shared writer and canary transforms; the grant path is never an artifact.
func wfEvidence(t testing.TB, name string, data []byte) {
	t.Helper()
	if !procEvidenceEnabled() {
		return
	}
	var token []byte
	if path := os.Getenv("CI_COMPOSITE_GITHUB_TOKEN_FILE"); path != "" {
		var err error
		token, err = os.ReadFile(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal("cannot read the job-token grant for evidence protection")
		}
	}
	procCanaryEvidence(t, name, data, strings.TrimSpace(string(token)))
}

func wfEvidenceJSON(t testing.TB, name string, value any) {
	t.Helper()
	if !procEvidenceEnabled() {
		return
	}
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	wfEvidence(t, name, append(data, '\n'))
}

func wfSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}

// ---------------------------------------------------------------- windows

// wfMark is where both request logs stood when the last reading ended, and which test and case
// that reading was: the next install's window starts there. Probed is the fault log's size after
// the latest probe, where a refusal count starts; -1 before any probe.
type wfMark struct {
	Test   string    `json:"test"`
	ID     string    `json:"id"`
	At     time.Time `json:"at"`
	Origin int64     `json:"origin"`
	Fault  int64     `json:"fault"`
	Probed int64     `json:"probed"`
}

// wfProxyLine is one line of the fault proxy's own log, `ci-fault-proxy: <status> <method> <target>`.
// The proxy writes it before it answers, so it is in the log once the request has its answer.
type wfProxyLine struct {
	Status string
	Method string
	Target string
	Host   string
}

// wfReading is one reading of a job: the case it is about and the window of requests since the
// last reading ended. Its cleanup writes the next mark and, when the test passed, its case record.
// A setup or cleanup step between an install and its reading sets keep, and leaves the mark.
// originLogged says the origin's log existed when the reading began; a claim that the origin
// served nothing needs it, since a log the origin never wrote holds no request either.
type wfReading struct {
	t            *testing.T
	dir          string
	root         string
	id           string
	machine      string
	mark         wfMark
	window       ObservationWindow
	origin       []OriginRecord
	originLogged bool
	proxy        []wfProxyLine
	receipts     []SourceReceipt
	outcome      string
	probed       bool
	keep         bool
}

// wfCaseRecord is the domain record a passed reading writes: which case ran, on which machine,
// how its step ended, its window and the receipts the reading rested on. It holds no verdict.
type wfCaseRecord struct {
	Test         string            `json:"test"`
	Case         string            `json:"case"`
	Architecture string            `json:"architecture"`
	Outcome      string            `json:"outcome"`
	Window       ObservationWindow `json:"window"`
	Receipts     []SourceReceipt   `json:"receipts"`
}

// wfBegin opens a reading of the case CASE names.
func wfBegin(t *testing.T) *wfReading {
	t.Helper()
	return wfBeginCase(t, os.Getenv("CASE"))
}

func wfBeginCase(t *testing.T, id string) *wfReading {
	t.Helper()
	if err := wfCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	dir := wfDir()
	if dir == "" {
		t.Fatal("RUNNER_TEMP is not set, so there is no work directory of a fallback job to read")
	}
	if !obsWord(id) {
		t.Fatalf("CASE is %q, which names no case", id)
	}
	r := &wfReading{t: t, dir: dir, root: wfRoot(t), id: id, machine: wfMachine(t), outcome: os.Getenv("OUTCOME")}
	data, err := os.ReadFile(filepath.Join(dir, "mark.json"))
	if err != nil {
		t.Fatalf("no mark of the last reading (%v): TestStagePayload writes the first", err)
	}
	wfEvidence(t, "mark.input.json", data)
	if err := json.Unmarshal(data, &r.mark); err != nil || r.mark.At.IsZero() {
		t.Fatalf("malformed mark %s: %v", data, err)
	}
	r.window = ObservationWindow{ID: id, StartedAt: r.mark.At, EndedAt: time.Now().UTC()}
	if start := os.Getenv("INSTALL_STARTED_AT"); start != "" {
		started, startErr := time.Parse(time.RFC3339Nano, start)
		ended, endErr := time.Parse(time.RFC3339Nano, os.Getenv("INSTALL_FINISHED_AT"))
		if startErr != nil || endErr != nil || ended.Before(started) || ended.After(r.window.EndedAt) || ended.Sub(started) >= RefusalLimit {
			t.Fatalf("case %s has missing, malformed or out-of-bound process clocks: %q to %q", id, start, os.Getenv("INSTALL_FINISHED_AT"))
		}
		r.window.StartedAt = started
	}
	wfEvidenceJSON(t, "window.input.json", r.window)
	r.origin, r.originLogged = wfOriginRecords(t, filepath.Join(dir, "origin.jsonl"), r.mark.Origin, r.window)
	r.proxy = wfProxyLines(t, filepath.Join(dir, "fault.log"), r.mark.Fault)
	t.Cleanup(r.finish)
	return r
}

func (r *wfReading) finish() {
	t := r.t
	for _, name := range []string{"mise.toml", "mise.lock"} {
		before, err := os.ReadFile(filepath.Join(r.dir, name+".before"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		after, readErr := os.ReadFile(filepath.Join(r.dir, "subject-config", name))
		if err != nil || readErr != nil || !bytes.Equal(before, after) {
			t.Errorf("the caller-staged %s changed: %v %v", name, err, readErr)
		}
	}
	test, _, _ := strings.Cut(t.Name(), "/")
	next := wfMark{Test: test, ID: r.id, At: time.Now().UTC(), Origin: wfSize(filepath.Join(r.dir, "origin.jsonl")), Fault: wfSize(filepath.Join(r.dir, "fault.log")), Probed: r.mark.Probed}
	if r.probed {
		next.Probed = next.Fault
	}
	if !r.keep {
		if err := wfWriteJSON(filepath.Join(r.dir, "mark.json"), next); err != nil {
			t.Errorf("mark: %v", err)
		}
	}
	record := wfCaseRecord{Test: test, Case: r.id, Architecture: r.machine, Outcome: r.outcome, Window: r.window, Receipts: append([]SourceReceipt{}, r.receipts...)}
	// These are observations even when the reading failed; cases.jsonl stays successful-only.
	wfEvidenceJSON(t, "reading.json", record)
	wfEvidenceJSON(t, "mark.finish.json", next)
	wfEvidenceJSON(t, "origin.json", r.origin)
	wfEvidenceJSON(t, "proxy.json", r.proxy)
	if procEvidenceEnabled() {
		if data, err := os.ReadFile(filepath.Join(r.dir, "curl.log")); err == nil {
			// Both carriers clear this stream, so retain it for each reading.
			wfEvidence(t, "curl.log", data)
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Errorf("reading curl evidence: %v", err)
		}
	}
	if t.Failed() {
		return
	}
	if err := wfAppendJSON(filepath.Join(r.dir, "cases.jsonl"), record); err != nil {
		t.Errorf("case record: %v", err)
	}
}

// wfOriginRecords reads the origin's records written after offset and inside the window, and
// whether its log exists. The origin creates its log before it reports ready, so once it has
// started a missing log does not mean it served nothing: a reading that claims the origin served
// nothing fails without the log, while a reading that needs no origin record may begin without it.
func wfOriginRecords(t testing.TB, path string, offset int64, window ObservationWindow) ([]OriginRecord, bool) {
	t.Helper()
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false
	}
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	var records []OriginRecord
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	for {
		var record OriginRecord
		if err := decoder.Decode(&record); err == io.EOF {
			return records, true
		} else if err != nil {
			t.Fatalf("origin record after byte %d of %s: %v", offset, path, err)
		}
		if !record.Time.Before(window.StartedAt) && !record.Time.After(window.EndedAt) {
			records = append(records, record)
		}
	}
}

// wfProxyLines reads the fault proxy's lines after offset. Its log has no clock, so a line's
// window is the byte offset the last reading left.
func wfProxyLines(t testing.TB, path string, offset int64) []wfProxyLine {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	if offset > int64(len(data)) {
		t.Fatalf("%s holds %d bytes, fewer than the %d the last mark read", path, len(data), offset)
	}
	var lines []wfProxyLine
	for _, text := range strings.Split(string(data[offset:]), "\n") {
		fields := strings.Fields(strings.TrimPrefix(text, "ci-fault-proxy: "))
		if !strings.HasPrefix(text, "ci-fault-proxy: ") || len(fields) < 3 || strings.Trim(fields[0], "0123456789") != "" {
			continue
		}
		target := strings.TrimSuffix(fields[2], ":")
		host := strings.TrimPrefix(strings.TrimPrefix(target, "http://"), "https://")
		if cut := strings.IndexAny(host, ":/"); cut >= 0 {
			host = host[:cut]
		}
		lines = append(lines, wfProxyLine{Status: fields[0], Method: fields[1], Target: target, Host: strings.ToLower(host)})
	}
	return lines
}

// wfRouteSource is the source word of row that the origin serves on route.
func wfRouteSource(sources []string, route string) string {
	for _, source := range sources {
		if served, err := payloadRoute(source); err == nil && served == route {
			return source
		}
	}
	return ""
}

// rowReceipts are this window's observations about one row: every origin GET of it, and every
// 504 the fault proxy answered, which a row's install reads as its primary refused.
func (r *wfReading) rowReceipts(row InventoryRow, exit int) []SourceReceipt {
	var receipts []SourceReceipt
	for i, record := range r.origin {
		if record.Row != row.Row || record.Method != "GET" {
			continue
		}
		receipts = append(receipts, SourceReceipt{ID: fmt.Sprintf("origin-%d", i), WindowID: r.window.ID, Row: row.Row, Source: wfRouteSource(row.Sources, record.Route), Kind: "transfer", Host: "127.0.0.1", Method: record.Method, HTTPStatus: record.Status, ExitStatus: exit, Bytes: record.Bytes, Corrupt: record.Corrupted, ObservedAt: record.Time})
	}
	if len(row.Sources) == 2 {
		for i, line := range r.proxy {
			if line.Status == "504" {
				receipts = append(receipts, SourceReceipt{ID: fmt.Sprintf("fault-%d", i), WindowID: r.window.ID, Row: row.Row, Source: row.Sources[1], Kind: "proxy-refusal", Host: line.Host, Method: line.Method, HTTPStatus: 504, ObservedAt: r.window.EndedAt})
			}
		}
	}
	wfEvidenceJSON(r.t, row.Row+".source-receipts.json", receipts)
	return receipts
}

// refusalWindow holds a refusing install to RefusalLimit, from this window's start to now.
func (r *wfReading) refusalWindow(exit int) time.Duration {
	r.t.Helper()
	start := ClockReading{UnixSeconds: strconv.FormatInt(r.window.StartedAt.Unix(), 10)}
	end := ClockReading{UnixSeconds: strconv.FormatInt(time.Now().Unix(), 10)}
	elapsed, err := CheckRefusalWindow(start, end, exit)
	if err != nil {
		r.t.Errorf("case %s: %v", r.id, err)
	}
	return elapsed
}

// ---------------------------------------------------------------- manifest, inventory, payload

// wfConftest is a verified Conftest: the one CI_TOOLS_CONFTEST names, or the one the real
// prepare-conftest.sh prepares in the work directory's private cache.
func wfConftest(t testing.TB, root string) string {
	t.Helper()
	if prepared := os.Getenv("CI_TOOLS_CONFTEST"); prepared != "" {
		if !filepath.IsAbs(prepared) {
			t.Fatalf("CI_TOOLS_CONFTEST %q is not absolute", prepared)
		}
		return prepared
	}
	result := wfExec(t, 5*time.Minute, root, nil, "bash", filepath.Join(root, ".github/actions/install-model-tools/prepare-conftest.sh"), filepath.Join(wfDir(), "prerequisites"))
	prepared := strings.TrimSuffix(string(result.Stdout), "\n")
	if result.Status != 0 || !filepath.IsAbs(prepared) || strings.Contains(prepared, "\n") {
		t.Fatalf("prepare-conftest.sh exited %d with stdout %q: %s", result.Status, result.Stdout, result.Stderr)
	}
	return prepared
}

// wfParse is what Conftest's parser makes of one file, with its exit status read apart.
func wfParse(t testing.TB, conftest, root, parser, file string) []byte {
	t.Helper()
	result := wfExec(t, time.Minute, root, nil, conftest, "parse", "--parser", parser, file)
	if result.Status != 0 || !json.Valid(result.Stdout) {
		t.Fatalf("conftest parse --parser %s %s exited %d: %s", parser, file, result.Status, result.Stderr)
	}
	return result.Stdout
}

// wfManifestDoc is the part of the parsed manifest these tests read.
type wfManifestDoc struct {
	Tools    []PayloadRow `json:"tools"`
	Declined []struct {
		URL    string `json:"url"`
		Digest string `json:"digest"`
	} `json:"no_second_source"`
}

func wfManifest(t testing.TB, conftest, root string) wfManifestDoc {
	t.Helper()
	var manifest wfManifestDoc
	if err := json.Unmarshal(wfParse(t, conftest, root, "yaml", ".github/ci-tools.yaml"), &manifest); err != nil || len(manifest.Tools) == 0 {
		t.Fatalf("the parsed manifest holds no tools: %v", err)
	}
	return manifest
}

// wfDeriveInventory joins canonical manifest rows to actual consumers. Missing mappings
// remain unplaced errors. Installer subjects name their independent caller explicitly.
func wfDeriveInventory(t testing.TB, conftest, root string) Inventory {
	t.Helper()
	scratch := t.TempDir()
	manifest := filepath.Join(scratch, "manifest.json")
	if err := os.WriteFile(manifest, wfParse(t, conftest, root, "yaml", ".github/ci-tools.yaml"), 0o644); err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(root, "tools/citoolsproof/testdata/workflow")
	result := wfExec(t, time.Minute, root, nil, "jq", "--slurpfile", "consumers", filepath.Join(data, "consumers.json"), "-f", filepath.Join(data, "inventory.jq"), manifest)
	if result.Status != 0 {
		t.Fatalf("jq exited %d: %s", result.Status, result.Stderr)
	}
	inventory, err := DecodeInventory(bytes.NewReader(result.Stdout))
	if err != nil {
		t.Fatalf("the canonical inventory holds an install no record can prove: %v", err)
	}
	machine := wfMachine(t)
	for _, row := range inventory.Rows {
		if !slices.Contains(row.Architectures, machine) {
			continue
		}
		for _, caller := range row.Callers {
			path, _, _ := strings.Cut(caller, ":")
			if _, err := os.Stat(filepath.Join(root, path)); err != nil {
				t.Errorf("the consumer mapping names %s for %s, but this checkout holds no %s", caller, row.Row, path)
			}
		}
	}
	return inventory
}

// inventory is the inventory TestStagePayload derived for this job.
func (r *wfReading) inventory() Inventory {
	r.t.Helper()
	file, err := os.Open(filepath.Join(r.dir, "inventory.json"))
	if err != nil {
		r.t.Fatal(err)
	}
	defer file.Close()
	inventory, err := DecodeInventory(file)
	if err != nil {
		r.t.Fatal(err)
	}
	return inventory
}

func wfInventoryRow(inventory Inventory, name string) (InventoryRow, bool) {
	for _, row := range inventory.Rows {
		if row.Row == name {
			return row, true
		}
	}
	return InventoryRow{}, false
}

// tree is the payload tree TestStagePayload staged, with the manifest contract of every row of
// this machine: the rows the stage left out hold no bytes there, and are read by digest alone.
func (r *wfReading) tree() *PayloadTree {
	r.t.Helper()
	tree, err := OpenPayloadTree(filepath.Join(r.dir, "payload"))
	if err != nil {
		r.t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(r.dir, "rows.json"))
	if err != nil {
		r.t.Fatal(err)
	}
	var rows []PayloadRow
	if err := json.Unmarshal(data, &rows); err != nil || len(rows) == 0 {
		r.t.Fatalf("rows.json holds no manifest rows: %v", err)
	}
	tree.Rows = rows
	return tree
}

func wfPayloadRow(t testing.TB, tree *PayloadTree, name string) PayloadRow {
	t.Helper()
	for _, row := range tree.Rows {
		if row.Name == name {
			return row
		}
	}
	t.Fatalf("the manifest holds no row %s of this machine", name)
	return PayloadRow{}
}

// wfPinnedFile is the staged file that holds the bytes row.Digest pins.
func wfPinnedFile(tree *PayloadTree, row PayloadRow) (string, error) {
	file := filepath.Join(tree.Directory, payloadName(row.Primary))
	if row.SecondSource == "ghcr-mirror" {
		file = filepath.Join(tree.Directory, "sha256:"+row.Digest)
	}
	if row.PrimaryMember != "" || payloadName(row.Primary) == "" && row.SecondSource != "ghcr-mirror" {
		return "", fmt.Errorf("%s stages no standalone file of its pinned bytes", row.Name)
	}
	if err := payloadVerify(file, row.Digest); err != nil {
		return "", err
	}
	return file, nil
}

// wfPinnedDigest checks the installed bytes against the row, or a named member of its
// verified archive. A named-member reading never accepts the archive itself.
func wfPinnedDigest(tree *PayloadTree, row PayloadRow, installed, member string) (string, error) {
	digest, err := wfSHA256(installed)
	if err != nil {
		return "", err
	}
	if digest == row.Digest && (member == "" || member == row.PrimaryMember) {
		return digest, nil
	}
	archive, err := wfPinnedFile(tree, row)
	if err != nil {
		return "", fmt.Errorf("%s is not the %s row's bytes: %w", installed, row.Name, err)
	}
	if _, err := wfMemberWithDigest(archive, digest, member); err != nil {
		return "", fmt.Errorf("%s is not the %s row's installed member %q: %w", installed, row.Name, member, err)
	}
	return digest, nil
}

// wfMemberWithDigest finds a regular archive member with the given bytes. When member is
// nonempty only that member is eligible. A decompressor must finish successfully as well.
func wfMemberWithDigest(archive, digest, member string) (name string, resultErr error) {
	file, err := os.Open(archive)
	if err != nil {
		return "", err
	}
	defer file.Close()
	var magic [6]byte
	n, _ := file.ReadAt(magic[:], 0)
	hashOf := func(r io.Reader) (string, error) {
		hash := sha256.New()
		if _, err := io.Copy(hash, r); err != nil {
			return "", err
		}
		return hex.EncodeToString(hash.Sum(nil)), nil
	}
	if n >= 4 && bytes.Equal(magic[:4], []byte{'P', 'K', 3, 4}) {
		info, err := file.Stat()
		if err != nil {
			return "", err
		}
		reader, err := zip.NewReader(file, info.Size())
		if err != nil {
			return "", err
		}
		for _, entry := range reader.File {
			if !entry.Mode().IsRegular() || member != "" && entry.Name != member {
				continue
			}
			body, err := entry.Open()
			if err != nil {
				return "", err
			}
			got, err := hashOf(body)
			body.Close()
			if err != nil {
				return "", err
			}
			if got == digest {
				return entry.Name, nil
			}
		}
		return "", fmt.Errorf("no member of %s has sha256 %s", archive, digest)
	}
	var stream io.Reader = file
	if n >= 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		compressed, err := gzip.NewReader(file)
		if err != nil {
			return "", err
		}
		defer func() {
			_, drainErr := io.Copy(io.Discard, compressed)
			closeErr := compressed.Close()
			if drainErr != nil || closeErr != nil {
				name = ""
				resultErr = errors.Join(resultErr, fmt.Errorf("gzip extracting %s: drain: %v; close: %v", archive, drainErr, closeErr))
			}
		}()
		stream = compressed
	} else if n == 6 && bytes.Equal(magic[:], []byte{0xfd, '7', 'z', 'X', 'Z', 0}) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		xz := exec.CommandContext(ctx, "xz", "-dc", "--", archive)
		output, err := xz.StdoutPipe()
		if err != nil {
			return "", err
		}
		var stderr bytes.Buffer
		xz.Stderr = &stderr
		if err := xz.Start(); err != nil {
			return "", err
		}
		defer func() {
			_, drainErr := io.Copy(io.Discard, output)
			waitErr := xz.Wait()
			if drainErr != nil || waitErr != nil {
				name = ""
				resultErr = errors.Join(resultErr, fmt.Errorf("xz extracting %s: drain: %v; wait: %v; stderr: %s", archive, drainErr, waitErr, stderr.Bytes()))
			}
		}()
		stream = output
	}
	reader := tar.NewReader(stream)
	for {
		header, err := reader.Next()
		if err == io.EOF {
			return "", fmt.Errorf("no member of %s has sha256 %s", archive, digest)
		}
		if err != nil {
			return "", fmt.Errorf("%s: %w", archive, err)
		}
		if header.Typeflag != tar.TypeReg || member != "" && header.Name != member {
			continue
		}
		got, err := hashOf(reader)
		if err != nil {
			return "", err
		}
		if got == digest {
			return header.Name, nil
		}
	}
}

// ---------------------------------------------------------------- installed objects

// wfObject is one object a caller leaves, as the caller documents it.
type wfObject struct {
	Row     string
	Caller  string
	Path    func(*wfReading) (string, error)
	Version []string // the version command's arguments; nil for an object nothing runs
	Member  string   // required member of the row's archive; empty for a whole-object reading
	Mode    os.FileMode
	Exec    bool
	Check   func(*wfReading, string) error // a further reading of the object, such as jv's schema smoke
	// Written says the row's archive member is an installer that writes this object, as
	// elan-init writes elan: no digest pins what an installer writes, so the object is held to
	// the version it answers and recorded with the digest it has.
	Written bool
}

// wfInstall is one install case: the source its reading must observe and the objects it leaves.
type wfInstall struct {
	Test    string
	Source  string
	Java    bool // an install-model-tools case with java: true
	Objects func(inventory Inventory, machine string) []wfObject
}

// wfJob is one fallback job's case table: its install cases, and the rows of its machine whose
// bytes no case serves, which the stage does not fetch.
type wfJob struct {
	Installs map[string]wfInstall
	Unstaged []string
}

// wfJobs holds each architecture's job; each architecture's test file registers its own.
var wfJobs = map[string]*wfJob{}

func wfThisJob(t testing.TB, machine string) *wfJob {
	t.Helper()
	job := wfJobs[machine]
	if job == nil {
		t.Fatalf("no fallback job case table for %s", machine)
	}
	return job
}

func wfInstallCase(t testing.TB, machine, test, id string) wfInstall {
	t.Helper()
	install, ok := wfThisJob(t, machine).Installs[id]
	if !ok || install.Test != test {
		t.Fatalf("%s has no install case %q of %s", machine, id, test)
	}
	return install
}

// wfOnPath is the object the job's PATH resolves a command to, the place later steps run it from.
func wfOnPath(name string) func(*wfReading) (string, error) {
	return func(*wfReading) (string, error) { return exec.LookPath(name) }
}

// wfFromEnv is the object an environment variable the caller exported names.
func wfFromEnv(name string) func(*wfReading) (string, error) {
	return func(*wfReading) (string, error) {
		if value := os.Getenv(name); filepath.IsAbs(value) {
			return value, nil
		}
		return "", fmt.Errorf("%s names no absolute path", name)
	}
}

// wfOnPathAt requires the PATH to resolve name to exactly the path the caller documents.
func wfOnPathAt(name string, want func() string) func(*wfReading) (string, error) {
	return func(*wfReading) (string, error) {
		found, err := exec.LookPath(name)
		if err != nil {
			return "", err
		}
		if found != want() {
			return "", fmt.Errorf("%s resolves to %s, not %s, a shim or another install", name, found, want())
		}
		return found, nil
	}
}

func wfHome(rel string) func() string {
	return func() string { home, _ := os.UserHomeDir(); return filepath.Join(home, rel) }
}

// wfBazelObjects reads setup-bazel's wrapper, seeded native binary and optional diff tool.
// Running the wrapper's --version also proves it uses the seeded cache without a server.
func wfBazelObjects(_ Inventory, machine string) []wfObject {
	suffix := ""
	if machine == "aarch64" {
		suffix = "-aarch64"
	}
	return []wfObject{
		{Row: "bazelisk" + suffix, Caller: ".github/actions/setup-bazel", Path: wfOnPath("bazel"), Exec: true},
		{Row: "bazel" + suffix, Caller: ".github/actions/setup-bazel", Exec: true, Version: []string{"--version"},
			Path: func(r *wfReading) (string, error) {
				row := wfPayloadRow(r.t, r.tree(), "bazel"+suffix)
				return filepath.Join(os.Getenv("BAZELISK_HOME"), "downloads/sha256", row.Digest, "bin/bazel"), nil
			},
			Check: func(r *wfReading, _ string) error {
				answer := wfVersionOf(r.t, "bazel"+suffix, "bazel", []string{"--version"})
				return CheckVersion(wfPayloadRow(r.t, r.tree(), "bazel"+suffix).Version, answer.Status, answer.Stdout, answer.Stderr)
			}},
		{Row: "bazel-diff" + suffix, Caller: ".github/actions/setup-bazel", Path: wfOnPath("bazel-diff"), Exec: true, Version: []string{"--version"}},
	}
}

// wfMiseRows are the mise tool objects of install-mise's tools: rows on this machine, found
// with mise's offline, installed-only lookups, in the inventory's order.
func wfMiseRows(inventory Inventory, machine string, only ...string) []wfObject {
	tuples, _ := RequiredTuples(inventory, machine)
	var objects []wfObject
	for _, tuple := range tuples {
		if tuple.Caller != ".github/actions/install-mise:rows" || len(only) > 0 && !slices.Contains(only, tuple.Row) {
			continue
		}
		row := tuple.Row
		member := ""
		if slices.Contains([]string{"conftest", "oras"}, strings.TrimSuffix(row, "-aarch64")) {
			member = strings.TrimSuffix(row, "-aarch64")
		}
		objects = append(objects, wfObject{Row: row, Caller: tuple.Caller, Path: func(r *wfReading) (string, error) { return r.miseInstalled(row) }, Version: wfMiseVersion[strings.TrimSuffix(row, "-aarch64")], Member: member, Exec: true, Check: wfMiseCheck(row)})
	}
	return objects
}

// wfMiseVersion is each mise row tool's version command; jv prints no release version and is
// read by what it does instead (wfJVSmoke).
var wfMiseVersion = map[string][]string{"conftest": {"--version"}, "oras": {"version"}}

// wfVersionAnswer keeps only the line the tool documents as its own release version.
// Dependency versions and later banner lines cannot satisfy another tool's pin.
func wfVersionAnswer(row string, stdout []byte) []byte {
	prefix := ""
	switch strings.TrimSuffix(row, "-aarch64") {
	case "conftest":
		prefix = "Conftest: "
	case "oras":
		prefix = "Version:"
	default:
		return stdout
	}
	var selected []string
	for _, line := range strings.Split(string(stdout), "\n") {
		if value, ok := strings.CutPrefix(line, prefix); ok {
			selected = append(selected, strings.TrimLeft(value, " "))
		}
	}
	return []byte(strings.Join(selected, "\n"))
}

func wfMiseCheck(row string) func(*wfReading, string) error {
	if strings.TrimSuffix(row, "-aarch64") == "jv" {
		return func(r *wfReading, path string) error { return wfJVSmoke(r.t, path) }
	}
	return nil
}

// wfMiseSpec is the spec install-mise installs a row's tool under: mise's aqua name, which is the
// release repository the row's primary names, at the row's version.
func wfMiseSpec(row PayloadRow) (string, error) {
	repo, ok := strings.CutPrefix(row.Primary, "https://github.com/")
	repo, _, found := strings.Cut(repo, "/releases/")
	if !ok || !found {
		return "", fmt.Errorf("the %s row's primary %q names no GitHub release", row.Name, row.Primary)
	}
	return "aqua:" + repo + "@" + row.Version, nil
}

// wfMiseEntry is where mise keeps its install of a spec: the version's entry in the tool's
// directory, which mise names after the spec with its `:` and `/` written `-`.
func wfMiseEntry(spec string) string {
	tool, version, _ := strings.Cut(spec, "@")
	return filepath.Join(wfMiseData(), "installs", strings.NewReplacer(":", "-", "/", "-").Replace(tool), version)
}

// wfMiseHolds is mise's own install of the spec: that entry, a directory mise installed or the
// link `mise link` made, whose target may be gone.
func wfMiseHolds(spec string) bool {
	_, err := os.Lstat(wfMiseEntry(spec))
	return err == nil
}

// wfMiseData is the data directory mise and install-mise read: MISE_DATA_DIR, then
// $XDG_DATA_HOME/mise, then ~/.local/share/mise.
func wfMiseData() string {
	if data := os.Getenv("MISE_DATA_DIR"); data != "" {
		return data
	}
	base := os.Getenv("XDG_DATA_HOME")
	if base == "" {
		home, _ := os.UserHomeDir()
		base = filepath.Join(home, ".local/share")
	}
	return filepath.Join(base, "mise")
}

func (r *wfReading) miseInstalled(row string) (string, error) {
	spec, err := wfMiseSpec(wfPayloadRow(r.t, r.tree(), row))
	if err != nil {
		return "", err
	}
	offline := []string{"MISE_OFFLINE=1"}
	if where := wfExec(r.t, time.Minute, r.root, offline, "mise", "where", spec); where.Status != 0 {
		return "", fmt.Errorf("mise where %s exited %d: %s", spec, where.Status, where.Stderr)
	}
	which := wfExec(r.t, time.Minute, r.root, offline, "mise", "which", "--tool", spec, strings.TrimSuffix(row, "-aarch64"))
	path := strings.TrimSuffix(string(which.Stdout), "\n")
	if which.Status != 0 || !filepath.IsAbs(path) {
		return "", fmt.Errorf("mise which --tool %s exited %d with %q: %s", spec, which.Status, which.Stdout, which.Stderr)
	}
	return path, nil
}

// wfStageSubjects stages one disposable configuration for the three independent subjects.
// Its URLs, versions and archive checksums come only from the canonical rows.
func wfStageSubjects(t testing.TB, tree *PayloadTree, machine, dir string) {
	t.Helper()
	suffix, platform := "", "linux-x64"
	if machine == "aarch64" {
		suffix, platform = "-aarch64", "linux-arm64"
	}
	var toml, lock strings.Builder
	toml.WriteString("[tools]\n")
	for _, tool := range []string{"conftest", "oras", "jv"} {
		row := wfPayloadRow(t, tree, tool+suffix)
		spec, err := wfMiseSpec(row)
		if err != nil {
			t.Fatal(err)
		}
		backend, _, _ := strings.Cut(spec, "@")
		fmt.Fprintf(&toml, "%q = %q\n", backend, row.Version)
		fmt.Fprintf(&lock, "[[tools.%q]]\nversion = %q\nbackend = %q\n[tools.%q.%q]\nchecksum = %q\nurl = %q\n", backend, row.Version, backend, backend, "platforms."+platform, "sha256:"+row.Digest, row.Primary)
	}
	toml.WriteString("[settings]\nregistry_floating = false\n[settings.aqua]\nbaked_registry = true\nregistries = []\n")
	if err := os.MkdirAll(filepath.Join(dir, "subject-config"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"mise.toml": toml.String(), "mise.lock": lock.String()} {
		for _, path := range []string{filepath.Join(dir, "subject-config", name), filepath.Join(dir, name+".before")} {
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// wfJVSmoke reads jv by what it does: it passes an instance a schema allows and refuses one the
// schema does not, each exit status read apart from the streams.
func wfJVSmoke(t testing.TB, jv string) error {
	smoke := t.TempDir()
	for name, body := range map[string]string{"schema.json": `{"required":["name"]}`, "allowed.json": `{"name":"jv"}`, "refused.json": `{}`} {
		if err := os.WriteFile(filepath.Join(smoke, name), []byte(body+"\n"), 0o644); err != nil {
			return err
		}
	}
	if allowed := wfExec(t, time.Minute, smoke, nil, jv, "schema.json", "allowed.json"); allowed.Status != 0 {
		return fmt.Errorf("jv refused an instance its schema allows (exit %d): %s", allowed.Status, allowed.Stderr)
	}
	if refused := wfExec(t, time.Minute, smoke, nil, jv, "schema.json", "refused.json"); refused.Status == 0 {
		return errors.New("jv accepted the deliberately invalid instance")
	}
	return nil
}

var wfVersionSequence int

// wfVersionOf keeps the actual command and separate process facts before any version assertion.
// Readings are serial; the sequence also separates repeated commands within a model subtest.
// With no evidence directory it builds no receipt label or record.
func wfVersionOf(t testing.TB, row, path string, args []string, extra ...string) procResult {
	t.Helper()
	label := ""
	if procEvidenceEnabled() {
		wfVersionSequence++
		label = fmt.Sprintf("version-%04d-%s", wfVersionSequence, row)
	}
	executable, err := exec.LookPath(path)
	if label != "" {
		wfEvidenceJSON(t, label+".command.json", map[string]any{
			"case": os.Getenv("CASE"), "row": row, "command": append([]string{path}, args...), "executable": executable,
		})
		if err != nil {
			wfEvidence(t, label+".lookup-error.log", []byte(err.Error()+"\n"))
		}
	}
	if err != nil {
		return procResult{Status: -1, Stderr: []byte(err.Error())}
	}
	result := wfExec(t, time.Minute, "", extra, append([]string{path}, args...)...)
	if label != "" {
		wfEvidence(t, label+".stdout.log", result.Stdout)
		wfEvidence(t, label+".stderr.log", result.Stderr)
		wfEvidenceJSON(t, label+".status.json", map[string]any{"exit": result.Status, "signal": int(result.Signal), "timed_out": result.TimedOut})
	}
	return result
}

// observe reads one installed object and writes its Observation: the object, its pin, its
// source in this window and its version are read before anything is written.
func (r *wfReading) observe(inventory Inventory, tree *PayloadTree, source string, object wfObject, exit int) error {
	r.t.Helper()
	row, ok := wfInventoryRow(inventory, object.Row)
	if !ok {
		return fmt.Errorf("no inventory row %s", object.Row)
	}
	receipts := r.rowReceipts(row, exit)
	path, err := object.Path(r)
	if err != nil {
		return fmt.Errorf("%s: %w", object.Row, err)
	}
	staged := wfPayloadRow(r.t, tree, object.Row)
	var pinned string
	if object.Written {
		if object.Version == nil {
			return fmt.Errorf("%s: an object an installer writes is held by its version, and the case names no version command", object.Row)
		}
		pinned, err = wfSHA256(path)
	} else {
		pinned, err = wfPinnedDigest(tree, staged, path, object.Member)
	}
	if err != nil {
		return err
	}
	request := InstallRequest{Case: r.id, Tuple: Tuple{object.Row, r.machine, object.Caller}, Inventory: inventory, Window: r.window, ExitStatus: exit, InstalledPath: path, PinnedDigest: pinned, ExpectedMode: object.Mode, Executable: object.Exec, ExpectedSource: source, Receipts: receipts}
	if object.Version != nil {
		version := wfVersionOf(r.t, object.Row, path, object.Version)
		request.VersionPin, request.VersionExitStatus, request.VersionStdout, request.VersionStderr = staged.Version, version.Status, wfVersionAnswer(object.Row, version.Stdout), version.Stderr
	}
	if object.Check != nil {
		if err := object.Check(r, path); err != nil {
			return fmt.Errorf("%s: %w", object.Row, err)
		}
	}
	var record bytes.Buffer
	observation, err := ObserveInstall(&record, request)
	if err != nil {
		return fmt.Errorf("%s at %s: %w", object.Row, path, err)
	}
	if err := wfAppendRaw(filepath.Join(r.dir, "records.jsonl"), record.Bytes()); err != nil {
		return err
	}
	r.receipts = append(r.receipts, observation.SourceReceipt)
	r.t.Logf("%s %s %s: %s from %s, sha256 %s, mode %o", observation.Row, observation.Architecture, observation.Caller, observation.InstalledPath, observation.SourceReceipt.Source, observation.Digest, observation.Mode)
	return nil
}

func wfAppendRaw(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(data)
	return errors.Join(writeErr, file.Close())
}

// readInstall reads every object of the case's install and writes one Observation for each.
func (r *wfReading) readInstall(test string) {
	r.t.Helper()
	install := wfInstallCase(r.t, r.machine, test, r.id)
	exit := wfOutcomeExit(r.t)
	inventory, tree := r.inventory(), r.tree()
	objects := install.Objects(inventory, r.machine)
	if len(objects) == 0 {
		r.t.Fatalf("case %s names no installed object", r.id)
	}
	for _, object := range objects {
		if err := r.observe(inventory, tree, install.Source, object, exit); err != nil {
			r.t.Errorf("case %s: %v", r.id, err)
		}
	}
}

// ---------------------------------------------------------------- Bun

// wfBunRow is the Bun row setup-bun's host detection picks on this runner: its upstream action
// and the action itself read /proc/cpuinfo for avx2 on x86_64.
func wfBunRow(machine string) string {
	if machine == "aarch64" {
		return "bun-linux-aarch64"
	}
	if cpuinfo, err := os.ReadFile("/proc/cpuinfo"); err == nil && bytes.Contains(cpuinfo, []byte("avx2")) {
		return "bun-linux-x64"
	}
	return "bun-linux-x64-baseline"
}

// wfBunReading holds the bun on PATH and the bunx beside it to .bun-version: both answer the
// pinned version exactly, and bunx runs the same bytes as bun.
func wfBunReading(r *wfReading, bun string) error {
	pinned, err := os.ReadFile(filepath.Join(r.root, ".bun-version"))
	if err != nil {
		return err
	}
	pin := strings.TrimSpace(string(pinned))
	row := wfBunRow(r.machine)
	var problems []error
	for _, name := range []string{"bun", "bunx"} {
		path, err := exec.LookPath(name)
		if err != nil {
			problems = append(problems, fmt.Errorf("no runnable %s on this job's PATH: %w", name, err))
			continue
		}
		version := wfVersionOf(r.t, row, path, []string{"--version"})
		if version.Status != 0 || strings.TrimSpace(string(version.Stdout)) != pin {
			problems = append(problems, fmt.Errorf("%s exited %d answering %q; .bun-version pins %s", path, version.Status, version.Stdout, pin))
		}
		got, err := wfSHA256(path)
		want, wantErr := wfSHA256(bun)
		if err != nil || wantErr != nil || got != want {
			problems = append(problems, fmt.Errorf("%s does not run the bytes of %s", path, bun))
		}
	}
	return errors.Join(problems...)
}

func wfBunObject(row string) wfObject {
	return wfObject{Row: row, Caller: ".github/actions/setup-bun", Path: wfOnPathAt("bun", wfHome(".bun/bin/bun")), Mode: 0o755, Exec: true, Check: wfBunReading}
}

// ---------------------------------------------------------------- model tools

// wfModelRows are the model rows of this machine, in install.sh's order.
func wfModelRows(machine string) (quint, evaluator, conftest, jre string) {
	suffix := ""
	if machine == "aarch64" {
		suffix = "-aarch64"
	}
	return "quint" + suffix, "quint-evaluator" + suffix, "conftest" + suffix, "temurin-jre" + suffix
}

// wfModelLayout is the footprint install.sh documents for a tools directory.
type wfModelLayout struct {
	Dir, Quint, Home, Evaluator, JRE, Apalache string
	Versions                                   map[string]string
	Rows                                       []string
	Paths                                      []string
	Assignments                                string
}

func wfModelFootprint(t testing.TB, tree *PayloadTree, machine, dir string, java bool) wfModelLayout {
	t.Helper()
	qrow, erow, _, jrow := wfModelRows(machine)
	version := func(row string) string { return wfPayloadRow(t, tree, row).Version }
	l := wfModelLayout{Dir: dir, Home: filepath.Join(dir, "quint-home"), Versions: map[string]string{}}
	l.Quint = filepath.Join(dir, "quint-"+version(qrow), "quint")
	l.Evaluator = filepath.Join(l.Home, "rust-evaluator-v"+version(erow))
	l.Rows = []string{qrow, erow}
	l.Paths = []string{filepath.Dir(l.Quint), l.Evaluator}
	l.Assignments = fmt.Sprintf("QUINT=%s\nQUINT_VERSION=%s\nQUINT_HOME=%s\nQUINT_EVALUATOR_VERSION=%s\n", l.Quint, version(qrow), l.Home, version(erow))
	if java {
		l.JRE = filepath.Join(dir, "jre-"+version(jrow))
		l.Apalache = filepath.Join(l.Home, "apalache-dist-"+version("apalache"), "apalache")
		l.Rows = append(l.Rows, jrow, "apalache")
		l.Paths = append(l.Paths, l.JRE, filepath.Dir(l.Apalache))
		l.Assignments += fmt.Sprintf("JAVA_HOME=%s\nAPALACHE_VERSION=%s\n", l.JRE, version("apalache"))
	}
	for _, row := range l.Rows {
		l.Versions[row] = version(row)
	}
	return l
}

// check reads the installed footprint: each marker holds its row's digest, each executable is
// mode 755, Quint answers its version, and with Java the JRE, Apalache and the Apalache reader
// child that tools/models runs each answer theirs.
func (l wfModelLayout) check(t testing.TB, tree *PayloadTree, root string) error {
	var problems []error
	for i, row := range l.Rows {
		marker := filepath.Join(l.Paths[i], ".ci-tools-"+row)
		held, err := os.ReadFile(marker)
		if err != nil || strings.TrimRight(string(held), "\n") != wfPayloadRow(t, tree, row).Digest {
			problems = append(problems, fmt.Errorf("wrong or missing marker %s: %q %v", marker, held, err))
		}
	}
	executables := []string{l.Quint, filepath.Join(l.Evaluator, "quint_evaluator")}
	if l.JRE != "" {
		executables = append(executables, filepath.Join(l.JRE, "bin/java"), filepath.Join(l.Apalache, "bin/apalache-mc"))
	}
	for _, file := range executables {
		if info, err := os.Stat(file); err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o755 {
			problems = append(problems, fmt.Errorf("%s is not a mode 755 executable: %v", file, err))
		}
	}
	qrow := l.Rows[0]
	if version := wfVersionOf(t, qrow, l.Quint, []string{"--version"}); version.Status != 0 || strings.TrimSpace(string(version.Stdout)) != l.Versions[qrow] {
		problems = append(problems, fmt.Errorf("quint --version exited %d with %q, not %s", version.Status, version.Stdout, l.Versions[qrow]))
	}
	if l.JRE == "" {
		return errors.Join(problems...)
	}
	jar := filepath.Join(l.Apalache, "lib/apalache.jar")
	if info, err := os.Lstat(jar); err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o644 {
		problems = append(problems, fmt.Errorf("no regular mode 644 Apalache jar at %s: %v", jar, err))
	}
	jrow := l.Rows[2]
	java := wfVersionOf(t, jrow, filepath.Join(l.JRE, "bin/java"), []string{"-version"})
	if java.Status != 0 || len(java.Stdout) != 0 || !bytes.Contains(java.Stderr, []byte(`"`+l.Versions[jrow]+`"`)) {
		problems = append(problems, fmt.Errorf("java -version exited %d with stdout %q and stderr %q, not version %s on stderr alone", java.Status, java.Stdout, java.Stderr, l.Versions[jrow]))
	}
	apalache := wfVersionOf(t, "apalache", filepath.Join(l.Apalache, "bin/apalache-mc"), []string{"version"}, "JAVA_HOME="+l.JRE, "PATH="+filepath.Join(l.JRE, "bin")+":"+os.Getenv("PATH"))
	if apalache.Status != 0 || strings.TrimSpace(string(apalache.Stdout)) != l.Versions["apalache"] {
		problems = append(problems, fmt.Errorf("apalache-mc version exited %d with %q, not %s", apalache.Status, apalache.Stdout, l.Versions["apalache"]))
	}
	reader := wfExec(t, time.Minute, root, nil, "bash", "-c", `source "$1"; ci_tools_field apalache version`, "ci-tools", filepath.Join(root, ".github/scripts/ci-tools.sh"))
	if reader.Status != 0 || string(reader.Stdout) != l.Versions["apalache"]+"\n" || len(reader.Stderr) != 0 {
		problems = append(problems, fmt.Errorf("the Apalache reader child exited %d with stdout %q and stderr %q", reader.Status, reader.Stdout, reader.Stderr))
	}
	return errors.Join(problems...)
}

// objects are the recorded objects of a model install: each tool the footprint names, and the
// Conftest prepare-conftest.sh prepared in the action's private cache.
func (l wfModelLayout) objects(t testing.TB, tree *PayloadTree, machine, caller, prerequisites string) []wfObject {
	_, erow, crow, jrow := wfModelRows(machine)
	at := func(path string) func(*wfReading) (string, error) {
		return func(*wfReading) (string, error) { return path, nil }
	}
	objects := []wfObject{
		{Row: l.Rows[0], Caller: caller, Path: at(l.Quint), Mode: 0o755, Exec: true},
		{Row: erow, Caller: caller, Path: at(filepath.Join(l.Evaluator, "quint_evaluator")), Member: "quint_evaluator", Mode: 0o755, Exec: true},
		{Row: crow, Caller: caller, Path: at(filepath.Join(prerequisites, crow+"-"+wfPayloadRow(t, tree, crow).Digest)), Member: "conftest", Mode: 0o755, Exec: true},
	}
	if l.JRE != "" {
		objects = append(objects,
			wfObject{Row: jrow, Caller: caller, Path: at(filepath.Join(l.JRE, "bin/java")), Mode: 0o755, Exec: true},
			wfObject{Row: "apalache", Caller: caller, Path: at(filepath.Join(l.Apalache, "bin/apalache-mc")), Mode: 0o755, Exec: true})
	}
	return objects
}

// wfModelInstall is an install-model-tools case: the action's tools in $RUNNER_TEMP/model-tools.
func wfModelInstall(java bool, source string) wfInstall {
	return wfInstall{Test: "TestModelAssignments", Source: source, Java: java}
}

// ---------------------------------------------------------------- tests

// TestStagePayload derives the canonical install inventory and stages every served row
// through the real fetch helper, before the carrier enables a fault.
func TestStagePayload(t *testing.T) {
	if err := wfCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	dir := wfDir()
	if dir == "" {
		t.Fatal("RUNNER_TEMP is not set")
	}
	root, machine := wfRoot(t), wfMachine(t)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	conftest := wfConftest(t, root)
	inventory := wfDeriveInventory(t, conftest, root)
	if _, err := RequiredTuples(inventory, machine); err != nil {
		t.Fatalf("the inventory holds a tuple no install record can prove: %v", err)
	}
	var rows, staged []PayloadRow
	job := wfThisJob(t, machine)
	for _, row := range wfManifest(t, conftest, root).Tools {
		if held, ok := wfInventoryRow(inventory, row.Name); ok && slices.Contains(held.Architectures, machine) {
			rows = append(rows, row)
			if !slices.Contains(job.Unstaged, row.Name) {
				staged = append(staged, row)
			}
		}
	}
	fetched := filepath.Join(dir, "fetched")
	if err := os.MkdirAll(fetched, 0o755); err != nil {
		t.Fatal(err)
	}
	provider := func(ctx context.Context, row PayloadRow) (string, error) {
		fetch := "ci_tools_fetch"
		if row.PrimaryMember != "" {
			fetch = "ci_tools_fetch_primary"
		}
		dest := filepath.Join(fetched, row.Name)
		result := wfExec(t, 10*time.Minute, root, nil, "bash", "-c", `. "$1" && `+fetch+` "$2" "$3"`, "ci-tools", filepath.Join(root, ".github/scripts/ci-tools.sh"), row.Name, dest)
		t.Logf("%s: %s%s", row.Name, result.Stdout, result.Stderr)
		if result.Status != 0 {
			return "", fmt.Errorf("%s exited %d", fetch, result.Status)
		}
		return dest, nil
	}
	tree, err := BuildPayloadTree(context.Background(), filepath.Join(dir, "payload"), staged, provider)
	if err != nil {
		t.Fatalf("no correct bytes staged: %v", err)
	}
	if err := os.RemoveAll(fetched); err != nil {
		t.Fatal(err)
	}
	names, err := tree.Names()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		t.Logf("staged %s: %d bytes, sha256 %s", name.Name, name.Bytes, name.SHA256)
	}
	if err := wfWriteJSON(filepath.Join(dir, "inventory.json"), inventory); err != nil {
		t.Fatal(err)
	}
	if err := wfWriteJSON(filepath.Join(dir, "rows.json"), rows); err != nil {
		t.Fatal(err)
	}
	// Where mise keeps the install of each tool install-mise's rows install: the plain-shell steps
	// that take one away and put it back move the directory this names.
	if err := os.MkdirAll(filepath.Join(dir, "mise-install"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, object := range wfMiseRows(inventory, machine) {
		row := wfPayloadRow(t, &PayloadTree{Rows: rows}, object.Row)
		spec, err := wfMiseSpec(row)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "mise-install", object.Row), []byte(wfMiseEntry(spec)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	wfStageSubjects(t, &PayloadTree{Rows: rows}, machine, dir)
	mark := wfMark{Test: "TestStagePayload", ID: "stage", At: now, Probed: -1}
	if err := wfWriteJSON(filepath.Join(dir, "mark.json"), mark); err != nil {
		t.Fatal(err)
	}
	wfEvidenceJSON(t, "mark.finish.json", mark)
	record := wfCaseRecord{Test: "TestStagePayload", Case: "stage", Architecture: machine, Window: ObservationWindow{ID: "stage", StartedAt: now, EndedAt: now}, Receipts: []SourceReceipt{}}
	wfEvidenceJSON(t, "reading.json", record)
	if err := wfAppendJSON(filepath.Join(dir, "cases.jsonl"), record); err != nil {
		t.Fatal(err)
	}
}

// TestInstalledTool reads one install case after its real caller ran: each object the caller
// documents, its pin, the source this window observed and the version it answers.
func TestInstalledTool(t *testing.T) {
	t.Run("installed", func(t *testing.T) {
		wfBegin(t).readInstall("TestInstalledTool")
	})
}

// TestModelAssignments reads an install-model-tools action: what it wrote to GITHUB_ENV and
// GITHUB_PATH, as this step's environment holds it, then the footprint and each tool's record.
func TestModelAssignments(t *testing.T) {
	r := wfBegin(t)
	install := wfInstallCase(t, r.machine, "TestModelAssignments", r.id)
	java := install.Java
	tree := r.tree()
	layout := wfModelFootprint(t, tree, r.machine, filepath.Join(os.Getenv("RUNNER_TEMP"), "model-tools"), java)
	for _, line := range strings.Split(strings.TrimSuffix(layout.Assignments, "\n"), "\n") {
		name, value, _ := strings.Cut(line, "=")
		if os.Getenv(name) != value {
			t.Errorf("the action wrote %s=%q to this job's environment, and install.sh documents %q", name, os.Getenv(name), value)
		}
	}
	if quint, err := exec.LookPath("quint"); err != nil || quint != layout.Quint {
		t.Errorf("the Quint on PATH is %q (%v), not the action's %s", quint, err, layout.Quint)
	}
	if err := layout.check(t, tree, r.root); err != nil {
		t.Error(err)
	}
	if t.Failed() {
		return // no record of an install whose assignments or footprint read wrong
	}
	caller := ".github/actions/install-model-tools"
	if java {
		caller += ":java"
	}
	exit := wfOutcomeExit(t)
	inventory := r.inventory()
	for _, object := range layout.objects(t, tree, r.machine, caller, filepath.Join(os.Getenv("RUNNER_TEMP"), "model-tools-prerequisites")) {
		if err := r.observe(inventory, tree, install.Source, object, exit); err != nil {
			t.Errorf("case %s: %v", r.id, err)
		}
	}
}

// TestModelConsumers drives the real installer and the real models consumer with their output
// streams apart: cold installs without and with Java, a warm reinstall over the consumer's Java
// tools, and the consumer's refusals of a broken prerequisite and of unexpected installer output.
func TestModelConsumers(t *testing.T) {
	r := wfBegin(t)
	if r.id != "consumers" {
		t.Fatalf("TestModelConsumers reads the case consumers, and CASE is %s", r.id)
	}
	temp := os.Getenv("RUNNER_TEMP")
	models := os.Getenv("CI_TOOLS_MODELS")
	if !filepath.IsAbs(models) {
		t.Fatal("CI_TOOLS_MODELS must name the declared models executable")
	}
	tree := r.tree()
	for _, run := range []struct {
		name, dir string
		java      bool
		consumer  bool
	}{
		{"cli", "models-cli", false, false},
		{"cli-java", "models-cli-java", true, false},
		{"consumer", "models-consumer", false, true},
		{"consumer-java", "models-consumer-java", true, true},
		{"warm-java", "models-consumer-java", true, false},
	} {
		t.Run(run.name, func(t *testing.T) {
			dir := filepath.Join(temp, run.dir)
			layout := wfModelFootprint(t, tree, r.machine, dir, run.java)
			warm := map[string]bool{}
			for i, row := range layout.Rows {
				if _, err := os.Stat(filepath.Join(layout.Paths[i], ".ci-tools-"+row)); err == nil {
					warm[row] = true
				}
			}
			before := wfSize(filepath.Join(r.dir, "origin.jsonl"))
			var args []string
			if run.java {
				args = append(args, "--java")
			}
			var result procResult
			if run.consumer {
				result = wfExec(t, 10*time.Minute, r.root, []string{"MODELS_TOOLS_DIR=" + dir}, append([]string{models, "tools"}, args...)...)
			} else {
				prepare := wfExec(t, 5*time.Minute, r.root, nil, "bash", filepath.Join(r.root, ".github/actions/install-model-tools/prepare-conftest.sh"), filepath.Join(dir, ".prerequisites"))
				if prepare.Status != 0 {
					t.Fatalf("prepare-conftest.sh exited %d: %s", prepare.Status, prepare.Stderr)
				}
				result = wfExec(t, 10*time.Minute, r.root, []string{"CI_TOOLS_CONFTEST=" + strings.TrimSuffix(string(prepare.Stdout), "\n")}, append(append([]string{"bash", filepath.Join(r.root, ".github/actions/install-model-tools/install.sh")}, args...), dir)...)
				result.Stderr = append(prepare.Stderr, result.Stderr...)
			}
			t.Logf("stderr:\n%s", result.Stderr)
			if result.Status != 0 || string(result.Stdout) != layout.Assignments {
				t.Fatalf("exited %d with stdout %q, not exactly the ordered assignments %q", result.Status, result.Stdout, layout.Assignments)
			}
			originLog := filepath.Join(r.dir, "origin.jsonl")
			fetched, logged := wfOriginRecords(t, originLog, before, ObservationWindow{StartedAt: r.window.StartedAt, EndedAt: time.Now().UTC()})
			if len(warm) > 0 && !logged {
				t.Errorf("no origin log at %s, so nothing shows that the warm rows fetched nothing", originLog)
			}
			for _, row := range layout.Rows {
				if warm[row] {
					if !regexp.MustCompile(`(?m)^install-model-tools: ` + regexp.QuoteMeta(row) + ` .*: existing-install, already installed; nothing to install$`).Match(result.Stderr) {
						t.Errorf("%s did not reuse its marker", row)
					}
					for _, record := range fetched {
						if record.Row == row && record.Method == "GET" {
							t.Errorf("warm %s fetched again: %+v", row, record)
						}
					}
				} else if !regexp.MustCompile(`(?m)^ci-tools: ` + regexp.QuoteMeta(row) + `: [^ ]+ served the bytes, sha256 `).Match(result.Stderr) {
					t.Errorf("%s has no fetch diagnostic on stderr", row)
				}
			}
			if err := layout.check(t, tree, r.root); err != nil {
				t.Error(err)
			}
			_, _, crow, _ := wfModelRows(r.machine)
			prerequisite := filepath.Join(dir, ".prerequisites", crow+"-"+wfPayloadRow(t, tree, crow).Digest)
			if info, err := os.Stat(prerequisite); err != nil || info.Mode().Perm() != 0o755 {
				t.Errorf("prepared Conftest %s is missing or not mode 755: %v", prerequisite, err)
			} else if _, err := wfPinnedDigest(tree, wfPayloadRow(t, tree, crow), prerequisite, "conftest"); err != nil {
				t.Error(err)
			}
		})
	}
	t.Run("consumer-control", func(t *testing.T) {
		wfConsumerControl(t, r, tree, models, filepath.Join(temp, "models-consumer-java"))
	})
}

// wfConsumerControl runs the real models consumer against a disposable checkout. A missing or
// broken prepared engine refuses before model installation; a corrupt cached prerequisite is a
// preparation refusal with no download; an installer that adds a diagnostic line to its output
// or omits an assignment is refused by the consumer, with nothing printed.
func wfConsumerControl(t *testing.T, r *wfReading, tree *PayloadTree, models, warm string) {
	_, _, crow, _ := wfModelRows(r.machine)
	fixture := t.TempDir()
	// The disposable checkout holds what the models consumer and its installer read, each copied
	// with cp -R to the same path under the fixture.
	for _, path := range []string{"tools/go.mod", ".github/ci-tools.yaml", ".github/scripts/ci-tools.sh", ".github/actions/install-model-tools", "rules/conftest/quint-pairing"} {
		target := filepath.Join(fixture, path)
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatal(err)
		}
		if result := wfExec(t, time.Minute, r.root, nil, "cp", "-R", filepath.Join(r.root, path), target); result.Status != 0 {
			t.Fatalf("cp -R %s: %s", path, result.Stderr)
		}
	}
	actions := filepath.Join(fixture, ".github/actions/install-model-tools")
	prerequisites := filepath.Join(fixture, "model-tools/.prerequisites")
	prepare := func() string {
		result := wfExec(t, 5*time.Minute, fixture, nil, "bash", filepath.Join(actions, "prepare-conftest.sh"), prerequisites)
		prepared := strings.TrimSuffix(string(result.Stdout), "\n")
		if result.Status != 0 {
			t.Fatalf("prepare-conftest.sh exited %d: %s", result.Status, result.Stderr)
		}
		if _, err := wfPinnedDigest(tree, wfPayloadRow(t, tree, crow), prepared, "conftest"); err != nil {
			t.Fatal(err)
		}
		return prepared
	}
	prepared := prepare()
	broken := filepath.Join(fixture, "broken-conftest")
	if err := os.WriteFile(broken, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, engine := range []struct{ path, says string }{{"", "CI_TOOLS_CONFTEST"}, {broken, "evaluation failed"}} {
		target := filepath.Join(fixture, "not-installed")
		result := wfExec(t, 5*time.Minute, fixture, []string{"CI_TOOLS_CONFTEST=" + engine.path}, "bash", filepath.Join(actions, "install.sh"), target)
		if _, err := os.Stat(target); result.Status != 1 || len(result.Stdout) != 0 || err == nil || !bytes.Contains(result.Stderr, []byte(engine.says)) {
			t.Errorf("an engine %q was not refused before model installation: exit %d, stdout %q, stderr %s", engine.path, result.Status, result.Stdout, result.Stderr)
		}
	}
	originLog := filepath.Join(r.dir, "origin.jsonl")
	if !wfExists(originLog) {
		t.Errorf("no origin log at %s, so its unchanged size cannot show that the corrupt cached prerequisite downloaded nothing", originLog)
	}
	before := wfSize(originLog)
	if err := os.WriteFile(prepared+".tar.gz", []byte("corrupt prerequisite archive\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	result := wfExec(t, 10*time.Minute, fixture, []string{"MODELS_TOOLS_DIR=" + filepath.Join(fixture, "model-tools")}, models, "tools", "--java")
	if _, err := os.Stat(filepath.Join(fixture, "model-tools/quint-home")); result.Status != 1 || len(result.Stdout) != 0 || err == nil || !bytes.Contains(result.Stderr, []byte("model tools prerequisite preparation exited 1")) || !bytes.Contains(result.Stderr, []byte("not the pinned ones")) || wfSize(originLog) != before {
		t.Errorf("a corrupt cached prerequisite was not a preparation refusal without downloads: exit %d, stdout %q, stderr %s", result.Status, result.Stdout, result.Stderr)
	}
	if err := os.Remove(prepared + ".tar.gz"); err != nil {
		t.Fatal(err)
	}
	prepare()
	installer := filepath.Join(actions, "install.sh")
	original, err := os.ReadFile(installer)
	if err != nil {
		t.Fatal(err)
	}
	for _, output := range []struct{ name, script, says string }{
		{"diagnostic", string(original) + "printf \"%s\\n\" \"unexpected fetch diagnostic\"\n", "unexpected model tools installer output"},
		{"omitted", "set -euo pipefail\noutput=$(bash \"$(dirname -- \"$0\")/installer-body.sh\" \"$@\")\nwhile IFS= read -r line; do\n  if [[ $line != QUINT=* ]]; then printf '%s\\n' \"$line\"; fi\ndone <<< \"$output\"\n", "model tools installer omitted QUINT"},
	} {
		if output.name == "omitted" {
			if err := os.WriteFile(filepath.Join(actions, "installer-body.sh"), original, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(installer, []byte(output.script), 0o755); err != nil {
			t.Fatal(err)
		}
		result := wfExec(t, 10*time.Minute, fixture, []string{"MODELS_TOOLS_DIR=" + warm}, models, "tools", "--java")
		if result.Status == 0 || len(result.Stdout) != 0 || !bytes.Contains(result.Stderr, []byte(output.says)) {
			t.Errorf("the real consumer did not refuse %s output: exit %d, stdout %q, stderr %s", output.name, result.Status, result.Stdout, result.Stderr)
		}
	}
}

// TestFaultAssociation is the probe that reads the fault before an install meets it: this step's
// four proxy variables name one proxy and no bypass list is set; a request for the faulted host
// is refused with the proxy's 504, and one for that name under the reserved .invalid suffix is
// answered by the proxy itself with 502. Each request must leave its own line in the proxy's log.
func TestFaultAssociation(t *testing.T) {
	r := wfBegin(t)
	proxy := os.Getenv("https_proxy")
	for _, name := range []string{"http_proxy", "HTTP_PROXY", "HTTPS_PROXY"} {
		if os.Getenv(name) != proxy {
			t.Errorf("%s is %q and https_proxy %q: the four spellings name one proxy", name, os.Getenv(name), proxy)
		}
	}
	if u, err := url.Parse(proxy); err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "" {
		t.Fatalf("https_proxy is %q, which is no local fault proxy", proxy)
	}
	for _, name := range []string{"no_proxy", "NO_PROXY"} {
		if value, set := os.LookupEnv(name); !set || value != "" {
			t.Errorf("%s is %q (set %v): a bypass list sends hosts past the proxy", name, value, set)
		}
	}
	log := filepath.Join(r.dir, "fault.log")
	// The proxy's first line names the hosts it faults.
	started, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("no fault proxy log: %v", err)
	}
	first, _, _ := strings.Cut(string(started), "\n")
	_, hosts, found := strings.Cut(first, " hosts=")
	hosts, _, _ = strings.Cut(hosts, " ")
	if !found || !strings.HasPrefix(first, "ci-fault-proxy: mode=fail ") || !slices.Contains(strings.Split(hosts, ","), "github.com") {
		t.Fatalf("the fault proxy started as %q, not in fail mode over hosts that hold github.com", first)
	}
	for _, probe := range []struct{ host, status string }{{"github.com", "504"}, {"github.com.invalid", "502"}} {
		before := wfSize(log)
		result := wfExec(t, 30*time.Second, "", nil, "curl", "-sS", "--max-time", "15", "-o", "/dev/null", "-w", "%{http_code} %{http_connect}", "https://"+probe.host+"/")
		fields := strings.Fields(string(result.Stdout))
		code := ""
		if len(fields) == 2 {
			code = fields[0]
			if code == "000" {
				code = fields[1]
			}
		}
		lines := wfProxyLines(t, log, before)
		t.Logf("%s read HTTP %q (curl exit %d); the proxy logged %+v", probe.host, code, result.Status, lines)
		if code != probe.status {
			t.Errorf("%s read %q, and the proxy answers %s for it: a faulted host that answers, or no answer at all, is the proxy bypassed", probe.host, code, probe.status)
		}
		if len(lines) != 1 || lines[0].Status != probe.status || lines[0].Method != "CONNECT" || lines[0].Host != probe.host {
			t.Errorf("the request to %s left %+v in the proxy's log, not its one %s line", probe.host, lines, probe.status)
		}
	}
	r.probed = true
}

// TestSourceRefusal counts the fault proxy's own 504s for the faulted host since the latest
// probe: an install read under the fault that met no refusal reached its primary after all.
func TestSourceRefusal(t *testing.T) {
	r := wfBegin(t)
	r.keep = true // the following installed-tool reading needs this same transfer window
	if r.mark.Probed < 0 {
		t.Fatal("no probe marked the fault proxy's log under this fault")
	}
	host := "github.com"
	var refused []wfProxyLine
	for _, line := range wfProxyLines(t, filepath.Join(r.dir, "fault.log"), r.mark.Probed) {
		if line.Status == "504" && line.Host == host {
			refused = append(refused, line)
			r.receipts = append(r.receipts, SourceReceipt{ID: fmt.Sprintf("fault-%d", len(refused)), WindowID: r.window.ID, Row: "-", Kind: "proxy-refusal", Host: line.Host, Method: line.Method, HTTPStatus: 504, ObservedAt: r.window.EndedAt})
		}
	}
	t.Logf("the fault proxy refused %d requests to %s since the probe: %+v", len(refused), host, refused)
	if len(refused) == 0 {
		t.Errorf("the fault proxy refused no request to %s after the probe, so no install read since met the fault", host)
	}
}

// wfOCIClients are the registry clients the cold bootstrap of ORAS must not find on PATH.
var wfOCIClients = []string{"oras", "crane", "regctl", "skopeo"}

// wfMove moves a file with mv, under sudo where this job cannot write the directory it is in or
// the one it goes to, as for a client the runner image ships.
func wfMove(t testing.TB, from, to string) error {
	args := []string{"mv", "--", from, to}
	if syscall.Access(filepath.Dir(from), 2) != nil || syscall.Access(filepath.Dir(to), 2) != nil {
		args = append([]string{"sudo"}, args...)
	}
	if result := wfExec(t, time.Minute, "", nil, args...); result.Status != 0 {
		return fmt.Errorf("%s exited %d: %s", strings.Join(args, " "), result.Status, result.Stderr)
	}
	return nil
}

// wfHideClients moves every copy of every client PATH resolves under hidden. Before each move it
// writes and syncs that move's `<kept>\t<was>` line to the record, so no client is moved without a
// line that names it; a line whose move then failed names a client that never left, which restore
// reads from what is on disk. A record an earlier hide left is refused, as is a kept path that
// already holds something: a move would replace it, and restore could no longer tell from the
// disk whether the client left. So is a client that still resolves where it was moved from.
func wfHideClients(t testing.TB, hidden, path string) error {
	record := filepath.Join(hidden, "moved")
	if wfSize(record) > 0 {
		return fmt.Errorf("%s still lists the clients an earlier hide moved, and a second record would lose where they were", record)
	}
	if err := os.MkdirAll(hidden, 0o755); err != nil {
		return err
	}
	for _, client := range wfOCIClients {
		previous := ""
		for count := 1; ; count++ {
			found, err := wfLookIn(path, client)
			if err != nil {
				break
			}
			if found == previous {
				return fmt.Errorf("%s still resolves after it was moved", found)
			}
			kept := filepath.Join(hidden, fmt.Sprintf("%s.%d", client, count))
			if _, err := os.Lstat(kept); !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("%s already holds something (%v), so %s is not moved onto it", kept, err, found)
			}
			if err := wfAppendSynced(record, []byte(kept+"\t"+found+"\n")); err != nil {
				return fmt.Errorf("%s is not moved, since its line could not be recorded in %s: %w", found, record, err)
			}
			if err := wfMove(t, found, kept); err != nil {
				return err
			}
			previous = found
		}
	}
	return nil
}

// wfAppendSynced appends data to path and syncs it to disk before it returns.
func wfAppendSynced(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(data)
	if writeErr == nil {
		writeErr = file.Sync()
	}
	return errors.Join(writeErr, file.Close())
}

// wfRestoreClients puts back every client the record names, reading every line. A line whose
// kept path holds nothing while its own path holds the client names a move that never happened,
// and is dropped. Every other line that cannot be put back stays recorded: a malformed line, a
// path something else holds again, which is never overwritten, a client at neither path and a
// failed move. Every client that can be put back is, and the problems are returned together.
func wfRestoreClients(t testing.TB, hidden string) error {
	record := filepath.Join(hidden, "moved")
	data, err := os.ReadFile(record)
	if errors.Is(err, os.ErrNotExist) || err == nil && len(data) == 0 {
		return nil
	}
	if err != nil {
		return err
	}
	var left []string
	var problems []error
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		if err := wfRestoreClient(t, line); err != nil {
			left = append(left, line)
			problems = append(problems, err)
		}
	}
	if len(left) > 0 {
		return errors.Join(append(problems, os.WriteFile(record, []byte(strings.Join(left, "\n")+"\n"), 0o644))...)
	}
	return os.Remove(record)
}

// wfRestoreClient puts back the client one record line names, telling from what is on disk
// whether its move happened, or says why the line must stay recorded.
func wfRestoreClient(t testing.TB, line string) error {
	kept, was, ok := strings.Cut(line, "\t")
	if !ok {
		return fmt.Errorf("malformed record line %q", line)
	}
	_, keptErr := os.Lstat(kept)
	_, wasErr := os.Lstat(was)
	switch {
	case keptErr != nil && !errors.Is(keptErr, os.ErrNotExist):
		return keptErr
	case wasErr != nil && !errors.Is(wasErr, os.ErrNotExist):
		return wasErr
	case keptErr != nil && wasErr == nil:
		return nil // the hide recorded this move and did not make it: the client never left
	case keptErr != nil:
		return fmt.Errorf("neither %s nor %s holds the client this line records", kept, was)
	case wasErr == nil:
		return fmt.Errorf("something is at %s again, so its client stays at %s", was, kept)
	}
	return wfMove(t, kept, was)
}

// wfLookIn resolves a command on the given PATH, as exec.LookPath does on the process's own.
func wfLookIn(path, name string) (string, error) {
	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			dir = "."
		}
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", exec.ErrNotFound
}

// TestOCIClientLifecycle hides every OCI client from the cold bootstrap of ORAS (CASE hide) and
// puts each back (CASE restore), on this runner's own PATH. The restore also runs from the
// carrier's exit trap after any failure, so it puts the clients back from the work directory
// (wfDir, the r.dir wfBeginCase reads) before the reading begins: a missing or malformed mark,
// or any other state of the reading that stops it, then fails the test with the clients back.
func TestOCIClientLifecycle(t *testing.T) {
	if err := wfCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	switch id := os.Getenv("CASE"); id {
	case "":
	case "hide", "restore":
		t.Run(id, func(t *testing.T) {
			if dir := wfDir(); id == "restore" && dir != "" {
				wfRestoreRecorded(t, filepath.Join(dir, "hidden-oci-clients"))
			}
			r := wfBeginCase(t, id)
			r.keep = true // the restore runs between the cold bootstrap and its reading
			hidden := filepath.Join(r.dir, "hidden-oci-clients")
			if id == "hide" {
				if err := wfHideClients(t, hidden, os.Getenv("PATH")); err != nil {
					t.Fatal(err)
				}
			}
			data, _ := os.ReadFile(filepath.Join(hidden, "moved"))
			t.Logf("hidden clients:\n%s", data)
			for _, client := range wfOCIClients {
				found, err := exec.LookPath(client)
				if id == "hide" && err == nil {
					t.Errorf("%s still resolves at %s", client, found)
				}
			}
		})
	default:
		t.Fatalf("CASE %q is neither hide nor restore", id)
	}
}

// wfRestoreRecorded puts back every client the record under hidden names and holds the restore
// to it: each recorded client's own path holds a file again, and the record is empty, since a
// line restore could not put back stays in it and fails the test.
func wfRestoreRecorded(t *testing.T, hidden string) {
	t.Helper()
	record := filepath.Join(hidden, "moved")
	before, err := os.ReadFile(record)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Error(err)
	}
	if err := wfRestoreClients(t, hidden); err != nil {
		t.Error(err)
	}
	left, _ := os.ReadFile(record)
	t.Logf("clients still hidden after the restore:\n%s", left)
	if len(left) != 0 {
		t.Errorf("clients stay hidden: %s", left)
	}
	for _, line := range strings.Split(strings.TrimSuffix(string(before), "\n"), "\n") {
		if _, was, ok := strings.Cut(line, "\t"); ok {
			if _, err := os.Lstat(was); err != nil {
				t.Errorf("the client recorded at %s is not back: %v", was, err)
			}
		}
	}
}

// ---------------------------------------------------------------- the stand-in curl

// wfRealCurl is the first curl on PATH outside the stand-in's own directory that is not this
// binary.
func wfRealCurl(stand string) (string, error) {
	self, _ := os.Executable()
	selfInfo, _ := os.Stat(self)
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" || filepath.Clean(dir) == filepath.Clean(stand) {
			continue
		}
		candidate := filepath.Join(dir, "curl")
		info, err := os.Stat(candidate)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 || selfInfo != nil && os.SameFile(info, selfInfo) {
			continue
		}
		return candidate, nil
	}
	return "", errors.New("no curl on PATH for the stand-in to run")
}

// wfCurl is the stand-in curl. It runs the real curl with its arguments and its three streams
// unchanged and exits as it exited. While the ladder log exists it also makes the ladder
// decision NewLadderRecord makes: a fetch the job arranged to fail gets `--retry-max-time 1`
// appended, which curl reads last, and each fetch adds one five-field line, its host alone.
// A download of a declined row's exact address adds a single-source receipt, after its last
// byte is changed where the single-source control names the row.
func wfCurl(args []string) int {
	dir := wfDir()
	stand := filepath.Join(dir, "bin")
	curl, err := wfRealCurl(stand)
	if err != nil {
		fmt.Fprintln(os.Stderr, "ci-tools stand-in curl:", err)
		return 2
	}
	request := ""
	for _, argument := range args {
		if strings.HasPrefix(argument, "http://") || strings.HasPrefix(argument, "https://") {
			request = argument
			break
		}
	}
	name := os.Getenv("CI_TOOLS_PROOF_FULL_LADDER")
	proxies := []string{os.Getenv("http_proxy"), os.Getenv("https_proxy"), os.Getenv("HTTP_PROXY"), os.Getenv("HTTPS_PROXY")}
	ladder := dir != "" && wfExists(filepath.Join(dir, "curl.log"))
	run := args
	if ladder && request != "" {
		if decision, err := NewLadderRecord(request, name, proxies, 0, 0); err == nil && decision.Decision == "shortened" {
			run = append(append([]string(nil), args...), "--retry-max-time", "1")
		}
	}
	cmd := exec.Command(curl, run...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	started := time.Now()
	status := 0
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			fmt.Fprintln(os.Stderr, "ci-tools stand-in curl:", err)
			return 2
		}
		status = exit.ExitCode()
		if waited, ok := exit.Sys().(syscall.WaitStatus); ok && waited.Signaled() {
			status = 128 + int(waited.Signal())
		}
	}
	elapsed := time.Since(started)
	if ladder {
		record, err := NewLadderRecord(request, name, proxies, elapsed, status)
		if err != nil {
			if name == "" {
				name = "none"
			}
			record = LadderRecord{Seconds: int(elapsed / time.Second), Decision: "full", Host: "none", ExitStatus: status, FullLadder: name}
		}
		line := fmt.Sprintf("seconds=%d decision=%s host=%s exit=%d full-ladder=%s\n", record.Seconds, record.Decision, record.Host, record.ExitStatus, record.FullLadder)
		if file, err := os.OpenFile(filepath.Join(dir, "curl.log"), os.O_WRONLY|os.O_APPEND, 0); err == nil {
			_, _ = file.WriteString(line)
			_ = file.Close()
		}
	}
	if dir != "" && request != "" {
		wfSingleSource(dir, request, args, status)
	}
	return status
}

func wfExists(path string) bool { _, err := os.Stat(path); return err == nil }

// wfSingleSource writes the receipt of a declined row's exact download: its address, the curl
// status read apart, the bytes it left and whether the stand-in changed its last byte. curl with
// --fail exits 0 only for an HTTP success, which is the one status a receipt records as 200.
func wfSingleSource(dir, request string, args []string, status int) {
	file, err := os.Open(filepath.Join(dir, "inventory.json"))
	if err != nil {
		return
	}
	inventory, err := DecodeInventory(file)
	file.Close()
	if err != nil {
		return
	}
	var row InventoryRow
	for _, held := range inventory.Rows {
		if held.Declined && held.PrimaryURL == request {
			row = held
		}
	}
	if row.Row == "" {
		return
	}
	output, fail := "", false
	for i, argument := range args {
		switch {
		case (argument == "-o" || argument == "--output") && i+1 < len(args):
			output = args[i+1]
		case strings.HasPrefix(argument, "--output="):
			output = strings.TrimPrefix(argument, "--output=")
		case argument == "--fail" || strings.HasPrefix(argument, "-") && !strings.HasPrefix(argument, "--") && strings.Contains(argument, "f"):
			fail = true
		}
	}
	receipt := SourceReceipt{ID: fmt.Sprintf("curl-%d-%d", os.Getpid(), time.Now().UnixNano()), Row: row.Row, Source: "github-release", Kind: "transfer", URL: request, Host: "github.com", Method: "GET", ExitStatus: status, ObservedAt: time.Now().UTC()}
	if status == 0 && fail {
		receipt.HTTPStatus = 200
	}
	if output != "" {
		receipt.Bytes = wfSize(output)
		if status == 0 && receipt.Bytes > 0 {
			control, _ := os.ReadFile(filepath.Join(dir, "single-corrupt"))
			if slices.Contains(strings.Fields(string(control)), row.Row) {
				if _, err := FlipLastByte(output); err == nil {
					receipt.Corrupt = true
				}
			} else if err := os.MkdirAll(filepath.Join(dir, "single"), 0o755); err == nil {
				// The verified-archive reading of an install that unpacks and deletes its
				// download needs the bytes this transfer left.
				if source, err := os.Open(output); err == nil {
					if kept, err := os.Create(filepath.Join(dir, "single", strings.TrimPrefix(row.Row, "no_second_source:"))); err == nil {
						_, _ = io.Copy(kept, source)
						_ = kept.Close()
					}
					_ = source.Close()
				}
			}
		}
	}
	_ = wfAppendJSON(filepath.Join(dir, "receipts.jsonl"), receipt)
}

// TestCurlStandIn preserves the direct credential/query/private-path non-disclosure check.
func TestCurlStandIn(t *testing.T) {
	if err := wfCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("CASE") != "" {
		wfBegin(t)
	}
	t.Run("a faulted host is shortened and logged by its host alone", func(t *testing.T) {
		temp := t.TempDir()
		dir := filepath.Join(temp, "ci-tools-proof")
		fake := filepath.Join(temp, "fake")
		for _, made := range []string{filepath.Join(dir, "bin"), fake} {
			if err := os.MkdirAll(made, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(self, filepath.Join(dir, "bin/curl")); err != nil {
			t.Fatal(err)
		}
		armWrite(t, filepath.Join(fake, "curl"), []byte("#!/bin/sh\nexit 22\n"), 0o755)
		armWrite(t, filepath.Join(dir, "curl.log"), nil, 0o600)
		result := procRun(t, procSpec{
			Args:    []string{filepath.Join(dir, "bin/curl"), "-fsSL", "https://user:dummy-canary-not-a-secret@github.com/private-path/releases/download/v1/a.tgz?x=dummy-canary"},
			Env:     []string{"RUNNER_TEMP=" + temp, "PATH=" + filepath.Join(dir, "bin") + ":" + fake + ":/usr/bin:/bin"},
			Timeout: 30 * time.Second,
		})
		line, err := os.ReadFile(filepath.Join(dir, "curl.log"))
		if result.Status != 22 || err != nil {
			t.Fatalf("stand-in exit=%d log=%q read=%v", result.Status, line, err)
		}
		fields := strings.Fields(string(line))
		for _, required := range []string{"decision=shortened", "host=github.com", "exit=22", "full-ladder=none"} {
			if !slices.Contains(fields, required) {
				t.Errorf("the stand-in log omitted %s: %q", required, line)
			}
		}
		for _, private := range []string{"dummy-canary", "private-path", "user:", "a.tgz"} {
			if bytes.Contains(line, []byte(private)) {
				t.Fatalf("the host-only decision log disclosed %s", private)
			}
		}
	})
}
