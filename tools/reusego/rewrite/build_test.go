package main

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const runPath = "example.com/legion/run"

// rawLine is one line of the file a recorded run writes.
type rawLine struct {
	Kind    string   `json:"kind"`
	Base    uint64   `json:"base"`
	Path    string   `json:"path"`
	Skipped int      `json:"skipped"`
	Decls   []string `json:"decls"`
	Parts   []string `json:"parts"`
	Result  string   `json:"result"`
	IDs     string   `json:"ids"`
}

func copyInto(t *testing.T, dir, from string) {
	t.Helper()
	entries, err := os.ReadDir(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(from, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, entry.Name()), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// fixtureModule is a module that holds the rewritten fixture and the hooks it calls, which are the
// sources of rechook and rectest as they stand.
func fixtureModule(t *testing.T) string {
	t.Helper()
	module := t.TempDir()
	hooks := filepath.Join(module, "hooks", "reusego", "rechook")
	copyInto(t, hooks, filepath.Join("..", "rechook"))
	copyInto(t, filepath.Join(hooks, "rectest"), filepath.Join("..", "rechook", "rectest"))
	write(t, filepath.Join(module, "hooks"), "go.mod", "module github.com/sjawhar/legion/tools\n\ngo 1.27\n")
	write(t, module, "go.mod", "module example.com/legion\n\ngo 1.27\n\nrequire github.com/sjawhar/legion/tools v0.0.0\n\nreplace github.com/sjawhar/legion/tools => ./hooks\n")

	out := filepath.Join(module, "run")
	library := Options{ImportPath: runPath, Var: "lib", Out: out, Files: []string{
		filepath.Join("testdata", "run", "run.go"),
		filepath.Join("testdata", "run", "worker.go"),
	}}
	test := Options{ImportPath: runPath, Var: "test", Out: out, External: true, Files: []string{
		filepath.Join("testdata", "run", "run_test.go"),
		filepath.Join("testdata", "run", "run_x_test.go"),
		filepath.Join("testdata", "run", "worker_test.go"),
	}}
	for _, o := range []Options{library, test} {
		if err := Rewrite(o); err != nil {
			t.Fatalf("Rewrite -var %s: %v", o.Var, err)
		}
	}
	return module
}

func decodeIDs(t *testing.T, encoded string) []uint64 {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	var ids []uint64
	at := uint64(0)
	for len(data) > 0 {
		delta, read := binary.Uvarint(data)
		if read <= 0 {
			t.Fatalf("%q does not decode", encoded)
		}
		data = data[read:]
		if len(ids) == 0 {
			at = delta
		} else {
			at += delta
		}
		ids = append(ids, at)
	}
	return ids
}

// recorded reads the raw files of one run: what each test executed, what each test's result was,
// what ran under no test, and how many declarations of each package carry no mark.
func recorded(t *testing.T, dir string) (map[string][]string, map[string]string, []string, map[string]int) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("the run wrote no raw file: %v", err)
	}
	names := map[uint64]string{}
	tests, results, holes := map[string][]string{}, map[string]string{}, map[string]int{}
	var unattributed []string
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			var raw rawLine
			if err := json.Unmarshal([]byte(line), &raw); err != nil {
				t.Fatalf("%s: %v", line, err)
			}
			switch raw.Kind {
			case "pkg":
				holes[raw.Path] += raw.Skipped
				for i, id := range raw.Decls {
					names[raw.Base+uint64(i)] = id
				}
			case "test", "unattributed":
				var ids []string
				for _, index := range decodeIDs(t, raw.IDs) {
					id, ok := names[index]
					if !ok {
						t.Fatalf("index %d is in no package's table", index)
					}
					ids = append(ids, id)
				}
				slices.Sort(ids)
				if raw.Kind == "unattributed" {
					unattributed = append(unattributed, ids...)
					continue
				}
				name := strings.Join(raw.Parts, "/")
				tests[name] = append(tests[name], ids...)
				results[name] = raw.Result
			}
		}
	}
	for name := range tests {
		slices.Sort(tests[name])
	}
	slices.Sort(unattributed)
	return tests, results, slices.Compact(unattributed), holes
}

func TestTheRewrittenFixtureBuildsRunsAndRecordsWhatItExecuted(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("no go on PATH (rewrite's build test names the go tool, which with-tools.sh puts on PATH): %v", err)
	}
	module := fixtureModule(t)
	raw := filepath.Join(t.TempDir(), "raw")
	cmd := exec.CommandContext(t.Context(), goBin, "test", "-count=1", "./run")
	cmd.Dir = module
	cmd.Env = append(os.Environ(),
		"GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off", "GOWORK=off", "GOFLAGS=-mod=mod",
		"LEGION_RECORD_RAW="+raw)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the rewritten fixture does not build or does not pass: %v\n%s", err, out)
	}

	tests, results, unattributed, holes := recorded(t, raw)
	want := map[string][]string{
		"TestValue":      {runPath + ".(Counter).Value", runPath + ".New", runPath + ".TestValue"},
		"TestTable":      {runPath + ".(Counter).Add", runPath + ".(Counter).Value", runPath + ".New", runPath + ".TestTable"},
		"TestTable/one":  {runPath + ".(Counter).Add", runPath + ".(Counter).Value", runPath + ".New", runPath + ".TestTable"},
		"TestTable/two":  {runPath + ".(Counter).Add", runPath + ".(Counter).Value", runPath + ".New", runPath + ".TestTable"},
		"TestRefused":    {runPath + ".TestRefused"},
		"TestMapped":     {runPath + ".Map", runPath + "_test.TestMapped", runPath + "_test.each"},
		"TestMapped/one": {runPath + ".Map", runPath + "_test.TestMapped", runPath + "_test.each"},
		"TestOrder":      {runPath + ".Order", runPath + ".Started", runPath + "_test.TestOrder"},
		"TestStartsWorkers": {
			runPath + ".(Looper).Do", runPath + ".(Looper).call", runPath + ".(Looper).loop", runPath + ".(Looper).unlabelled",
			runPath + ".Finished", runPath + ".StartCaller", runPath + ".StartLooper", runPath + ".StartUnlabelled",
			runPath + ".TestStartsWorkers", runPath + ".called", runPath + ".finished",
		},
		"TestSharesWorkers": {runPath + ".(Looper).Do", runPath + ".TestSharesWorkers"},
	}
	for name, ids := range want {
		if got := tests[name]; !slices.Equal(got, ids) {
			t.Errorf("%s recorded\n%v\nand not\n%v", name, got, ids)
		}
		if results[name] != "pass" {
			t.Errorf("%s is recorded as %q", name, results[name])
		}
	}
	for name := range tests {
		if _, known := want[name]; !known {
			t.Errorf("%s has a record, and the fixture holds no such test", name)
		}
	}
	for _, id := range []string{runPath + ".init#run.go#0", runPath + ".New", runPath + ".(Counter).Value"} {
		if !slices.Contains(unattributed, id) {
			t.Errorf("%s ran before any test and is not in %v", id, unattributed)
		}
	}
	// The workers of TestStartsWorkers serve TestSharesWorkers after their own test has ended. What
	// they are still running then, and what they enter later, count for every test; what the first
	// test's goroutines had left does not.
	for id, counts := range map[string]bool{
		runPath + ".(Looper).loop":       true,
		runPath + ".(Looper).unlabelled": true,
		runPath + ".(Looper).call":       true,
		runPath + ".called":              true,
		runPath + ".finished":            false,
		runPath + ".Finished":            false,
		runPath + ".StartLooper":         false,
	} {
		if slices.Contains(unattributed, id) != counts {
			t.Errorf("%s counts for every test: %t, want %t", id, !counts, counts)
		}
	}
	// Tight carries //go:nosplit, so the rewriter leaves it without a mark, and TestRefused runs it:
	// no record of the run names it, and only the package's count says that a record can name less
	// than its test ran.
	for _, id := range []string{runPath + ".Tight", runPath + "._#run.go#0"} {
		if slices.Contains(unattributed, id) {
			t.Errorf("%s carries no mark and is recorded", id)
		}
		for name, ids := range tests {
			if slices.Contains(ids, id) {
				t.Errorf("%s carries no mark and is in the record of %s", id, name)
			}
		}
	}
	if holes[runPath] != 1 {
		t.Errorf("the line of %s reports %d declarations with no mark, and Tight is the one", runPath, holes[runPath])
	}
	if holes[runPath+"_test"] != 0 {
		t.Errorf("the line of %s_test reports %d declarations with no mark, and it has none", runPath, holes[runPath+"_test"])
	}
}
