package pmdoc

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// storeMigrations is the store's migration directory, which this test reads from the checkout.
const storeMigrations = "../store/migrations"

// versionTuple is one `version` tuple a type migration appends to a block type's supertag node:
// the record that it moved that type to the version it names. A migration that only rewrites a
// node at the version the store already holds appends none, as
// 20261203111020_graph_supertags_ask_waits_on_person does at 15.
var versionTuple = regexp.MustCompile(`\(\s*'supertag'\s*,\s*'[a-z_]+'\s*,\s*'version'\s*,\s*'value'\s*,\s*'(\d+)'`)

// TestNoTwoTypeMigrationsRaiseBlocksToOneVersion fails where two type migrations each move the
// block types to the same version. Two branches that each raise blocks.json from one version
// write such a pair, and each states the store at that version without the other's change, so the
// branch that merges second renumbers its version first.
func TestNoTwoTypeMigrationsRaiseBlocksToOneVersion(t *testing.T) {
	t.Parallel()
	entries, err := os.ReadDir(storeMigrations)
	if err != nil {
		t.Fatal(err)
	}
	raisedBy := map[int]string{}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.Contains(name, "_graph_supertags") || !strings.HasSuffix(name, ".up.sql") {
			continue
		}
		text, err := os.ReadFile(filepath.Join(storeMigrations, name))
		if err != nil {
			t.Fatal(err)
		}
		versions := map[int]bool{}
		for _, match := range versionTuple.FindAllStringSubmatch(string(text), -1) {
			version, err := strconv.Atoi(match[1])
			if err != nil {
				t.Fatalf("%s: version %q: %v", name, match[1], err)
			}
			versions[version] = true
		}
		for version := range versions {
			if earlier, raised := raisedBy[version]; raised {
				t.Errorf("%s and %s each move the block types to version %d: renumber the later one to the version above every earlier type migration's, and raise blocks.json to it", earlier, name, version)
			}
			raisedBy[version] = name
		}
	}
	if len(raisedBy) == 0 {
		t.Fatalf("read no type migration that moves a block type's version in %s", storeMigrations)
	}
	// The store learns a version only from a type migration, so the version from which check
	// reads ci_target needs one.
	selectors, present := Element{Kind: AttributeElement, Block: "check", Name: "ci_target"}.Versions()
	if !present {
		t.Fatal("blocks.json declares no ci_target on check")
	}
	if _, raised := raisedBy[selectors.Since]; !raised {
		t.Errorf("no type migration moves the block types to version %d, from which check reads ci_target", selectors.Since)
	}
}
