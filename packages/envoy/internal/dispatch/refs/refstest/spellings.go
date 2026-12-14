package refstest

import (
	"encoding/json"
	"os"
	"testing"
)

// EngineSpelling lets refs and docs exercise the same writer output that pmdoc compares.
// Both packages run with their package directory as the working directory.
func EngineSpelling(t *testing.T, name string) string {
	t.Helper()
	return spellingIn(t, "../pmdoc/testdata/engine-spelled-versions.json", name)
}

// EngineRowSpelling is the engine writer's spelling of one of the documents refs' kept-version rows
// store as the switch's write, by its name in refs/testdata/engine-spelled-rows.json, "corpus
// <file>". The engine writer's TestWriteEngineSpellings (pmdoc's version_read_test.go at
// ee75970a9b78406d95aeed99caac7bc55cf3a2b4) writes that file's JSON at the switch's head
// bae678444b3bae5c58ffe899e1e2f0f544bdbfa0, over a directory of those documents: the head whose
// run of it reproduces pmdoc's engine-spelled-versions.json byte for byte, but for the reworded
// corpus callout.md paragraph that pmdoc's engineSpelledVersions names. The file holds that
// JSON as Biome formats it, since refs' testdata is not among the paths Biome leaves alone.
func EngineRowSpelling(t *testing.T, name string) string {
	t.Helper()
	return spellingIn(t, "../refs/testdata/engine-spelled-rows.json", name)
}

func spellingIn(t *testing.T, path, name string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Versions []struct{ Name, Markdown string }
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, version := range fixture.Versions {
		if version.Name == name {
			return version.Markdown
		}
	}
	t.Fatalf("the engine spelling fixture %s has no %q", path, name)
	return ""
}
