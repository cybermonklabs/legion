package modelreplay

import (
	"path/filepath"
	"testing"
)

// A hit on the stall-notice model cost 2.1 s of parsing before the cache remembered the list of
// sources Quint resolves, where the traces it then read cost 4 ms.
func TestCachedCallsParseAModelOnlyWhenItsSourcesChange(t *testing.T) {
	// Not parallel: the cache directory is a process-wide test input (t.Setenv below).
	quint := fakeQuint(t)
	root := cacheRoot(t)
	q := QuintRunner{root: root, binary: quint.binary, home: t.TempDir()}
	t.Setenv(TraceCacheEnv, t.TempDir())
	for call := range 3 {
		if traces := cachedRun(t, q, cacheOpts, "a repeated cache call"); len(traces) != 1 {
			t.Fatalf("call %d decoded %+v, want the one test trace", call, traces)
		}
	}
	if parses, generations := counted(t, quint.count, "parse"), runs(t, quint.count); parses != 1 || generations != 1 {
		t.Fatalf("three calls of one model parsed it %d times and generated %d times, want one of each", parses, generations)
	}
	// The model's own file is the memo's name, and a file it imports is one of the digests in it.
	for _, edit := range []struct{ file, content string }{
		{"models/m/lib/dep.qnt", "module dep {\n  val x = 2\n}\n"},
		{"models/m/main.qnt", "module main {\n  import dep.* from \"./lib/dep\"\n  val y = 1\n}\n"},
	} {
		write(t, filepath.Join(root, edit.file), edit.content)
		cachedRun(t, q, cacheOpts, "the cache call after an edit of "+edit.file)
	}
	if parses, generations := counted(t, quint.count, "parse"), runs(t, quint.count); parses != 3 || generations != 3 {
		t.Fatalf("two edited sources parsed the model %d times in all and generated %d times, want 3 of each", parses, generations)
	}
	// A file the model does not import is in no memo, so it changes neither.
	write(t, filepath.Join(root, "models/m/unrelated.qnt"), "module unrelated { val y = 2 }\n")
	cachedRun(t, q, cacheOpts, "the cache call after an edit of a file the model does not import")
	if parses, generations := counted(t, quint.count, "parse"), runs(t, quint.count); parses != 3 || generations != 3 {
		t.Fatalf("a file the model does not import parsed it %d times in all and generated %d times, want 3 of each", parses, generations)
	}
}

// Another process of the same run reads the memo the first wrote: the cache directory holds it,
// not the process.
func TestOneProcessParsesAModelForTheProcessesThatShareItsCache(t *testing.T) {
	// Not parallel: the cache directory is a process-wide test input (t.Setenv below).
	quint := fakeQuint(t)
	// One QUINT_HOME, as the runner gives every tree of a run, so the two runners differ in
	// nothing the key holds but their roots.
	home := t.TempDir()
	first := QuintRunner{root: cacheRoot(t), binary: quint.binary, home: home}
	t.Setenv(TraceCacheEnv, t.TempDir())
	cachedRun(t, first, cacheOpts, "the first cache call")
	// A second runner in an identical tree, as the baseline and a Go-only fault's tree are.
	second := QuintRunner{root: cacheRoot(t), binary: quint.binary, home: home}
	cachedRun(t, second, cacheOpts, "a cache call from an identical tree")
	if parses, generations := counted(t, quint.count, "parse"), runs(t, quint.count); parses != 1 || generations != 1 {
		t.Fatalf("two identical trees parsed the model %d times and generated %d times, want one of each", parses, generations)
	}
}
