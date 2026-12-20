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

// The label the window writes is the label CI reads: each label name ci.yaml compares with, and the
// HELD_LABEL of the gate (gate.py) and of its state read (pr-state.sh), is mergewindow.HeldLabel. A
// change of one of them alone would test the pull requests the window holds. A file that names no
// held label fails too, so a reworded file cannot pass by matching nothing.
func TestTheHeldLabelIsTheLabelCIReads(t *testing.T) {
	t.Parallel()
	for _, file := range []struct {
		path string
		name *regexp.Regexp
	}{
		{".github/workflows/ci.yaml", regexp.MustCompile(`label\.name\s*[!=]=\s*'([^']*)'`)},
		{".github/scripts/ci-targets/gate.py", regexp.MustCompile(`(?m)^HELD_LABEL\s*=\s*"([^"]*)"`)},
		{".github/scripts/ci-targets/pr-state.sh", regexp.MustCompile(`(?m)^HELD_LABEL=(\S*)`)},
	} {
		body, err := os.ReadFile(filepath.Join(repoRoot, file.path))
		if err != nil {
			t.Fatalf("read %s: %v", file.path, err)
		}
		names := file.name.FindAllStringSubmatch(string(body), -1)
		if len(names) == 0 {
			t.Errorf("%s names no held label (%s)", file.path, file.name)
		}
		for _, name := range names {
			if name[1] != mergewindow.HeldLabel {
				t.Errorf("%s names the held label %q; the window writes %q (mergewindow.HeldLabel)", file.path, name[1], mergewindow.HeldLabel)
			}
		}
	}
}
