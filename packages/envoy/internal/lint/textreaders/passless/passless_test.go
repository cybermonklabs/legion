package passless

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/textreaders"
	"github.com/sjawhar/envoy/testcheckout"
)

func TestPackagesWithoutAnAnalysisPassUseTheSharedReaders(t *testing.T) {
	if os.Getenv("TEST_SRCDIR") != "" && os.Getenv("LEGION_TEST_CHECKOUT") == "" {
		t.Fatal("the Bazel target must declare source_tree so the rule reads only declared sources")
	}
	var stale bool
	switch value := os.Getenv("TEXT_READERS_STALE"); value {
	case "":
	case "1":
		stale = true
	default:
		t.Fatalf("TEXT_READERS_STALE=%s: set it to 1 to report stale entries, or leave it unset", value)
	}
	root := filepath.Join(testcheckout.Dir(t), "..", "..", "..", "..")
	diagnostics, err := textreaders.CheckPassless(root, stale)
	if err != nil {
		t.Fatal(err)
	}
	if len(diagnostics) != 0 {
		t.Fatal("\n" + strings.Join(diagnostics, "\n"))
	}
}
