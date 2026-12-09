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
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestModelPairingParity(t *testing.T) {
	for _, name := range []string{"installer-pairing-mismatch", "installer-pairing-read-error", "installer-pairing-warning"} {
		t.Run(name, func(t *testing.T) {
			fixture := ppPrepare(t)
			// First prove the prepared executable evaluates the real, healthy policy.
			verdict := procRun(t, procSpec{Args: []string{fixture.prepared, "test", "--combine", "--no-color", "--show-builtin-errors", "--output", "json", "--namespace", "ci_tools.pairing", "--policy", "rules/conftest/quint-pairing", ".github/ci-tools.yaml"}, Dir: fixture.root, Env: fixture.env, Timeout: 20 * time.Second})
			ppRequireEvaluation(t, verdict)
			preparedRequests := fixture.requests.Load()
			ppWrite(t, filepath.Join(fixture.root, "bin/curl"), []byte("#!/bin/sh\n: > \"$PP_DOWNLOAD_ATTEMPT\"\necho unexpected-model-download >&2\nexit 99\n"), 0o755)
			target := filepath.Join(fixture.root, "model tools")
			executable := fixture.prepared
			var warm map[string]ppObject
			var expected string
			switch name {
			case "installer-pairing-mismatch":
				for _, row := range fixture.rows() {
					if row["name"] == "quint-evaluator" || row["name"] == "quint-evaluator-aarch64" {
						row["version"] = "999.0.0"
					}
				}
				ppJSON(t, filepath.Join(fixture.root, ".github/ci-tools.yaml"), fixture.manifest)
			case "installer-pairing-read-error":
				if err := os.Remove(filepath.Join(fixture.root, ".github/ci-tools.yaml")); err != nil {
					t.Fatal(err)
				}
			case "installer-pairing-warning":
				expected, warm = fixture.warm(t, target)
				executable = filepath.Join(fixture.root, "bin/conftest-warning")
				ppWrite(t, executable, []byte("#!/bin/sh\nprintf 'pairing warning\\n' >&2\n: > \"$PP_WARNING_SEEN\"\nexec \"$PP_PREPARED_CONFTEST\" \"$@\"\n"), 0o755)
			}
			env := append(append([]string(nil), fixture.env...), "CI_TOOLS_CONFTEST="+executable)
			result := procRun(t, procSpec{Args: []string{"bash", filepath.Join(fixture.root, ".github/actions/install-model-tools/install.sh"), target}, Dir: t.TempDir(), Env: env, Timeout: 30 * time.Second})
			procEvidence(t, "installer.stdout", result.Stdout)
			procEvidence(t, "installer.stderr", result.Stderr)
			if result.TimedOut || result.Signal != 0 {
				t.Fatalf("installer status=%d signal=%v timeout=%v stderr=%s", result.Status, result.Signal, result.TimedOut, result.Stderr)
			}
			if fixture.requests.Load() != preparedRequests {
				t.Error("installer requested model bytes after prerequisite preparation")
			}
			ppAbsent(t, filepath.Join(fixture.root, "download-attempt"))
			if name == "installer-pairing-warning" {
				if result.Status != 0 || string(result.Stdout) != expected || !bytes.Contains(result.Stderr, []byte("pairing warning")) {
					t.Fatalf("successful pairing status=%d stdout=%q stderr=%s; want ordered assignments %q", result.Status, result.Stdout, result.Stderr, expected)
				}
				if _, err := os.Stat(filepath.Join(fixture.root, "warning-seen")); err != nil {
					t.Fatalf("real Conftest warning wrapper was not reached: %v", err)
				}
				for path, before := range warm {
					after, err := os.Stat(path)
					if err != nil {
						t.Fatal(err)
					}
					data, err := os.ReadFile(path)
					if err != nil || !os.SameFile(before.info, after) || before.info.Mode() != after.Mode() || !bytes.Equal(before.data, data) {
						t.Errorf("warm installed object changed: %s (read error %v)", path, err)
					}
				}
				if !t.Failed() {
					t.Log("real prepared ci_tools.pairing evaluation accepted stderr and preserved ordered assignments and warm objects")
				}
				return
			}
			if result.Status != 1 || len(result.Stdout) != 0 {
				t.Fatalf("pairing refusal status=%d stdout=%q stderr=%s", result.Status, result.Stdout, result.Stderr)
			}
			ppAbsent(t, target)
			if name == "installer-pairing-mismatch" {
				for _, part := range []string{"quint-evaluator", "999.0.0", "evaluator_version pins", "ci_tools.pairing"} {
					if !bytes.Contains(result.Stderr, []byte(part)) {
						t.Errorf("pairing denial does not identify %q: %s", part, result.Stderr)
					}
				}
				if bytes.Contains(result.Stderr, []byte("evaluation failed")) || bytes.Contains(result.Stderr, []byte("missing prerequisites")) {
					t.Errorf("setup/evaluation failure cannot prove a domain mismatch: %s", result.Stderr)
				}
				if !t.Failed() {
					t.Log("prepared real policy refused the bad evaluator before target creation or model download")
				}
			} else {
				for _, part := range []string{".github/ci-tools.yaml", "evaluation failed"} {
					if !bytes.Contains(result.Stderr, []byte(part)) {
						t.Errorf("manifest read failure does not identify %q: %s", part, result.Stderr)
					}
				}
				if bytes.Contains(result.Stderr, []byte("release pairing denied")) || bytes.Contains(result.Stderr, []byte("missing prerequisites")) {
					t.Errorf("manifest read failure misclassified: %s", result.Stderr)
				}
				if !t.Failed() {
					t.Log("manifest removal after successful preparation refused with the original input path")
				}
			}
		})
	}
}

type ppFixture struct {
	root, prepared string
	manifest       map[string]any
	env            []string
	requests       atomic.Int64
}

type ppObject struct {
	info os.FileInfo
	data []byte
}

func ppPrepare(t *testing.T) *ppFixture {
	t.Helper()
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	fixture := &ppFixture{root: t.TempDir()}
	for _, path := range []string{".github/actions/install-model-tools/install.sh", ".github/actions/install-model-tools/prepare-conftest.sh", ".github/scripts/ci-tools.sh", "rules/conftest/quint-pairing"} {
		ppCopy(t, filepath.Join(repo, path), filepath.Join(fixture.root, path))
	}
	fixture.env = ppEnvironment(t, fixture.root)
	parsed := procRun(t, procSpec{Args: []string{"conftest", "parse", "--parser", "yaml", filepath.Join(repo, ".github/ci-tools.yaml")}, Dir: repo, Env: fixture.env, Timeout: 20 * time.Second})
	if parsed.Status != 0 || parsed.TimedOut {
		t.Fatalf("parse actual manifest status=%d stderr=%s", parsed.Status, parsed.Stderr)
	}
	if err := json.Unmarshal(parsed.Stdout, &fixture.manifest); err != nil {
		t.Fatal(err)
	}
	rowName := "conftest"
	if runtime.GOARCH == "arm64" {
		rowName += "-aarch64"
	} else if runtime.GOARCH != "amd64" {
		t.Fatalf("no native Conftest row for %s", runtime.GOARCH)
	}
	local, err := exec.LookPath("conftest")
	if err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(fixture.root, "conftest.tar.gz")
	ppArchive(t, archive, local)
	digest := ppDigest(t, archive)
	found := false
	for _, row := range fixture.rows() {
		if row["name"] == rowName {
			row["digest"] = digest
			found = true
		}
	}
	if !found {
		t.Fatalf("manifest has no %s row", rowName)
	}
	// Offline fixtures preserve the real architecture row but pin the local executable's
	// fixture archive, not an unavailable release archive. Preparation still verifies it.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fixture.requests.Add(1)
		http.ServeFile(w, r, archive)
	}))
	t.Cleanup(server.Close)
	fixture.env = append(fixture.env, "CI_TOOLS_GITHUB_BASE="+server.URL, "CI_TOOLS_URL_BASE="+server.URL, "CI_TOOLS_GHCR_BASE="+server.URL, "CI_TOOLS_NPM_BASE="+server.URL,
		"PP_DOWNLOAD_ATTEMPT="+filepath.Join(fixture.root, "download-attempt"), "PP_WARNING_SEEN="+filepath.Join(fixture.root, "warning-seen"))
	ppJSON(t, filepath.Join(fixture.root, ".github/ci-tools.yaml"), fixture.manifest)
	preparation := procRun(t, procSpec{Args: []string{"bash", filepath.Join(fixture.root, ".github/actions/install-model-tools/prepare-conftest.sh"), filepath.Join(fixture.root, "private prerequisite cache")}, Dir: fixture.root, Env: fixture.env, Timeout: 30 * time.Second})
	procEvidence(t, "preparation.stdout", preparation.Stdout)
	procEvidence(t, "preparation.stderr", preparation.Stderr)
	fixture.prepared = strings.TrimSuffix(string(preparation.Stdout), "\n")
	if preparation.Status != 0 || preparation.TimedOut || !filepath.IsAbs(fixture.prepared) || bytes.Count(preparation.Stdout, []byte("\n")) != 1 || fixture.requests.Load() == 0 {
		t.Fatalf("real prerequisite preparation status=%d stdout=%q stderr=%s requests=%d", preparation.Status, preparation.Stdout, preparation.Stderr, fixture.requests.Load())
	}
	if ppDigest(t, fixture.prepared) != ppDigest(t, local) {
		t.Fatal("prepared executable differs from the pinned local Conftest bytes")
	}
	fixture.env = append(fixture.env, "PP_PREPARED_CONFTEST="+fixture.prepared)
	t.Logf("offline prerequisite: real %s row, fixture tarball SHA-256 %s, pinned local executable bytes served over loopback", rowName, digest)
	return fixture
}

func (fixture *ppFixture) rows() []map[string]any {
	var rows []map[string]any
	for _, row := range fixture.manifest["tools"].([]any) {
		rows = append(rows, row.(map[string]any))
	}
	return rows
}

func (fixture *ppFixture) warm(t *testing.T, target string) (string, map[string]ppObject) {
	t.Helper()
	quintName, evaluatorName := "quint", "quint-evaluator"
	if runtime.GOARCH == "arm64" {
		quintName += "-aarch64"
		evaluatorName += "-aarch64"
	}
	rows := map[string]map[string]any{}
	for _, row := range fixture.rows() {
		rows[row["name"].(string)] = row
	}
	qv, ev := rows[quintName]["version"].(string), rows[evaluatorName]["version"].(string)
	quintDir := filepath.Join(target, "quint-"+qv)
	home := filepath.Join(target, "quint-home")
	evaluatorDir := filepath.Join(home, "rust-evaluator-v"+ev)
	objects := map[string]ppObject{}
	for path, data := range map[string]string{
		filepath.Join(quintDir, "quint"):                        "#!/bin/sh\nexit 0\n",
		filepath.Join(quintDir, ".ci-tools-"+quintName):         rows[quintName]["digest"].(string) + "\n",
		filepath.Join(evaluatorDir, "quint_evaluator"):          "#!/bin/sh\nexit 0\n",
		filepath.Join(evaluatorDir, ".ci-tools-"+evaluatorName): rows[evaluatorName]["digest"].(string) + "\n",
	} {
		ppWrite(t, path, []byte(data), 0o755)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		objects[path] = ppObject{info: info, data: []byte(data)}
	}
	return fmt.Sprintf("QUINT=%s/quint\nQUINT_VERSION=%s\nQUINT_HOME=%s\nQUINT_EVALUATOR_VERSION=%s\n", quintDir, qv, home, ev), objects
}

func ppRequireEvaluation(t *testing.T, result procResult) {
	t.Helper()
	var reports []struct {
		Namespace  string            `json:"namespace"`
		Successes  int               `json:"successes"`
		Failures   []json.RawMessage `json:"failures"`
		Exceptions []json.RawMessage `json:"exceptions"`
	}
	if err := json.Unmarshal(result.Stdout, &reports); err != nil || result.Status != 0 || result.TimedOut || len(reports) == 0 {
		t.Fatalf("prepared real policy did not evaluate successfully: status=%d error=%v stdout=%s stderr=%s", result.Status, err, result.Stdout, result.Stderr)
	}
	for _, report := range reports {
		if report.Namespace != "ci_tools.pairing" || report.Successes <= 0 || len(report.Failures) != 0 || len(report.Exceptions) != 0 {
			t.Fatalf("prepared real policy has no healthy evaluated pairing result: %s", result.Stdout)
		}
	}
	procEvidence(t, "prepared-pairing.json", result.Stdout)
}

func ppEnvironment(t *testing.T, root string) []string {
	t.Helper()
	for _, dir := range []string{"home", "tmp", "bin", "mise-data", "mise-cache", "mise-config", "mise-state"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return []string{"PATH=" + filepath.Join(root, "bin") + string(os.PathListSeparator) + os.Getenv("PATH"), "HOME=" + filepath.Join(root, "home"), "TMPDIR=" + filepath.Join(root, "tmp"), "RUNNER_TEMP=" + filepath.Join(root, "tmp"), "LC_ALL=C", "PYTHONDONTWRITEBYTECODE=1", "MISE_OFFLINE=1", "MISE_TASK_RUN_AUTO_INSTALL=false", "MISE_DATA_DIR=" + filepath.Join(root, "mise-data"), "MISE_CACHE_DIR=" + filepath.Join(root, "mise-cache"), "MISE_CONFIG_DIR=" + filepath.Join(root, "mise-config"), "MISE_STATE_DIR=" + filepath.Join(root, "mise-state")}
}

func ppArchive(t *testing.T, path, executable string) {
	t.Helper()
	input, err := os.Open(executable)
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	info, err := input.Stat()
	if err != nil {
		t.Fatal(err)
	}
	output, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	compressed := gzip.NewWriter(output)
	archive := tar.NewWriter(compressed)
	if err := archive.WriteHeader(&tar.Header{Name: "conftest", Mode: 0o755, Size: info.Size()}); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(archive, input); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
}

func ppDigest(t *testing.T, path string) string {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func ppCopy(t *testing.T, source, destination string) {
	t.Helper()
	info, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	if info.IsDir() {
		entries, err := os.ReadDir(source)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			ppCopy(t, filepath.Join(source, entry.Name()), filepath.Join(destination, entry.Name()))
		}
		return
	}
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	ppWrite(t, destination, data, info.Mode().Perm())
}

func ppJSON(t *testing.T, path string, data any) {
	t.Helper()
	encoded, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	ppWrite(t, path, append(encoded, '\n'), 0o644)
}

func ppWrite(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatal(err)
	}
}

func ppAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Errorf("unexpected target or download attempt %s (stat error %v)", path, err)
	}
}
