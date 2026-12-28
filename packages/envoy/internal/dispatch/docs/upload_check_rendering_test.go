//go:build testhooks

package docs

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

//nolint:paralleltest // it records every document render the process makes in the package variable documentRenders (countRenders), which refuses a second recorder and would count the renders of the tests beside it.
func TestTheCheckOfATextRendersItAgainOnlyWhereAnUploadChangesItsTree(t *testing.T) {
	for _, row := range []struct {
		name, markdown, want string
		again                int
	}{
		{"a text that renders to itself", "# Title\n\nOne *word*.\n", "# Title\n\nOne *word*.\n", 0},
		{"a text that renders otherwise", "* one\n* two\n", "- one\n- two\n", 0},
		{
			"an ask that holds what only the server writes",
			":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich?\n:::\n",
			":::ask{#a1 urgency=\"med\" multiple=\"false\"}\nWhich?\n:::\n", 1,
		},
	} {
		for name, rendering := range map[string]func(string) (string, error){"a new document": SeedRendering, "a replacement": ReplacementRendering} {
			renders := countRenders(t)
			got, err := rendering(row.markdown)
			rendered := renders()
			documentRenders.Store(nil)
			if err != nil || got != row.want {
				t.Errorf("%s of %s = %q, %v, want %q", name, row.name, got, err, row.want)
			}
			if len(rendered) != row.again {
				t.Errorf("%s of %s rendered %d times after its check, want %d:\n%s", name, row.name, len(rendered), row.again, renderedList(rendered))
			}
		}
	}
}

func TestASeedsRenderingIsItsTreesOwn(t *testing.T) {
	t.Parallel()
	paths, err := filepath.Glob("../pmdoc/testdata/corpus/*.md")
	if err != nil || len(paths) == 0 {
		t.Fatalf("corpus: %v (%d documents)", err, len(paths))
	}
	seeded := 0
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		seed, err := seedRendering(parseWrittenReplacing(nil, string(raw)))
		if err != nil {
			continue
		}
		seeded++
		markdown, offsets, err := renderTreeWithOffsets(seed.tree)
		if err != nil || seed.markdown != markdown || !reflect.DeepEqual(seed.offsets, offsets) {
			t.Errorf("%s: the seed's rendering and offsets are not the ones of its tree (%v)", filepath.Base(path), err)
		}
	}
	if seeded < len(paths)/2 {
		t.Fatalf("only %d of %d corpus documents seed, too few to hold the rendering", seeded, len(paths))
	}
}
