package modelreplay

import (
	"math/big"
	"path/filepath"
	"testing"
)

func TestCacheFollowsQuintResolvedSources(t *testing.T) {
	// Not parallel: these regressions change the process-wide trace-cache setting (t.Setenv below).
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

func TestCacheKeysInheritedQuintEnvironment(t *testing.T) {
	// Not parallel: the evaluator reads this process-wide simulation setting
	// (t.Setenv of QUINT_RETRY_NONDET_SMALLER_THAN below).
	q := Quint(t)
	q.root = t.TempDir()
	write(t, filepath.Join(q.root, "main.qnt"), `module main {
  var count: int
  action init = count' = 0
  action step = {
    nondet x = Set(0, 1).oneOf()
    all { x == 1, count' = count + 1 }
  }
}
`)
	opts := RunOptions{Main: "main.qnt", Module: "main", Seed: "0x1", Traces: 1, Samples: 1, Steps: 4}
	t.Setenv(TraceCacheEnv, t.TempDir())
	t.Setenv("QUINT_RETRY_NONDET_SMALLER_THAN", "100")
	first := len(q.Run(t, opts)[0].States)
	t.Setenv("QUINT_RETRY_NONDET_SMALLER_THAN", "0")
	cached := len(q.Run(t, opts)[0].States)
	t.Setenv(TraceCacheEnv, "")
	fresh := len(q.Run(t, opts)[0].States)
	t.Logf("retry100=%d states cached-retry0=%d states fresh-retry0=%d states", first, cached, fresh)
	if first != 5 || cached != 2 || fresh != 2 {
		t.Fatalf("retry environment: first/cached/fresh=%d/%d/%d, want 5/2/2", first, cached, fresh)
	}
}
