// Package nightlyprobe holds the deep formal-model budget to the timeout Bazel gives an enormous
// test in the nightly run, the one run of the deep model targets.
package nightlyprobe

import (
	"os"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

// TestEnormousTimeoutIsTheDeepBudget runs as a test of size enormous, which only the nightly run
// selects (bazel test --config=nightly --test_size_filters=enormous). Bazel sets TEST_TIMEOUT to
// the timeout it applies, so a later --test_timeout in .bazelrc, a changed config or a flag on the
// command line is the value read here, not a line of a file.
func TestEnormousTimeoutIsTheDeepBudget(t *testing.T) {
	raw := os.Getenv("TEST_TIMEOUT")
	timeout, err := strconv.Atoi(raw)
	if err != nil {
		t.Fatalf("TEST_TIMEOUT=%q: Bazel sets it for every test; run this through bazel test", raw)
	}
	if timeout != manifest.DeepTimeoutSeconds {
		t.Fatalf("Bazel gives this enormous test %d s, but a deep depth's checks may total %d s (manifest.DeepTimeoutSeconds): run it with --config=nightly, or make .bazelrc's test:nightly --test_timeout and the constant agree", timeout, manifest.DeepTimeoutSeconds)
	}
}
