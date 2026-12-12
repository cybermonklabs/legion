//go:build intake_harness && unix

package harness

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testcheckout"
)

// Assertion records an observation, not merely a command's successful exit.
type Assertion struct {
	ID       string `json:"id"`
	Pass     bool   `json:"pass"`
	Observed any    `json:"observed"`
}

// Verdict binds assertions and the exact executable bytes to the checkout's HEAD.
// SourceCommit identifies HEAD, not a claim that its working copy was clean.
type Verdict struct {
	Check        string            `json:"check"`
	SourceCommit string            `json:"source_commit"`
	BinarySHA256 map[string]string `json:"binary_sha256"`
	Assertions   []Assertion       `json:"assertions"`
	Pass         bool              `json:"pass"`
	sourceError  error
}

// NewVerdict reads HEAD in the running test's checkout with no inherited Git
// configuration, repository override, or credential environment.
func NewVerdict(check string) *Verdict {
	v := &Verdict{Check: check, BinarySHA256: map[string]string{}, Assertions: []Assertion{}}
	dir, err := testcheckout.Find()
	if err != nil {
		v.sourceError = err
		return v
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "rev-parse", "HEAD")
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=/nonexistent", "XDG_CONFIG_HOME=/nonexistent", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
	out, err := cmd.Output()
	if err != nil {
		v.sourceError = fmt.Errorf("read checkout HEAD: %w", err)
		return v
	}
	v.SourceCommit = strings.TrimSpace(string(out))
	if len(v.SourceCommit) != 40 && len(v.SourceCommit) != 64 {
		v.sourceError = fmt.Errorf("checkout HEAD is not a full object id")
	}
	return v
}

// Assert appends one assertion and reports a test failure when it did not hold.
func (v *Verdict) Assert(t testing.TB, id string, pass bool, observed any) {
	t.Helper()
	for _, assertion := range v.Assertions {
		if assertion.ID == id {
			t.Errorf("duplicate verdict assertion %q", id)
			pass = false
			break
		}
	}
	v.Assertions = append(v.Assertions, Assertion{ID: id, Pass: pass, Observed: observed})
	if !pass {
		t.Errorf("%s: assertion %s failed: %v", v.Check, id, observed)
	}
}

// RecordBinaries hashes every executable that this stack actually started,
// including each of the six tools built by the development broker script, and
// records the provisional CI sink as provisioned and its largest use at the end.
func (s *Stack) RecordBinaries(t testing.TB, v *Verdict) {
	t.Helper()
	for name, path := range s.Binaries {
		file, err := os.Open(path)
		if err != nil {
			t.Fatalf("open binary %s: %v", name, err)
		}
		hash := sha256.New()
		_, readErr := io.Copy(hash, file)
		closeErr := file.Close()
		if readErr != nil || closeErr != nil {
			t.Fatalf("hash binary %s: read=%v close=%v", name, readErr, closeErr)
		}
		v.BinarySHA256[name] = hex.EncodeToString(hash.Sum(nil))
	}
	s.recordCIEvents(t, v)
}

// Write atomically replaces path with a private JSON verdict. An empty set of
// assertions, missing provenance, or any failure of the test cannot produce PASS.
func (v *Verdict) Write(t testing.TB, path string) {
	t.Helper()
	if v.sourceError != nil {
		t.Error(v.sourceError)
	}
	v.Pass = len(v.Assertions) > 0 && v.sourceError == nil && !t.Failed()
	for _, assertion := range v.Assertions {
		v.Pass = v.Pass && assertion.Pass
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatalf("encode verdict: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".verdict-*.json")
	if err != nil {
		t.Fatal(err)
	}
	temporary := file.Name()
	defer os.Remove(temporary)
	_, writeErr := file.Write(append(data, '\n'))
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		t.Fatalf("write verdict: write=%v close=%v", writeErr, closeErr)
	}
	if err := os.Rename(temporary, path); err != nil {
		t.Fatal(err)
	}
	t.Logf("verdict: %s", path)
}
