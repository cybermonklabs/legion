package runner

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// producerRun is the run every row of testdata/producer-rows names (its README).
const producerRun = 424242

// The rows the result reader itself wrote over captured Bazel runs give each target the keys of its
// test actions: both shards' keys of a sharded test, one key for the two attempts of a flaky test,
// none for a result the client's local action cache served, and the logged key of a remote hit.
func TestTheProducersRowsGiveEachTargetItsKeys(t *testing.T) {
	for leg, want := range map[string]map[string]string{
		"1": {"//:sharded_test": "ccdd1dbb0870713e0e251f21931bfc46b6ec03aa3d6954a2619ac720c7447985 f89960390a0d730506e1a2012a6c083483b01b1f131c7ee71ac0eb0ed8c23bed"},
		"2": {"//:flaky_test": "6b1078504f71446c82182b64936a87aa4194d1c685dcd528c4d0858c97d35d19"},
		"3": {"ext+//:ext_test": "", "//:reports_test": "", "//:pass_test": ""},
		"4": {
			"//:pass_test":    "4c61ed773506cf981b7a22d2be97be76dafed1bd13c0e6fc747cc80df79f31ba",
			"//:reports_test": "5fafcbf5ab744863e60e6e0eb193f5d444aff5b1c4e37097ab5eed90a136d6ee",
			"ext+//:ext_test": "97fc085f5ccf1ea66921bcbb9bf3b197cbc46607c8b4b7a30c111f037fd183a7",
		},
		"5": {"//:fail_test": "869d302189cca94bcc86fdff996cda67892c41be43472481f93599d1946f008c"},
	} {
		t.Run(leg, func(t *testing.T) {
			got, err := readRowKeys(filepath.Join("testdata", "producer-rows", "ci-rows-test-x86_64-"+leg, "rows.jsonl"), producerRun)
			if err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(got, want) {
				t.Fatalf("keys %v, want %v", got, want)
			}
		})
	}
}

// A leg's rows give a target the keys of its ordinary run alone, and a row of another run is
// refused, never read as this run's.
func TestRowKeysReadTheOrdinaryRunOfTheirOwnRun(t *testing.T) {
	const ordinary, fresh = "1111111111111111111111111111111111111111111111111111111111111111", "2222222222222222222222222222222222222222222222222222222222222222"
	row := func(run, invocation, key string) string {
		return `{"run":{"id":` + run + `},"invocation":{"run":"` + invocation + `"},"result":{"label":"//:a_test"},"input_key":"` + key + `"}` + "\n"
	}
	path := filepath.Join(t.TempDir(), "rows.jsonl")
	if err := os.WriteFile(path, []byte(row("7", "ordinary", ordinary)+row("7", "fresh", fresh)), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := readRowKeys(path, 7); err != nil || !maps.Equal(got, map[string]string{"//:a_test": ordinary}) {
		t.Fatalf("keys %v (%v), want the ordinary run's key alone", got, err)
	}
	if _, err := readRowKeys(path, 8); err == nil || !strings.Contains(err.Error(), "a row of run 7, not of run 8") {
		t.Fatalf("rows of run 7 read as run 8's: %v", err)
	}
}

// copyRun copies a captured run into a directory of the test's own, for a control that changes
// its files. It reads each file through its link, since under Bazel the runfiles tree links each
// one, and os.CopyFS refuses a link.
func copyRun(t *testing.T, run string) string {
	t.Helper()
	src, dir := filepath.Join("testdata", "native", run), filepath.Join(t.TempDir(), run)
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dir, rel), 0o755)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dir, rel), b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// A GitHub leg that kept no result rows leaves each of its targets with no key, so the comparison
// names the leg and each of its targets unknown and never agrees; no row of it is a disagreement.
func TestALegWithNoRowsLeavesTheComparisonUnknown(t *testing.T) {
	dir := copyRun(t, greenStaging)
	if err := os.RemoveAll(filepath.Join(dir, "ci-rows-test-x86_64-3")); err != nil {
		t.Fatal(err)
	}
	native, err := LoadNative(dir)
	if err != nil {
		t.Fatal(err)
	}
	labels := slices.Sorted(maps.Keys(legOf(t, &native, "test-x86_64", "3").Summaries))
	if len(labels) == 0 {
		t.Fatal("test-x86_64 (3) has no target in the capture")
	}
	c := CompareGroup(native, runnerFromNative(load(t, greenStaging)))
	want := []string{"GitHub's test-x86_64 (3) kept no result rows"}
	for _, label := range labels {
		want = append(want, "target "+label+" on x86_64: GitHub holds no input key of it")
	}
	if c.Agree || !slices.Equal(c.Unknown, want) || len(c.Disagreements()) > 0 {
		t.Fatalf("agree=%v, unknown:\n%s\nwant:\n%s\ndisagreements:\n%s", c.Agree, strings.Join(c.Unknown, "\n"), strings.Join(want, "\n"), strings.Join(c.Disagreements(), "\n"))
	}
}

// A row with no whole key leaves its target with no key on its side, so that target's row is
// unknown and the comparison never agrees: a result the client's local action cache served, whose
// row holds no key, and one whose spawns give the reader no single key, whose row holds
// `unknown`, each beside a logged one. A runner result with no key is unknown the same way.
func TestATargetWithNoKeyLeavesItsRowUnknown(t *testing.T) {
	label := firstLegLabel(t, load(t, greenStaging))
	// withRow is greenStaging with one more row of label in test-x86_64 (1)'s rows.
	withRow := func(t *testing.T, row string) NativeEvidence {
		dir := copyRun(t, greenStaging)
		rows := filepath.Join(dir, "ci-rows-test-x86_64-1", "rows.jsonl")
		b, err := os.ReadFile(rows)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(rows, append(b, row...), 0o644); err != nil {
			t.Fatal(err)
		}
		n, err := LoadNative(dir)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	const head = `{"run":{"id":50503770135},"invocation":{"run":"ordinary"},"result":{"label":"`
	for _, side := range []struct {
		name, unknown string
		native        func(t *testing.T) NativeEvidence
		runner        func(t *testing.T, r *RunnerEvidence)
	}{
		{
			name:    "a GitHub row the local action cache served",
			unknown: "GitHub holds no input key of it",
			native: func(t *testing.T) NativeEvidence {
				return withRow(t, head+label+`"},"source":"local-cache","key_reason":"the local action cache served it, and logs no spawn"}`+"\n")
			},
		},
		{
			name:    "a GitHub row whose key the reader could not tell",
			unknown: "GitHub holds no input key of it",
			native: func(t *testing.T) NativeEvidence {
				return withRow(t, head+label+`"},"source":"executed","input_key":"unknown","key_reason":"its 2 candidate spawns give different keys"}`+"\n")
			},
		},
		{
			name:    "a runner result with no key",
			unknown: "the runner holds no input key of it",
			native:  func(t *testing.T) NativeEvidence { return load(t, greenStaging) },
			runner: func(t *testing.T, r *RunnerEvidence) {
				r.Targets[targetAt(t, r.Targets, label, "x86_64")].Key = ""
			},
		},
	} {
		t.Run(side.name, func(t *testing.T) {
			runner := runnerFromNative(load(t, greenStaging))
			if side.runner != nil {
				side.runner(t, &runner)
			}
			c := CompareGroup(side.native(t), runner)
			want := []string{"target " + label + " on x86_64: " + side.unknown}
			if c.Agree || !slices.Equal(c.Unknown, want) || len(c.Disagreements()) > 0 {
				t.Fatalf("agree=%v, unknown %q, want %q; disagreements:\n%s", c.Agree, c.Unknown, want, strings.Join(c.Disagreements(), "\n"))
			}
		})
	}
}

// A side that gives one result for each shard of a target reads as one result with each shard's
// key, and with no key where one shard has none.
func TestByTargetJoinsTheKeysOfATargetsResults(t *testing.T) {
	const a, b = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	shard := func(key string) TargetResult {
		return TargetResult{Label: "//:sharded_test", Arch: "x86_64", Status: "PASSED", Key: key}
	}
	for _, row := range []struct {
		name    string
		results []TargetResult
		want    string
	}{
		{"two shards", []TargetResult{shard(b), shard(a)}, a + " " + b},
		{"two attempts of one shard", []TargetResult{shard(a), shard(a)}, a},
		{"a shard with no key", []TargetResult{shard(a), shard(""), shard(b)}, ""},
	} {
		if got := byTarget(row.results)["//:sharded_test\x00x86_64"].Key; got != row.want {
			t.Errorf("%s: key %q, want %q", row.name, got, row.want)
		}
	}
}
