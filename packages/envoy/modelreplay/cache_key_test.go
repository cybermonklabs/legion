package modelreplay

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTraceKeyMissesOnAChangeToAnyInput(t *testing.T) {
	t.Parallel()
	root := cacheRoot(t)
	write(t, filepath.Join(root, "models/m/lib/dep.qnt"), "module dep {\n  import leaf.* from \"./leaf.qnt\"\n}\n")
	write(t, filepath.Join(root, "models/m/lib/leaf.qnt.qnt"), "module leaf {\n  val x = 1\n}\n")
	q := Quint(t)
	q.root = root
	// A cache directory of its own, so every key here is taken through the memo of resolved
	// sources that a cached call reads.
	cache := t.TempDir()
	base, err := q.traceKey(t, cache, cacheOpts)
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := q.traceKey(t, cache, cacheOpts); again != base {
		t.Fatal("the same inputs gave two keys")
	}
	// Identical fault trees have different absolute roots but must share their traces.
	copyRoot := cacheRoot(t)
	write(t, filepath.Join(copyRoot, "models/m/lib/dep.qnt"), "module dep {\n  import leaf.* from \"./leaf.qnt\"\n}\n")
	write(t, filepath.Join(copyRoot, "models/m/lib/leaf.qnt.qnt"), "module leaf {\n  val x = 1\n}\n")
	copy := q
	copy.root = copyRoot
	if again, err := copy.traceKey(t, cache, cacheOpts); err != nil || again != base {
		t.Fatalf("an identical fault tree changed the key: %s (%v)", again, err)
	}
	// A file the main file does not import decides nothing.
	write(t, filepath.Join(root, "models/m/unrelated.qnt"), "module unrelated { val y = 2 }\n")
	if again, _ := q.traceKey(t, cache, cacheOpts); again != base {
		t.Fatal("a file the model does not import changed the key")
	}
	changes := map[string]func(q *QuintRunner, o *RunOptions){
		"main":      func(_ *QuintRunner, o *RunOptions) { o.Main = "models/m/copy.qnt" },
		"module":    func(_ *QuintRunner, o *RunOptions) { o.Module = "other" },
		"seed":      func(_ *QuintRunner, o *RunOptions) { o.Seed = "0x2" },
		"traces":    func(_ *QuintRunner, o *RunOptions) { o.Traces++ },
		"samples":   func(_ *QuintRunner, o *RunOptions) { o.Samples++ },
		"steps":     func(_ *QuintRunner, o *RunOptions) { o.Steps++ },
		"quint":     func(q *QuintRunner, _ *RunOptions) { q.version = "0.36.0" },
		"evaluator": func(q *QuintRunner, _ *RunOptions) { q.evaluator = "0.9.0" },
	}
	write(t, filepath.Join(root, "models/m/copy.qnt"), "module main {\n  import dep.* from \"./lib/dep\"\n}\n")
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			changed, opts := q, cacheOpts
			change(&changed, &opts)
			if key, err := changed.traceKey(t, cache, opts); err != nil || key == base {
				t.Fatalf("a change to %s kept the key (%v)", name, err)
			}
		})
	}
	for _, file := range []string{"models/m/main.qnt", "models/m/lib/dep.qnt", "models/m/lib/leaf.qnt.qnt"} {
		t.Run(file, func(t *testing.T) {
			path := filepath.Join(root, file)
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			write(t, path, string(before)+"// edited\n")
			if key, err := q.traceKey(t, cache, cacheOpts); err != nil || key == base {
				t.Errorf("an edit of %s kept the key (%v)", file, err)
			}
			write(t, path, string(before))
		})
	}
}
