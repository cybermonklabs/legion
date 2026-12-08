package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/configurations"
)

func TestReleaseSourceModeUsesTheExecutingTargetLoops(t *testing.T) {
	witness := "packages/daemon/cmd/legion/platform_darwin_arm64.go"
	root := fixtureRepo(t, map[string]string{
		"go.work":                                   "go 1.27.3\n\nuse (\n ./packages/envoy\n ./packages/daemon\n ./packages/envoy/infra\n)\n",
		"packages/daemon/go.mod":                    "module example.test/daemon\n\ngo 1.27.3\n",
		"packages/daemon/cmd/legion/main.go":        "package main\n\nfunc main(){}\n",
		witness:                                     "package main\n",
		"packages/envoy/cmd/cipher/main.go":         "package main\n\nfunc main(){}\n",
		"packages/envoy/infra/go.mod":               "module example.test/infra\n\ngo 1.27.3\n",
		"packages/envoy/infra/cmd/plugin/main.go":   "package main\n\nfunc main(){}\n",
		".github/go-release-targets.json":           `{"legion":["linux/amd64","darwin/arm64"],"envoy":[]}`,
		".github/agent-secrets-client-targets.json": `{"agent-secrets-client":["darwin/arm64"]}`,
		".github/envoy-infra-targets.json":          `{"envoy-infra":["linux/amd64"]}`,
	})
	if err := os.MkdirAll(filepath.Join(root, ".github", "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"go-release-notices.sh", "release-build-legion.sh", "release-push.sh"} {
		source, err := filepath.Abs(filepath.Join("..", "..", "..", "..", ".github", "scripts", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(source, filepath.Join(root, ".github", "scripts", name)); err != nil {
			t.Fatal(err)
		}
	}
	command := hostCompile{
		Target:    "//.github/scripts:go_release_notices",
		Run:       configurationRun{GOOS: "linux", GOARCH: "arm64", Configuration: configurations.Configuration{Name: "lint", Command: "test"}},
		OwnMarker: true,
		Command:   hostCommand{Directory: ".", Describe: []string{"bash", ".github/scripts/go-release-notices.sh", "-list"}},
	}
	files, _, err := hostFiles(root, command)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(files, filepath.Join(root, witness)) {
		t.Fatal("real release source mode lost a shipped non-host platform")
	}
	// Only the canonical target-list input changes. The actual constructor's source mode must
	// stop crediting that platform; cipher/infra's genuine routes cannot cover a daemon file.
	if err := os.WriteFile(filepath.Join(root, ".github", "go-release-targets.json"), []byte(`{"legion":["linux/amd64"],"envoy":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	files, _, err = hostFiles(root, command)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(files, filepath.Join(root, witness)) {
		t.Fatal("removed release platform retained compilation credit")
	}
	// A refused list is not partial compilation coverage from the commands emitted before it.
	if err := os.WriteFile(filepath.Join(root, ".github", "envoy-infra-targets.json"), []byte(`{"invalid":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := hostFiles(root, command); err == nil {
		t.Fatal("failed target-list read became source coverage")
	}
}
