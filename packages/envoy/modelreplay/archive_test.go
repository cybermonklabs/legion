package modelreplay

import (
	"archive/tar"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const (
	testMain     = "tests/models/counter/counter.qnt"
	testImported = "tests/models/counter/base.qnt"
	testTrace    = `{"#meta":{"timestamp":0},"vars":["n"],"states":[{"#meta":{"index":0},"mbt::actionTaken":"init","mbt::nondetPicks":{},"n":{"#bigint":"%d"}}]}`
)

type member struct{ name, content string }

type fatalRecorder struct {
	testing.TB
	mu    sync.Mutex
	fatal string
}

func (r *fatalRecorder) Helper() {}

func (r *fatalRecorder) Logf(string, ...any) {}

func (r *fatalRecorder) Fatalf(format string, args ...any) {
	r.mu.Lock()
	r.fatal = fmt.Sprintf(format, args...)
	r.mu.Unlock()
	panic(r)
}

func archivedOrFatal(t *testing.T, q QuintRunner, names string, opts RunOptions) (traces []Trace, fatal string) {
	t.Helper()
	r := &fatalRecorder{TB: t}
	func() {
		defer func() {
			if v := recover(); v != nil && v != r {
				panic(v)
			}
		}()
		traces = q.archived(r, names, opts)
	}()
	return traces, r.fatal
}

func writeArchive(t *testing.T, path string, members ...member) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := tar.NewWriter(f)
	for _, m := range members {
		if err := w.WriteHeader(&tar.Header{Name: m.name, Mode: 0o644, Size: int64(len(m.content)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(m.content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func writeModel(t *testing.T, root, rel, content string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestArchivedTracesAreReadOnlyForTheExactRunAndModel(t *testing.T) {
	srcdir := t.TempDir()
	root := t.TempDir()
	t.Setenv("TEST_SRCDIR", srcdir)
	writeModel(t, root, testMain, "module counter { import base.* from \"./base\" }\n")
	writeModel(t, root, testImported, "module base { var n: int }\n")
	q := QuintRunner{root: root, version: "0.35.0", evaluator: "0.8.0"}
	opts := RunOptions{Main: testMain, Module: "counter", Seed: "0x1", Traces: 2, Samples: 3, Steps: 4}
	options := archiveOptions(opts, q.version, q.evaluator)
	if want := testMain + " --main=counter --n-traces=2 --max-samples=3 --max-steps=4 --seed=0x1 --mbt --n-threads=1 --backend=rust --verbosity=1\nquint 0.35.0\nquint-evaluator 0.8.0\n"; options != want {
		t.Fatalf("archive options %q, want %q", options, want)
	}
	current := func(extra ...member) []member {
		return append([]member{
			{"options.txt", options},
			{testImported, "module base { var n: int }\n"},
			{testMain, "module counter { import base.* from \"./base\" }\n"},
			{"trace_0.itf.json", fmt.Sprintf(testTrace, 0)},
			{"trace_1.itf.json", fmt.Sprintf(testTrace, 1)},
		}, extra...)
	}
	put := func(name string, members ...member) string {
		rel := "_main/pkg/model-traces/" + name + ".tar"
		writeArchive(t, filepath.Join(srcdir, rel), members...)
		return rel
	}
	good := put("good", current()...)
	duplicate := put("duplicate", current()...)
	otherSeed := put("other-seed", append([]member{{"options.txt", strings.Replace(options, "--seed=0x1", "--seed=0x2", 1)}}, current()[1:]...)...)
	plantedModel := current()
	plantedModel[2].content = "module counter { import base.* from \"./base\" val planted = 1 }\n"
	planted := put("planted", plantedModel...)
	plantedImport := current()
	plantedImport[1].content = "module base { var n: int var m: int }\n"
	importPlanted := put("import-planted", plantedImport...)
	noMain := put("no-main", append(current()[:2:2], current()[3:]...)...)
	afterTraces := put("after-traces", current(member{"tests/models/counter/late.qnt", "x"})...)
	otherPins := put("other-pins", append([]member{{"options.txt", strings.Replace(options, "quint 0.35.0", "quint 0.36.0", 1)}}, current()[1:]...)...)
	stale := put("stale", append([]member{{"options.txt", strings.Replace(options, "--n-traces=2", "--n-traces=1", 1)}}, current()[1:]...)...)

	t.Run("the matching archive gives its traces in order", func(t *testing.T) {
		traces, fatal := archivedOrFatal(t, q, strings.Join([]string{otherSeed, planted, good}, " "), opts)
		if fatal != "" || len(traces) != 2 || traces[0].Name != "trace_0.itf.json" || traces[1].Name != "trace_1.itf.json" {
			t.Fatalf("traces=%d fatal=%q", len(traces), fatal)
		}
		if n := traces[1].States[0].Vars["n"]; fmt.Sprint(n) != "1" {
			t.Fatalf("second trace holds n=%v, want 1", n)
		}
	})
	for _, c := range []struct {
		name, names, want string
	}{
		{"another seed", otherSeed, "names no archive of"},
		{"other pins", otherPins, "names no archive of"},
		{"another trace count", stale, "names no archive of"},
		{"options without the final newline", put("no-newline", append([]member{{"options.txt", strings.TrimSuffix(options, "\n")}}, current()[1:]...)...), "names no archive of"},
		{"two archives of the same run and model", good + " " + duplicate, "names 2 archives"},
		{"a changed main model", planted, "none holds the current model files"},
		{"a changed imported model", importPlanted, "none holds the current model files"},
		{"an archive without the main model", noMain, "holds no " + testMain},
		{"a model file after the traces", afterTraces, "after its traces"},
		{"an empty variable", " ", "names no archive"},
		{"an absolute path", filepath.Join(srcdir, good), "want a runfiles path"},
		{"a path outside model-traces", "_main/pkg/good.tar", "want a runfiles path"},
		{"a path that climbs", "_main/pkg/model-traces/../model-traces/good.tar", "want a runfiles path"},
		{"a missing archive", "_main/pkg/model-traces/missing.tar", "no such file"},
	} {
		t.Run(c.name+" fails the test", func(t *testing.T) {
			if traces, fatal := archivedOrFatal(t, q, c.names, opts); traces != nil || !strings.Contains(fatal, c.want) {
				t.Fatalf("traces=%d fatal=%q, want a failure containing %q", len(traces), fatal, c.want)
			}
		})
	}
	t.Run("a patched copy reads the archive of the patched model", func(t *testing.T) {
		copied := t.TempDir()
		writeModel(t, copied, testMain, plantedModel[2].content)
		writeModel(t, copied, testImported, plantedModel[1].content)
		traces, fatal := archivedOrFatal(t, q.WithModelRoot(copied), strings.Join([]string{good, planted}, " "), opts)
		if fatal != "" || len(traces) != 2 {
			t.Fatalf("traces=%d fatal=%q", len(traces), fatal)
		}
	})
	t.Run("TEST_SRCDIR must be absolute", func(t *testing.T) {
		t.Setenv("TEST_SRCDIR", "relative")
		if _, fatal := archivedOrFatal(t, q, good, opts); !strings.Contains(fatal, "not an absolute path") {
			t.Fatalf("fatal=%q", fatal)
		}
	})
}
