package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"

	"github.com/sjawhar/legion/tools/bazelci/execlog"
)

func runTestKeys(t *testing.T, args ...string) result {
	t.Helper()
	var out bytes.Buffer
	status := execute(context.Background(), append([]string{"test-keys"}, args...), &out, &out)
	t.Logf("bazel-cache test-keys %s\n%s", strings.Join(args, " "), out.String())
	return result{status: status, out: out.String()}
}

// testKeysOf runs test-keys on dir and decodes its document.
func testKeysOf(t *testing.T, dir string) map[string]testKeysTarget {
	t.Helper()
	var out, errs bytes.Buffer
	if status := execute(context.Background(), []string{"test-keys", dir}, &out, &errs); status != 0 {
		t.Fatalf("bazel-cache test-keys %s exited %d:\n%s", dir, status, errs.String())
	}
	var doc testKeysReport
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatalf("the output is no JSON document: %v\n%s", err, out.String())
	}
	labels := make([]string, 0, len(doc.Targets))
	byLabel := map[string]testKeysTarget{}
	for _, target := range doc.Targets {
		labels = append(labels, target.Label)
		byLabel[target.Label] = target
	}
	if !slices.IsSorted(labels) || len(byLabel) != len(labels) {
		t.Errorf("the targets are not sorted and distinct by label: %q", labels)
	}
	return byLabel
}

// The keys are the golden keys execlog's TestInputKeyGolden holds for these captures.
const (
	passKey    = "4c61ed773506cf981b7a22d2be97be76dafed1bd13c0e6fc747cc80df79f31ba"
	reportsKey = "5fafcbf5ab744863e60e6e0eb193f5d444aff5b1c4e37097ab5eed90a136d6ee"
	extKey     = "97fc085f5ccf1ea66921bcbb9bf3b197cbc46607c8b4b7a30c111f037fd183a7"
	shard0Key  = "ccdd1dbb0870713e0e251f21931bfc46b6ec03aa3d6954a2619ac720c7447985"
	shard1Key  = "f89960390a0d730506e1a2012a6c083483b01b1f131c7ee71ac0eb0ed8c23bed"
	flakyKey   = "6b1078504f71446c82182b64936a87aa4194d1c685dcd528c4d0858c97d35d19"
)

func TestTestKeysGivesEachLoggedTestSpawnsKeys(t *testing.T) {
	for _, row := range []struct {
		shape string
		want  map[string]testKeysTarget
	}{
		{"sharded", map[string]testKeysTarget{
			"//:sharded_test": {Label: "//:sharded_test", Keys: []string{shard0Key, shard1Key}, Logged: true},
		}},
		// The two attempts of the flaky test run one action: one key.
		{"flaky", map[string]testKeysTarget{
			"//:flaky_test": {Label: "//:flaky_test", Keys: []string{flakyKey}, Logged: true},
		}},
		// A remote cache hit (cachedRemotely) has its spawn in the log, so its key.
		{"remote-hit", map[string]testKeysTarget{
			"//:pass_test":      {Label: "//:pass_test", Keys: []string{passKey}, Logged: true},
			"//:reports_test":   {Label: "//:reports_test", Keys: []string{reportsKey}, Logged: true},
			"@@ext+//:ext_test": {Label: "@@ext+//:ext_test", Keys: []string{extKey}, Logged: true},
		}},
		// Bazel's persistent action cache served each test (cachedLocally): no spawn, no key.
		{"action-cache-hit", map[string]testKeysTarget{
			"//:pass_test":      {Label: "//:pass_test", Keys: []string{}, Logged: false},
			"//:reports_test":   {Label: "//:reports_test", Keys: []string{}, Logged: false},
			"@@ext+//:ext_test": {Label: "@@ext+//:ext_test", Keys: []string{}, Logged: false},
		}},
	} {
		t.Run(row.shape, func(t *testing.T) {
			got := testKeysOf(t, testdata("bazel", row.shape))
			if len(got) != len(row.want) {
				t.Errorf("targets %v, want %v", got, row.want)
			}
			for label, want := range row.want {
				g, ok := got[label]
				if !ok {
					t.Errorf("no entry of %s", label)
					continue
				}
				if g.Logged != want.Logged || !slices.Equal(g.Keys, want.Keys) || g.Keys == nil {
					t.Errorf("%s: %+v, want %+v", label, g, want)
				}
			}
		})
	}
}

// A run where one result of a target has its spawn and another does not is not logged whole:
// the flaky test's second attempt, its spawn removed, reads as a local cache hit's result.
func TestTestKeysNeedsASpawnForEachResult(t *testing.T) {
	dir := t.TempDir()
	nativePair(t, dir, testdata("bazel", "flaky", "bep.json"), testdata("bazel", "flaky", "execution-log.binpb.zst"))
	seen := 0
	editRanEntries(t, dir, func(entry []byte) bool {
		text := string(entry)
		if !strings.Contains(text, "//:flaky_test") || !strings.Contains(text, execlog.TestRunnerMnemonic) || strings.Contains(text, "generate-xml.sh") {
			return true
		}
		seen++
		return seen != 2
	})
	got := testKeysOf(t, dir)["//:flaky_test"]
	if got.Logged || !slices.Equal(got.Keys, []string{flakyKey}) {
		t.Errorf("//:flaky_test with one attempt's spawn: %+v, want its key and logged false", got)
	}
}

// A compact log cut inside an entry fails the command, naming the cut: the spawns after it are
// unknown, and a partial set must not read as whole.
func TestTestKeysRefusesACutLog(t *testing.T) {
	dir := t.TempDir()
	nativePair(t, dir, testdata("bazel", "sharded", "bep.json"), testdata("bazel", "sharded", "execution-log.binpb.zst"))
	path := filepath.Join(dir, "execution-log.binpb.zst")
	raw := decompressed(t, path)
	// Cut inside the last test spawn's own entry (not its test.xml generation), so one shard's key
	// is lost after the cut.
	last := -1
	for off := 0; off < len(raw); {
		size, n := binary.Uvarint(raw[off:])
		if n <= 0 {
			t.Fatalf("no entry length at %d", off)
		}
		entry := string(raw[off+n : off+n+int(size)])
		if strings.Contains(entry, execlog.TestRunnerMnemonic) && strings.Contains(entry, "//:sharded_test") && !strings.Contains(entry, "generate-xml.sh") {
			last = off + n + int(size)/2
		}
		off += n + int(size)
	}
	if last < 0 {
		t.Fatal("the sharded log holds no TestRunner spawn")
	}
	compress(t, path, raw[:last])
	r := runTestKeys(t, dir)
	r.require(t, 1, dir, "the log is cut")
	if strings.Contains(r.out, `"targets"`) {
		t.Errorf("test-keys printed keys of a cut log:\n%s", r.out)
	}
}

func TestTestKeysRefusesAKeyItCannotCompute(t *testing.T) {
	dir := t.TempDir()
	nativePair(t, dir, testdata("bazel", "sharded", "bep.json"), testdata("bazel", "sharded", "execution-log.binpb.zst"))
	editRanSpawns(t, dir, func(fields [][]byte) [][]byte {
		return append(fields, ranBytesField(30, []byte("new field")))
	})
	r := runTestKeys(t, dir)
	r.require(t, 1, "//:sharded_test", "Spawn field 30")
	if strings.Contains(r.out, `"targets"`) {
		t.Errorf("test-keys printed keys it could not compute:\n%s", r.out)
	}
}

func TestTestKeysUsage(t *testing.T) {
	runTestKeys(t).require(t, 2)
	runTestKeys(t, "a", "b").require(t, 2)
	runTestKeys(t, t.TempDir()).require(t, 1, "bep.json")
}

func decompressed(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	raw, err := dec.DecodeAll(data, nil)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func compress(t *testing.T, path string, raw []byte) {
	t.Helper()
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	if err := os.WriteFile(path, enc.EncodeAll(raw, nil), 0o644); err != nil {
		t.Fatal(err)
	}
}

// editRanEntries keeps each whole entry of dir's compact log for which keep is true.
func editRanEntries(t *testing.T, dir string, keep func(entry []byte) bool) {
	t.Helper()
	path := filepath.Join(dir, "execution-log.binpb.zst")
	raw := decompressed(t, path)
	var out []byte
	for off := 0; off < len(raw); {
		size, n := binary.Uvarint(raw[off:])
		if n <= 0 {
			t.Fatalf("no entry length at %d", off)
		}
		end := off + n + int(size)
		if keep(raw[off+n : end]) {
			out = append(out, raw[off:end]...)
		}
		off = end
	}
	compress(t, path, out)
}
