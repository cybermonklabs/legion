package passless

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/textreaders"
	"github.com/sjawhar/envoy/testcheckout"
)

// moduleRoot is packages/envoy in the declared source tree, which holds the module's Go files.
func moduleRoot(t *testing.T) string {
	t.Helper()
	if os.Getenv("TEST_SRCDIR") != "" && os.Getenv("LEGION_TEST_CHECKOUT") == "" {
		t.Fatal("the Bazel target must declare source_tree so the rule reads only declared sources")
	}
	return filepath.Join(testcheckout.Dir(t), "..", "..", "..", "..")
}

func TestPackagesWithoutAnAnalysisPassUseTheSharedReaders(t *testing.T) {
	var stale bool
	switch value := os.Getenv("TEXT_READERS_STALE"); value {
	case "":
	case "1":
		stale = true
	default:
		t.Fatalf("TEXT_READERS_STALE=%s: set it to 1 to report stale entries, or leave it unset", value)
	}
	diagnostics, err := textreaders.CheckPassless(moduleRoot(t), stale)
	if err != nil {
		t.Fatal(err)
	}
	if len(diagnostics) != 0 {
		t.Fatal("\n" + strings.Join(diagnostics, "\n"))
	}
}

// Each writer messages.txt names is a file or a directory of the module, so a writer that was
// moved or deleted fails here rather than leaving a message no writer names.
func TestEveryWriterOfAMessageIsInTheModule(t *testing.T) {
	root := moduleRoot(t)
	for _, message := range textreaders.Messages {
		for _, writer := range message.Writers {
			if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(writer))); err != nil {
				t.Errorf("messages.txt's %s names %s, which is no file or directory of the module: %v", message.Text, writer, err)
			}
		}
	}
}
