package issues_test

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/eventidtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	pgparser "github.com/wasilibs/go-pgquery/parser"
)

// TestFix15304Phases (PROBE, do not merge) times, in this race binary, each part of the
// migration subtest of TestAProjectionRowCommitsOnlyWithItsNode one after another: reading and
// selecting the migrations, the parser's first use (its WebAssembly compile), the whole-file
// parses alone, the walks (each parses its file again, plus the nested PL/pgSQL and expression
// parses), the walks with the guard's visitor, and last the guard's own parallel inspection as the
// subtest runs it. Run it alone: the compile happens once per process.
func TestFix15304Phases(t *testing.T) {
	if dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"); dir != "" {
		profile, err := os.Create(filepath.Join(dir, "fix15304-phases.cpu"))
		if err != nil {
			t.Fatal(err)
		}
		if err := pprof.StartCPUProfile(profile); err != nil {
			t.Fatal(err)
		}
		defer func() { pprof.StopCPUProfile(); _ = profile.Close() }()
	}
	logf := func(format string, args ...any) { t.Logf("FIX15304-PHASE "+format, args...) }
	logf("GOMAXPROCS %d NumCPU %d", runtime.GOMAXPROCS(0), runtime.NumCPU())

	began := time.Now()
	migrations := store.Migrations()
	entries, err := fs.ReadDir(migrations, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	type file struct {
		name, sql string
	}
	var suspects []file
	var texts []string
	read := 0
	for _, entry := range entries {
		body, err := fs.ReadFile(migrations, "migrations/"+entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		read++
		if couldWriteAProjection(string(body)) {
			suspects = append(suspects, file{entry.Name(), string(body)})
			texts = append(texts, string(body))
		}
	}
	if len(suspects) == 0 {
		t.Fatal("no migration selected: the probe measures nothing")
	}
	logf("read+select %.3f s: %d files read, %d selected", time.Since(began).Seconds(), read, len(suspects))

	began = time.Now()
	if _, err := pgparser.ParseToJSON("select 1"); err != nil {
		t.Fatal(err)
	}
	logf("compile %.3f s (first parse, select 1)", time.Since(began).Seconds())

	type timing struct {
		name string
		took time.Duration
		size int
	}
	var parses, walks, inspects []timing
	var parseSum, walkSum, nestedSum, inspectSum time.Duration
	nested, depth := 0, 0
	jsonBytes := 0
	for _, f := range suspects {
		began := time.Now()
		tree, err := pgparser.ParseToJSON(f.sql)
		took := time.Since(began)
		if err != nil {
			t.Errorf("parse %s: %v", f.name, err)
		}
		jsonBytes += len(tree)
		parseSum += took
		parses = append(parses, timing{f.name, took, len(tree)})
	}
	logf("parse %.3f s serial: %d files, %d bytes of JSON", parseSum.Seconds(), len(suspects), jsonBytes)

	for _, f := range suspects {
		began := time.Now()
		err := eventidtest.Walk(f.sql, eventidtest.Visitor{
			DynamicSQL: func(eventidtest.DynamicEvent) error { return nil },
			NestedSQL: func(_ string, walk func() error) error {
				nested++
				depth++
				began := time.Now()
				defer func() {
					if depth--; depth == 0 {
						nestedSum += time.Since(began)
					}
				}()
				return walk()
			},
		})
		took := time.Since(began)
		if err != nil {
			t.Logf("walk %s: %v", f.name, err)
		}
		walkSum += took
		walks = append(walks, timing{f.name, took, len(f.sql)})
	}
	logf("walk %.3f s serial (each file parsed again inside), of which %d nested walks %.3f s (outermost only, inclusive of their parses)",
		walkSum.Seconds(), nested, nestedSum.Seconds())

	for _, f := range suspects {
		began := time.Now()
		if _, err := inspectSQLForProjectionWrites(f.sql); err != nil {
			t.Logf("inspect %s: %v", f.name, err)
		}
		took := time.Since(began)
		inspectSum += took
		inspects = append(inspects, timing{f.name, took, len(f.sql)})
	}
	logf("inspect %.3f s serial (walk plus the guard's visitor)", inspectSum.Seconds())

	began = time.Now()
	inspect := inspectEachSQL(t, texts)
	for _, f := range suspects {
		if _, err := inspect(f.sql); err != nil {
			t.Logf("parallel inspect %s: %v", f.name, err)
		}
	}
	logf("inspectEachSQL %.3f s wall (the subtest's parallel inspection)", time.Since(began).Seconds())

	for _, list := range []struct {
		what string
		of   []timing
	}{{"parse", parses}, {"walk", walks}, {"inspect", inspects}} {
		slices.SortFunc(list.of, func(a, b timing) int { return int(b.took - a.took) })
		var top []string
		for _, entry := range list.of[:min(8, len(list.of))] {
			top = append(top, fmt.Sprintf("%s %.3fs %dB", entry.name, entry.took.Seconds(), entry.size))
		}
		logf("top %s: %s", list.what, strings.Join(top, "; "))
	}
}
