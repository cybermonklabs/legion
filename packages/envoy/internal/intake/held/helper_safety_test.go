package held_test

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/fixtureenv"
)

const heldHelperRole = "ENVOY_HELD_TEST_ROLE"

// Keep the refusal and both tests separate from TestMain. Even a build that
// omits the router must refuse recursive copies and fail the marked -h test.
func heldCopyRefusal() error {
	if role := os.Getenv(heldHelperRole); role != "" {
		return fmt.Errorf("%s=%s: a helper is running tests without its TestMain; refusing a recursive copy", heldHelperRole, role)
	}
	return nil
}

func heldCopy(t *testing.T) string {
	t.Helper()
	if err := heldCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	return os.Args[0]
}

func TestAProcessStartedAsAHeldHelperStartsNoCopy(t *testing.T) {
	// Not parallel: this tests each role's inherited process marker.
	fixtureenv.Unset(t, heldHelperRole)
	if err := heldCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"server", "measure", "churn", "probe"} {
		t.Setenv(heldHelperRole, role)
		if err := heldCopyRefusal(); err == nil || !strings.Contains(err.Error(), heldHelperRole+"="+role) {
			t.Fatalf("role %s: %v; want a refusal naming the marker", role, err)
		}
	}
}

func TestACopyStartedAsAHeldHelperRunsAsTheHelper(t *testing.T) {
	t.Parallel()
	cmd := exec.CommandContext(t.Context(), heldCopy(t), "-h")
	cmd.Env = append(os.Environ(), heldHelperRole+"=probe")
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	const want = "held helper: probe role, no tests run\n"
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || string(out) != want {
		t.Fatalf("helper with -h: %v, %q; want exit 1 and %q (not testing flag usage)", err, out, want)
	}
}
