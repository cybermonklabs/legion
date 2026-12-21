package repositoryinputs

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestExecutedByCIIncludesHostLegTools(t *testing.T) {
	root := t.TempDir()
	for file, contents := range map[string]string{
		".github/workflows/ci.yaml": "steps:\n  - uses: ./.github/actions/setup-bazel\n",
		".github/actions/setup-bazel/action.yml": `runs:
  using: composite
  steps:
    - run: bash "$GITHUB_WORKSPACE/.github/scripts/build-ci-report-tool.sh" --prepare "$RUNNER_TEMP/tools"
`,
		".github/scripts/build-ci-report-tool.sh": `#!/usr/bin/env bash
build_tools() {
  local -A ci_bazel_tools=(
    [connections]=//pkg/store/cmd/connections:connections
    [report]=//pkg/report:report
    # [unused]=//pkg/comment:comment
  )
  local -A unrelated=(
    [example]=//pkg/example:example
  )
  bazel build --config=ci "${ci_bazel_tools[@]}"
}
build_tools
`,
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
	want := []string{"//pkg/report:report", "//pkg/store/cmd/connections:connections"}
	if !slices.Equal(got.Tools, want) {
		t.Fatalf("tools = %q, want %q", got.Tools, want)
	}
}
