package modelreplay

import (
	"math/big"
	"path/filepath"
	"testing"
)

// Not parallel: these regressions change the process-wide trace-cache environment.
func TestCacheFollowsQuintResolvedSources(t *testing.T) {
	for _, tc := range []struct {
		name, preface, imported, dependency string
	}{
		{"comment between from and path", "", `/* valid comment */ "./dep"`, "dep.qnt"},
		{"Quint appends the suffix unconditionally", "", `"./dep.qnt"`, "dep.qnt.qnt"},
		{"comment text is not an import", "// copied from \"missing-not-imported\"\n", `"./dep"`, "dep.qnt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := Quint(t)
			q.root = t.TempDir()
			write(t, filepath.Join(q.root, "models/main.qnt"), tc.preface+`module main {
  import dep.* from `+tc.imported+`
  var count: int
  action init = count' = x
  action step = count' = count + 1
}
`)
			write(t, filepath.Join(q.root, "models/dep.qnt"), "module dep { val x = 1 }\n")
			dependency := filepath.Join(q.root, "models", tc.dependency)
			write(t, dependency, "module dep { val x = 1 }\n")
			opts := RunOptions{Main: "models/main.qnt", Module: "main", Seed: "0x1", Traces: 1, Samples: 1, Steps: 4}
			t.Setenv(TraceCacheEnv, t.TempDir())
			first := initialCount(t, q.Run(t, opts))
			write(t, dependency, "module dep { val x = 9 }\n")
			cached := initialCount(t, q.Run(t, opts))
			t.Setenv(TraceCacheEnv, "")
			fresh := initialCount(t, q.Run(t, opts))
			t.Logf("first=%d cached-after-import-edit=%d fresh-after-import-edit=%d", first, cached, fresh)
			if first != 1 || cached != 9 || fresh != 9 {
				t.Fatalf("resolved dependency edit: first=%d cached=%d fresh=%d, want 1/9/9", first, cached, fresh)
			}
		})
	}
}

func initialCount(t *testing.T, traces []Trace) int64 {
	t.Helper()
	if len(traces) != 1 || len(traces[0].States) == 0 {
		t.Fatalf("expected one nonempty trace, got %+v", traces)
	}
	count, ok := traces[0].States[0].Vars["count"].(*big.Int)
	if !ok || !count.IsInt64() {
		t.Fatalf("expected an integer initial count, got %v", traces[0].States[0].Vars["count"])
	}
	return count.Int64()
}
