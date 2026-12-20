package repositoryinputs

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// A file a script names by the script's own directory is data the run reads: setup-bazel's
// sandbox-rc.sh reads sandbox.bazelrc beside it, whose option lines key every test. A bare name
// may name a file anywhere, and a name beside the script that does not exist is no input.
func TestExecutedByCIReadsFilesBesideAScript(t *testing.T) {
	root := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		full := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(".github/workflows/ci.yaml", "jobs:\n  a:\n    steps:\n      - uses: ./.github/actions/setup\n")
	write(".github/actions/setup/action.yml",
		"runs:\n  using: composite\n  steps:\n    - run: '\"$GITHUB_ACTION_PATH/rc.sh\"'\n      shell: bash\n")
	write(".github/actions/setup/rc.sh", `file=${1:-"$(dirname "${BASH_SOURCE[0]}")/sandbox.bazelrc"}
pins=$here/pins.txt
python3 "$(dirname "${BASH_SOURCE[0]}")/stamp.py"
name="BUILD.bazel"
gone=$here/missing.txt
`)
	write(".github/actions/setup/stamp.py", "print('stamp')\n")
	write(".github/actions/setup/sandbox.bazelrc", "build --spawn_strategy=linux-sandbox\n")
	write(".github/actions/setup/pins.txt", "pin\n")
	write(".github/actions/setup/BUILD.bazel", "")

	execution, err := ExecutedByCI(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{".github/actions/setup/rc.sh", ".github/actions/setup/stamp.py"} {
		if !slices.Contains(execution.Files, file) {
			t.Errorf("Files %v lacks %s", execution.Files, file)
		}
	}
	want := []string{".github/actions/setup/pins.txt", ".github/actions/setup/sandbox.bazelrc"}
	if !slices.Equal(execution.Data, want) {
		t.Errorf("Data = %v, want %v", execution.Data, want)
	}
}

// A path that climbs from a file's own directory names the file it cleans to: setup-bazel and the
// install actions source `$GITHUB_ACTION_PATH/../../scripts/ci-tools.sh`. A path that climbs out
// of the checkout names nothing in it.
func TestExecutedByCIFollowsPathsThatClimbFromAFilesDirectory(t *testing.T) {
	root := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		full := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(".github/workflows/ci.yaml", "jobs:\n  a:\n    steps:\n      - uses: ./.github/actions/setup\n")
	write(".github/actions/setup/action.yml",
		"runs:\n  using: composite\n  steps:\n    - run: 'source \"$GITHUB_ACTION_PATH/../../scripts/tools.sh\"'\n      shell: bash\n")
	write(".github/scripts/tools.sh", `pins="$(dirname "${BASH_SOURCE[0]}")/../tools.yaml"
outside=$here/../../../../etc/hosts
`)
	write(".github/tools.yaml", "tool: 1\n")
	// The same path from the checkout's root, which a bare `scripts/tools.sh` would name.
	write("scripts/tools.sh", "echo decoy\n")

	execution, err := ExecutedByCI(root)
	if err != nil {
		t.Fatal(err)
	}
	wantFiles := []string{".github/actions/setup/action.yml", ".github/scripts/tools.sh", ".github/workflows/ci.yaml"}
	if !slices.Equal(execution.Files, wantFiles) {
		t.Errorf("Files = %v, want %v", execution.Files, wantFiles)
	}
	if want := []string{".github/tools.yaml"}; !slices.Equal(execution.Data, want) {
		t.Errorf("Data = %v, want %v", execution.Data, want)
	}
}
