package docbuild_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/openapifiles"
)

func TestEachRenderedSchemaComponentHasItsCommittedName(t *testing.T) {
	files, err := app.RenderOpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	root := repositoryRoot(t)
	for _, file := range files {
		entries, err := openapifiles.Split(file.Bytes)
		if err != nil {
			t.Fatalf("split %s: %v", file.Path, err)
		}
		var rendered []string
		for name := range entries {
			if component, ok := strings.CutPrefix(filepath.ToSlash(name), "components/schemas/"); ok {
				rendered = append(rendered, component)
			}
		}
		directory := filepath.Join(root, filepath.FromSlash(openapifiles.Directory(file.Path)), "components", "schemas")
		listed, err := os.ReadDir(directory)
		if err != nil {
			t.Fatalf("read the committed components of %s: %v", file.Path, err)
		}
		var committed []string
		for _, entry := range listed {
			committed = append(committed, entry.Name())
		}
		for _, name := range rendered {
			if !slices.Contains(committed, name) {
				t.Errorf("%s renders the schema component %s, which %s does not hold: give its Go type the committed name in the schemaNames table of internal/dispatch/api, or regenerate with envoy-dispatch openapi where the name is meant to change", file.Path, name, directory)
			}
		}
		for _, name := range committed {
			if !slices.Contains(rendered, name) {
				t.Errorf("%s holds the schema component %s, which %s no longer renders", directory, name, file.Path)
			}
		}
	}
}

func repositoryRoot(t *testing.T) string {
	t.Helper()
	directory, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if info, err := os.Stat(filepath.Join(directory, "packages", "contracts", "schemas")); err == nil && info.IsDir() {
			return directory
		}
		parent := filepath.Dir(directory)
		if parent == directory {
			t.Fatal("no directory above the test holds packages/contracts/schemas")
		}
		directory = parent
	}
}
