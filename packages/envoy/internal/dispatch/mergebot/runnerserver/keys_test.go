package runnerserver

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
)

// Keys of 64 hex digits, as bazel-cache test-keys prints a spawn's input key.
var (
	keyA = strings.Repeat("a", 64)
	keyB = strings.Repeat("b", 64)
	keyC = strings.Repeat("c", 64)
	keyD = strings.Repeat("d", 64)
	keyE = strings.Repeat("e", 64)
)

// testKeysOf parses test-keys' output, or fails the test.
func testKeysOf(t *testing.T, stdout string) map[string]testKeys {
	t.Helper()
	keys, err := readTestKeys([]byte(stdout))
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

// storePath is a key store's path beside a client's output base in a directory of the test's.
func storePath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "staging.keys.json")
}

// openKeys opens the key store at path, or fails the test.
func openKeys(t *testing.T, path string) *keyStore {
	t.Helper()
	s, err := openKeyStore(path)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// results is a result of each label on x86_64 with status.
func results(status string, labels ...string) []runner.TargetResult {
	var out []runner.TargetResult
	for _, label := range labels {
		out = append(out, runner.TargetResult{Label: label, Arch: "x86_64", Status: status})
	}
	return out
}

// keyOf is the key and key run of label among targets.
func keyOf(t *testing.T, targets []runner.TargetResult, label string) (string, string) {
	t.Helper()
	i := slices.IndexFunc(targets, func(r runner.TargetResult) bool { return r.Label == label })
	if i < 0 {
		t.Fatalf("no result of %s among %+v", label, targets)
	}
	return targets[i].Key, targets[i].KeyRun
}

// test-keys prints one JSON object, its labels as the build events name them; the runner keys them
// by their canonical form.
func TestReadingTestKeys(t *testing.T) {
	t.Parallel()
	keys := testKeysOf(t, `{"targets":[{"label":"@@//b:b_test","keys":["`+keyB+`"],"logged":true},{"label":"//c:c_test","keys":[],"logged":false}]}`+"\n")
	if len(keys) != 2 || !slices.Equal(keys["//b:b_test"].Keys, []string{keyB}) || !keys["//b:b_test"].Logged || keys["//c:c_test"].Logged {
		t.Fatalf("readTestKeys = %+v, want //b:b_test logged with its key and //c:c_test not logged", keys)
	}
	for _, stdout := range []string{"", "{", `{"targets":{}}`, `{"keys":[]}`} {
		if keys, err := readTestKeys([]byte(stdout)); err == nil {
			t.Errorf("readTestKeys(%q) = %+v, want an error", stdout, keys)
		}
	}
}

// Two runs in a row on one client: the second serves //c:c_test from the client's own action cache,
// so its log holds no spawn of it, and its key and key run are the first run's; //b:b_test ran
// again, so its key is the second run's own.
func TestACachedTestTakesTheKeyOfTheRunThatLoggedIt(t *testing.T) {
	t.Parallel()
	path := storePath(t)
	first := openKeys(t, path).apply("first", results("PASSED", "//b:b_test", "//c:c_test"), testKeysOf(t,
		`{"targets":[{"label":"//b:b_test","keys":["`+keyB+`"],"logged":true},{"label":"//c:c_test","keys":["`+keyC+`"],"logged":true}]}`))
	if key, run := keyOf(t, first, "//c:c_test"); key != keyC || run != "" {
		t.Fatalf("the first run's //c:c_test has key %q of run %q, want its own key with no key run", key, run)
	}
	second := openKeys(t, path).apply("second", results("PASSED", "//b:b_test", "//c:c_test"), testKeysOf(t,
		`{"targets":[{"label":"//b:b_test","keys":["`+keyD+`"],"logged":true},{"label":"//c:c_test","keys":[],"logged":false}]}`))
	if key, run := keyOf(t, second, "//c:c_test"); key != keyC || run != "first" {
		t.Fatalf("the second run's cached //c:c_test has key %q of run %q, want %q of run first", key, run, keyC)
	}
	if key, run := keyOf(t, second, "//b:b_test"); key != keyD || run != "" {
		t.Fatalf("the second run's //b:b_test has key %q of run %q, want its own %q with no key run", key, run, keyD)
	}
}

// A cached test whose label the store holds no key of has no key, never another label's.
func TestALabelTheStoreLacksHasNoKey(t *testing.T) {
	t.Parallel()
	s := openKeys(t, storePath(t))
	s.apply("first", results("PASSED", "//c:c_test"), testKeysOf(t, `{"targets":[{"label":"//c:c_test","keys":["`+keyC+`"],"logged":true}]}`))
	got := s.apply("second", results("PASSED", "//c:c_test", "//d:d_test"), testKeysOf(t,
		`{"targets":[{"label":"//c:c_test","keys":[],"logged":false},{"label":"//d:d_test","keys":[],"logged":false}]}`))
	if key, run := keyOf(t, got, "//d:d_test"); key != "" || run != "" {
		t.Fatalf("//d:d_test, which no run logged, has key %q of run %q, want none", key, run)
	}
	if key, run := keyOf(t, got, "//c:c_test"); key != keyC || run != "first" {
		t.Fatalf("//c:c_test has key %q of run %q, want %q of run first", key, run, keyC)
	}
}

// A sharded test's spawns have keys of their own: its key is their distinct keys, sorted and joined
// by one space, and a later cached result of it takes the same.
func TestAShardedTestsKeysAreJoined(t *testing.T) {
	t.Parallel()
	s := openKeys(t, storePath(t))
	first := s.apply("first", results("PASSED", "//s:s_test"), map[string]testKeys{"//s:s_test": {Keys: []string{keyB, keyA, keyB}, Logged: true}})
	want := keyA + " " + keyB
	if key, _ := keyOf(t, first, "//s:s_test"); key != want {
		t.Fatalf("the sharded test's key is %q, want %q", key, want)
	}
	second := s.apply("second", results("PASSED", "//s:s_test"), map[string]testKeys{"//s:s_test": {}})
	if key, run := keyOf(t, second, "//s:s_test"); key != want || run != "first" {
		t.Fatalf("the cached sharded test has key %q of run %q, want %q of run first", key, run, want)
	}
}

// A failed test's result is not one the client's cache serves again, so its logged key is its own
// result's alone: a later cached result of the label takes the key of the run it passed in.
func TestAFailedTestsKeyIsNoCachedResultsKey(t *testing.T) {
	t.Parallel()
	s := openKeys(t, storePath(t))
	s.apply("first", results("PASSED", "//c:c_test"), testKeysOf(t, `{"targets":[{"label":"//c:c_test","keys":["`+keyC+`"],"logged":true}]}`))
	failed := s.apply("second", results("FAILED", "//c:c_test"), testKeysOf(t, `{"targets":[{"label":"//c:c_test","keys":["`+keyD+`"],"logged":true}]}`))
	if key, run := keyOf(t, failed, "//c:c_test"); key != keyD || run != "" {
		t.Fatalf("the failed //c:c_test has key %q of run %q, want its own %q", key, run, keyD)
	}
	cached := s.apply("third", results("PASSED", "//c:c_test"), testKeysOf(t, `{"targets":[{"label":"//c:c_test","keys":[],"logged":false}]}`))
	if key, run := keyOf(t, cached, "//c:c_test"); key != keyC || run != "first" {
		t.Fatalf("the cached //c:c_test has key %q of run %q, want %q of run first", key, run, keyC)
	}
}

// Where test-keys failed, no target of the run has a key, even one it held, and the store forgets
// each of their labels, on its volume too: the run may have left new results of them in the
// client's cache, so a later cached result of them has no key rather than an older one. A label
// the run did not test keeps its key.
func TestAFailedTestKeysForgetsTheRunsTargets(t *testing.T) {
	t.Parallel()
	path := storePath(t)
	s := openKeys(t, path)
	s.apply("first", results("PASSED", "//c:c_test", "//e:e_test"), testKeysOf(t,
		`{"targets":[{"label":"//c:c_test","keys":["`+keyC+`"],"logged":true},{"label":"//e:e_test","keys":["`+keyE+`"],"logged":true}]}`))
	held := results("PASSED", "//c:c_test")
	held[0].Key = keyD
	if key, run := keyOf(t, s.apply("failed", held, nil), "//c:c_test"); key != "" || run != "" {
		t.Fatalf("with no test keys, //c:c_test has key %q of run %q, want none", key, run)
	}
	for name, store := range map[string]*keyStore{"the runner's": s, "the volume's": openKeys(t, path)} {
		cached := store.apply("third", results("PASSED", "//c:c_test", "//e:e_test"), testKeysOf(t,
			`{"targets":[{"label":"//c:c_test","keys":[],"logged":false},{"label":"//e:e_test","keys":[],"logged":false}]}`))
		if key, run := keyOf(t, cached, "//c:c_test"); key != "" || run != "" {
			t.Errorf("after the failed run, %s store gives cached //c:c_test key %q of run %q, want none", name, key, run)
		}
		if key, run := keyOf(t, cached, "//e:e_test"); key != keyE || run != "first" {
			t.Errorf("after the failed run, %s store gives cached //e:e_test key %q of run %q, want %q of run first", name, key, run, keyE)
		}
	}
}

// The store is the server's own file, written whole: no other user reads it and no partial file
// stays; a file that holds no store does not open.
func TestTheKeyStoreIsTheServersFile(t *testing.T) {
	t.Parallel()
	path := storePath(t)
	openKeys(t, path).apply("first", results("PASSED", "//c:c_test"), testKeysOf(t, `{"targets":[{"label":"//c:c_test","keys":["`+keyC+`"],"logged":true}]}`))
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != filepath.Base(path) {
		t.Fatalf("the store's directory holds %v, want %s alone", entries, filepath.Base(path))
	}
	if info, err := entries[0].Info(); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the store's file has mode %v (%v), want 0600", info.Mode().Perm(), err)
	}
	for _, data := range []string{"{", "null", "[]"} {
		broken := storePath(t)
		if err := os.WriteFile(broken, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		if s, err := openKeyStore(broken); err == nil {
			t.Errorf("a store file that holds %q opened: %+v", data, s)
		}
	}
}
