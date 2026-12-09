package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/configurations"
)

func TestReleaseSourceModeUsesTheExecutingLegionConstructor(t *testing.T) {
	witness := "packages/daemon/cmd/legion/platform_darwin_arm64.go"
	root := fixtureRepo(t, map[string]string{
		"go.work":                            "go 1.27.3\n\nuse (\n ./packages/envoy\n ./packages/daemon\n)\n",
		"packages/daemon/go.mod":             "module example.test/daemon\n\ngo 1.27.3\n",
		"packages/daemon/cmd/legion/main.go": "package main\n\nfunc main(){}\n",
		witness:                              "package main\n",
		".github/go-release-targets.json":    `{"legion":["linux/amd64","darwin/arm64"],"envoy":[]}`,
	})
	if err := os.MkdirAll(filepath.Join(root, ".github", "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"release-build-legion.sh", "release-push.sh"} {
		source, err := filepath.Abs(filepath.Join("..", "..", "..", "..", ".github", "scripts", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(source, filepath.Join(root, ".github", "scripts", name)); err != nil {
			t.Fatal(err)
		}
	}
	stamps, err := filepath.Abs(filepath.Join("..", "..", "..", "..", ".github", "legion-release-stamps.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(stamps, filepath.Join(root, ".github", "legion-release-stamps.json")); err != nil {
		t.Fatal(err)
	}
	filesForTargets := func() ([]string, error) {
		targets, err := commandOutput(root, ".", []string{"bash", ".github/scripts/release-push.sh", "legion-targets"}, inventoryEnvironment())
		if err != nil {
			return nil, err
		}
		var files []string
		for _, target := range strings.Fields(string(targets)) {
			command := hostCompile{
				Target:    "//packages/daemon/cmd/legion:legion_release_" + strings.ReplaceAll(target, "/", "_"),
				Run:       configurationRun{GOOS: "linux", GOARCH: "arm64", Configuration: configurations.Configuration{Name: "release-builds", Command: "test"}},
				OwnMarker: true,
				Command:   hostCommand{Directory: ".", Describe: []string{"bash", ".github/scripts/release-build-legion.sh", "sources", target}},
			}
			listed, _, err := hostFiles(root, command)
			if err != nil {
				return nil, err
			}
			files = append(files, listed...)
		}
		return files, nil
	}
	files, err := filesForTargets()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(files, filepath.Join(root, witness)) {
		t.Fatal("real release source mode lost a shipped non-host platform")
	}
	// Only the canonical platform list changes. The production constructor no longer selects
	// the removed platform's files.
	if err := os.WriteFile(filepath.Join(root, ".github", "go-release-targets.json"), []byte(`{"legion":["linux/amd64"],"envoy":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	files, err = filesForTargets()
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(files, filepath.Join(root, witness)) {
		t.Fatal("removed release platform retained compilation credit")
	}
	// A refused list is not partial compilation coverage from the commands emitted before it.
	if err := os.WriteFile(filepath.Join(root, ".github", "go-release-targets.json"), []byte(`{"invalid":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := filesForTargets(); err == nil {
		t.Fatal("failed target-list read became source coverage")
	}
}
