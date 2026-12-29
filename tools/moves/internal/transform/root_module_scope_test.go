package transform_test

import (
	"context"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/tools/moves/internal/manifest"
	"github.com/cybermonklabs/legion/tools/moves/internal/testrepo"
	"github.com/cybermonklabs/legion/tools/moves/internal/transform"
)

func TestRenameScopesRootModuleSymbolsToItsYAMLSection(t *testing.T) {
	t.Parallel()
	const target = ".github/legs.yaml"
	const before = `# Keep internal/redact outside the module section.
".":
  root-go:
    1:
      - internal/redact
unrelated:
  - internal/redact
`
	const want = `# Keep internal/redact outside the module section.
".":
  root-go:
    1:
      - redact
unrelated:
  - internal/redact`
	r, dir, tree := repo(t, map[string]string{
		"go.mod":                    "module example.com/root\n\ngo 1.27\n",
		"internal/redact/redact.go": "package redact\n",
		target:                      before,
	})
	m := manifest.Manifest{
		ID:           "20261207190000-root-redact",
		Kind:         manifest.FileRename,
		Sources:      []string{"internal/redact/redact.go"},
		Destinations: []string{"redact/redact.go"},
		NonGoTargets: []string{target},
		Symbols:      map[string]string{"internal/redact": "redact"},
		SymbolsScope: manifest.ScopeModule,
		Writes:       []string{"internal/redact", "redact", target},
	}
	got, err := transform.Apply(testrepo.Context(context.Background()), r, tree, m)
	if err != nil {
		t.Fatal(err)
	}
	if text := strings.TrimSuffix(testrepo.Show(t, dir, got, target), "\n"); text != want {
		t.Fatalf("root module scope changed text outside its YAML section:\n%s\nwant:\n%s", text, want)
	}
}
