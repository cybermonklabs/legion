package mergewindow_test

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// repoRoot is the repository's root from this package's directory, which is the test's working
// directory under go test and in its Bazel runfiles tree alike.
const repoRoot = "../../../../.."

// The label the window writes is the label CI reads: the HELD_LABEL of the gate (gate.py) and of
// its state read (pr-state.sh), and each label name ci.yaml compares with, is mergewindow.HeldLabel.
// A change of one of them alone would test the pull requests the window holds. gate.py or
// pr-state.sh naming no held label fails too, so a reworded file cannot pass by matching nothing.
// Since #10768 ci.yaml compares no label name (every event of a non-draft head runs the cheap
// checks, and the gate decides the hold), so it may name none, but any name it compares must be
// the held label.
func TestTheHeldLabelIsTheLabelCIReads(t *testing.T) {
	t.Parallel()
	for _, file := range []struct {
		path     string
		name     *regexp.Regexp
		optional bool
	}{
		{".github/workflows/ci.yaml", regexp.MustCompile(`label\.name\s*[!=]=\s*'([^']*)'`), true},
		{".github/scripts/ci-targets/gate.py", regexp.MustCompile(`(?m)^HELD_LABEL\s*=\s*"([^"]*)"`), false},
		{".github/scripts/ci-targets/pr-state.sh", regexp.MustCompile(`(?m)^HELD_LABEL=(\S*)`), false},
	} {
		body, err := os.ReadFile(filepath.Join(repoRoot, file.path))
		if err != nil {
			t.Fatalf("read %s: %v", file.path, err)
		}
		names := file.name.FindAllStringSubmatch(string(body), -1)
		if len(names) == 0 && !file.optional {
			t.Errorf("%s names no held label (%s)", file.path, file.name)
		}
		for _, name := range names {
			if name[1] != mergewindow.HeldLabel {
				t.Errorf("%s names the held label %q; the window writes %q (mergewindow.HeldLabel)", file.path, name[1], mergewindow.HeldLabel)
			}
		}
	}
}
