package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/legion/tools/internal/testcheckout"
	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/selection"
)

// TestMain runs the tests in the checkout's directory of this package, as go test does. Under Bazel
// the test starts in its runfiles tree of links, and the repository TestActualNestedModelCommand
// reads is the checkout, whose own manifest and paths manifest.Load validates (a runfiles tree of
// links is not one); this file's link resolves to the checkout's copy.
func TestMain(m *testing.M) {
	testcheckout.Main(m, "replacements_test.go")
}

func TestActualNestedModelCommand(t *testing.T) {
	s, m := replacementFixture(t)
	// The repository is the checkout, found from the directory the tests run in (TestMain).
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	source, err := manifest.Root(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Use the actual branch command and its committed manifest, not a program standing in for it.
	s.Root = source
	catalog, err := manifest.Load(t.Context(), source)
	if err != nil {
		t.Fatalf("source catalog control: %v", err)
	}
	if catalog.Len() < 2 {
		t.Fatal("nested command control needs a multi-model manifest")
	}
	models := catalog.Models()
	// The nested command below selects this model by id, so the tree is its own.
	i := slices.IndexFunc(models, func(model manifest.Model) bool { return model.ID == "fixture" })
	if i < 0 {
		t.Fatalf("the committed manifest has no model fixture: %v", models)
	}
	m = models[i]
	s.Packages = (&selection.Packages{Root: source, Run: checker.Capture}).List
	tree, err := s.tree(t.Context(), m, treeOptions{test: &m.GoTests[0]})
	if err != nil {
		t.Fatal(err)
	}
	env := checker.Environment()
	env["GOWORK"] = filepath.Join(tree, "go.work")
	out := checker.Capture(t.Context(), checker.Command{Args: []string{"go", "run", "./models/cmd/models", "select", "--model", "fixture", "--depth", "ci"}, Dir: filepath.Join(tree, "tools"), Env: env, SplitStderr: true})
	if out.Incomplete() || out.Code != 0 {
		t.Fatalf("actual nested command: %+v", out)
	}
	var selected []selection.Leg
	if err := json.Unmarshal([]byte(out.Text), &selected); err != nil || len(selected) != 1 || selected[0].ID != "fixture" {
		t.Fatalf("nested selection result: %s (%v)", out.Text, err)
	}
}
