package repositoryinputs

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestExecutedByCIFollowsDispatchCLIFromExtractedAction(t *testing.T) {
	root := t.TempDir()
	for file, contents := range map[string]string{
		".github/workflows/ci.yaml": "steps:\n  - uses: ./.github/actions/dispatch-results\n",
		".github/actions/dispatch-results/action.yml": `runs:
  using: composite
  steps:
    - run: bash "$GITHUB_ACTION_PATH/report.sh"
`,
		".github/actions/dispatch-results/report.sh": `#!/usr/bin/env bash
spec-check report --dispatch-cli "bun packages/envoy-client/bin/dispatch.ts"
`,
		"packages/envoy-client/bin/dispatch.ts": "#!/usr/bin/env bun\n",
	} {
		filename := filepath.Join(root, filepath.FromSlash(file))
		if err := os.MkdirAll(filepath.Dir(filename), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filename, []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ExecutedByCI(root)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		".github/actions/dispatch-results/action.yml",
		".github/actions/dispatch-results/report.sh",
		".github/workflows/ci.yaml",
		"packages/envoy-client/bin/dispatch.ts",
	}
	if !slices.Equal(got.Files, want) {
		t.Fatalf("files = %q, want %q", got.Files, want)
	}
}
