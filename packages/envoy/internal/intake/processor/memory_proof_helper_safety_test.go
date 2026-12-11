//go:build unix

package processor_test

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/fixtureenv"
)

const memoryProofRole = "ENVOY_MEMORY_PROOF_ROLE"

// The router, probe and refusal remain in ordinary builds. Losing the tagged
// proof must never turn a marked helper into a recursive test runner.
var memoryProofHelper = func(role string) error {
	return fmt.Errorf("role %q requires -tags=intake_memory_proof", role)
}

func runMemoryProofHelper(role string) error {
	if role == "probe" {
		return errors.New("probe role, no tests run")
	}
	return memoryProofHelper(role)
}

func memoryProofCopyRefusal() error {
	if role := os.Getenv(memoryProofRole); role != "" {
		return fmt.Errorf("%s=%s: a helper is running tests without its TestMain; refusing a recursive copy", memoryProofRole, role)
	}
	return nil
}

func memoryProofCopy(t *testing.T) string {
	t.Helper()
	if err := memoryProofCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	return os.Args[0]
}

func TestAProcessStartedAsAMemoryProofHelperStartsNoCopy(t *testing.T) {
	// Not parallel: this tests the process marker inherited by every copy.
	fixtureenv.Unset(t, memoryProofRole)
	if err := memoryProofCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"measure", "omitted-snapshot", "occupancy", "probe"} {
		t.Setenv(memoryProofRole, role)
		if err := memoryProofCopyRefusal(); err == nil || !strings.Contains(err.Error(), memoryProofRole+"="+role) {
			t.Fatalf("role %s: %v; want a refusal naming the marker", role, err)
		}
	}
}

func TestACopyStartedAsAMemoryProofHelperRunsAsTheHelper(t *testing.T) {
	t.Parallel()
	cmd := exec.CommandContext(t.Context(), memoryProofCopy(t), "-h")
	cmd.Env = append(os.Environ(), memoryProofRole+"=probe")
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	const want = "memory proof helper: probe role, no tests run\n"
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || string(out) != want {
		t.Fatalf("helper with -h: %v, %q; want exit 1 and %q (not testing flag usage)", err, out, want)
	}
}
