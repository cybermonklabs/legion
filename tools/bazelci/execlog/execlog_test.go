package execlog_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/sjawhar/legion/tools/bazelci/execlog"
)

// The captured shapes, tools/bazelci/testdata/bazel/<shape>; README.md there has the commands.
func fixture(shape string) string {
	return filepath.Join("..", "testdata", "bazel", shape, "execution-log.binpb.zst")
}

func readFixture(t *testing.T, shape string) *execlog.Log {
	t.Helper()
	log, err := execlog.ReadFile(fixture(shape))
	if err != nil {
		t.Fatalf("read %s: %v", shape, err)
	}
	return log
}

// bepUUID is BuildStarted.uuid of the shape's build-event stream.
func bepUUID(t *testing.T, shape string) string {
	t.Helper()
	f, err := os.Open(filepath.Join("..", "testdata", "bazel", shape, "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	s.Buffer(nil, 16<<20)
	for s.Scan() {
		var event struct {
			Started *struct {
				UUID string `json:"uuid"`
			} `json:"started"`
		}
		if err := json.Unmarshal(s.Bytes(), &event); err != nil {
			t.Fatal(err)
		}
		if event.Started != nil {
			return event.Started.UUID
		}
	}
	t.Fatalf("%s/bep.json has no BuildStarted", shape)
	return ""
}

func envValue(s *execlog.Spawn, name string) string {
	for _, e := range s.Env {
		if e.Name == name {
			return e.Value
		}
	}
	return ""
}

// testSpawn is what a shape's test spawn must show.
type testSpawn struct {
	label     string
	exitCode  int32
	status    string
	cacheHit  bool
	runner    string
	hasDigest bool
	shard     string // TEST_SHARD_INDEX, "" for an unsharded test
}

func TestReadEachFixture(t *testing.T) {
	t.Parallel()
	executed := func(label string) testSpawn {
		return testSpawn{label: label, runner: "linux-sandbox", hasDigest: true}
	}
	served := func(label, runner string) testSpawn {
		return testSpawn{label: label, cacheHit: true, runner: runner, hasDigest: true}
	}
	// uncached is a test spawn of a run with no cache for tests: Bazel computes no action digest.
	uncached := func(label string) testSpawn {
		return testSpawn{label: label, runner: "linux-sandbox"}
	}
	const ext = "@@ext+//:ext_test"
	rows := []struct {
		shape string
		// uuidOf is the shape whose build-event stream holds the log's invocation (the cut log's is
		// the cold run's).
		uuidOf string
		tests  []testSpawn
		// noTestSpawn are the labels the shape runs that have no test spawn in the log.
		noTestSpawn []string
		// genrule is whether the log has //:gen's Genrule spawn, and genruleHit its cache_hit.
		genrule, genruleHit bool
		cut                 bool
		// diskCacheAC says the shape kept its disk cache (disk-cache/), and each executed spawn's
		// ActionResult is at disk-cache/ac/<D> for its digest D although the run had
		// --remote_upload_local_results=false.
		diskCacheAC bool
		// spawnsOfCold says which spawns the log holds depends on the cold run's spawn order.
		spawnsOfCold bool
	}{
		{shape: "cold", tests: []testSpawn{executed("//:pass_test"), executed("//:reports_test"), executed(ext)}, genrule: true, diskCacheAC: true},
		{shape: "disk-hit", tests: []testSpawn{served("//:pass_test", "disk cache hit"), served("//:reports_test", "disk cache hit"), served(ext, "disk cache hit")}, genrule: true, genruleHit: true},
		{shape: "remote-hit", tests: []testSpawn{served("//:pass_test", "remote cache hit"), served("//:reports_test", "remote cache hit"), served(ext, "remote cache hit")}, genrule: true, genruleHit: true},
		{shape: "failure", tests: []testSpawn{{label: "//:fail_test", exitCode: 1, status: "NON_ZERO_EXIT", runner: "linux-sandbox", hasDigest: true}}},
		{shape: "timeout", tests: []testSpawn{{label: "//:timeout_test", exitCode: 142, status: "TIMEOUT", runner: "linux-sandbox", hasDigest: true}}},
		{shape: "sharded", tests: []testSpawn{
			{label: "//:sharded_test", runner: "linux-sandbox", hasDigest: true, shard: "0"},
			{label: "//:sharded_test", runner: "linux-sandbox", hasDigest: true, shard: "1"},
		}},
		{shape: "flaky", tests: []testSpawn{
			{label: "//:flaky_test", exitCode: 1, status: "NON_ZERO_EXIT", runner: "linux-sandbox", hasDigest: true},
			{label: "//:flaky_test", runner: "linux-sandbox", hasDigest: true},
		}},
		// --nocache_test_results leaves the test spawns uncached, with no action digest;
		// --noremote_accept_cached still lets the disk cache serve the genrule.
		{shape: "audit", tests: []testSpawn{uncached("//:pass_test"), uncached("//:reports_test"), uncached(ext)}, genrule: true, genruleHit: true},
		{shape: "action-cache-hit", noTestSpawn: []string{"//:pass_test", "//:reports_test", ext}},
		{shape: "expanded", tests: []testSpawn{
			uncached("//:pass_test"),
			uncached("//:reports_test"),
			uncached(ext),
			{label: "//:sharded_test", runner: "linux-sandbox", shard: "0"},
			{label: "//:sharded_test", runner: "linux-sandbox", shard: "1"},
		}, genrule: true},
		// The cut is inside the cold log's last spawn entry; TestCutLogReadsWhatItHolds holds the
		// spawns before it to the cold log's.
		{shape: "cut", uuidOf: "cold", cut: true, spawnsOfCold: true},
	}
	for _, row := range rows {
		t.Run(row.shape, func(t *testing.T) {
			t.Parallel()
			log := readFixture(t, row.shape)
			if log.Invocation == nil {
				t.Fatal("the log has no Invocation entry")
			}
			uuidOf := row.uuidOf
			if uuidOf == "" {
				uuidOf = row.shape
			}
			if want := bepUUID(t, uuidOf); log.Invocation.ID != want {
				t.Errorf("Invocation.id %q, and %s/bep.json's BuildStarted.uuid is %q", log.Invocation.ID, uuidOf, want)
			}
			if log.Invocation.HashFunctionName != "SHA-256" || log.Invocation.WorkspaceRunfilesDirectory != "_main" {
				t.Errorf("Invocation %+v, want SHA-256 and _main", *log.Invocation)
			}
			if (log.Cut != nil) != row.cut {
				t.Errorf("Cut = %v, want a cut: %v", log.Cut, row.cut)
			}
			var got []testSpawn
			labels := map[string]bool{}
			for _, want := range row.tests {
				labels[want.label] = true
			}
			for label := range labels {
				for _, s := range log.TestSpawns(label) {
					if len(s.Inputs) == 0 || len(s.Args) == 0 {
						t.Errorf("%s: a test spawn with %d args and %d inputs", label, len(s.Args), len(s.Inputs))
					}
					got = append(got, testSpawn{
						label: s.TargetLabel, exitCode: s.ExitCode, status: s.Status, cacheHit: s.CacheHit,
						runner: s.Runner, hasDigest: s.Digest != nil, shard: envValue(s, "TEST_SHARD_INDEX"),
					})
				}
			}
			order := func(a, b testSpawn) int { return strings.Compare(a.label+a.shard, b.label+b.shard) }
			want := slices.Clone(row.tests)
			slices.SortStableFunc(want, order)
			slices.SortStableFunc(got, order)
			if !slices.Equal(got, want) {
				t.Errorf("test spawns:\n got %+v\nwant %+v", got, want)
			}
			for _, label := range row.noTestSpawn {
				if n := len(log.TestSpawns(label)); n != 0 {
					t.Errorf("%s has %d test spawns, and the shape has none", label, n)
				}
			}
			var gen []execlog.Spawn
			for _, s := range log.Spawns {
				if s.Mnemonic == "Genrule" && s.TargetLabel == "//:gen" {
					gen = append(gen, s)
				}
			}
			if !row.spawnsOfCold && (row.genrule != (len(gen) == 1) || (len(gen) == 1 && gen[0].CacheHit != row.genruleHit)) {
				t.Errorf("//:gen's Genrule spawns: %+v, want one: %v, cache hit: %v", gen, row.genrule, row.genruleHit)
			}
			if !row.diskCacheAC {
				return
			}
			checked := 0
			for _, s := range log.Spawns {
				if s.Digest == nil || s.CacheHit {
					continue
				}
				path := filepath.Join("..", "testdata", "bazel", row.shape, "disk-cache", "ac", s.Digest.Hash[:2], s.Digest.Hash)
				if _, err := os.Stat(path); err != nil {
					t.Errorf("%s %s: the disk cache has no ActionResult for its digest: %v", s.Mnemonic, s.TargetLabel, err)
				}
				checked++
			}
			if checked == 0 {
				t.Error("no executed spawn with a digest")
			}
		})
	}
}

// pb builds protobuf wire bytes.
type pb []byte

func (b pb) str(n protowire.Number, s string) pb {
	return protowire.AppendString(protowire.AppendTag(b, n, protowire.BytesType), s)
}

func (b pb) msg(n protowire.Number, m pb) pb {
	return protowire.AppendBytes(protowire.AppendTag(b, n, protowire.BytesType), m)
}

func (b pb) uint(n protowire.Number, v uint64) pb {
	return protowire.AppendVarint(protowire.AppendTag(b, n, protowire.VarintType), v)
}

func (b pb) packed(n protowire.Number, vs ...uint64) pb {
	var p []byte
	for _, v := range vs {
		p = protowire.AppendVarint(p, v)
	}
	return protowire.AppendBytes(protowire.AppendTag(b, n, protowire.BytesType), p)
}

// encodeLog writes entries as Bazel does: each length-delimited, the whole zstd-compressed.
func encodeLog(t *testing.T, entries ...pb) []byte {
	t.Helper()
	var raw []byte
	for _, e := range entries {
		raw = protowire.AppendBytes(raw, e)
	}
	var out bytes.Buffer
	enc, err := zstd.NewWriter(&out)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := enc.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func hexOf(c string) string { return strings.Repeat(c, 64) }

func digestMsg(hash string) pb { return pb{}.str(1, hash).uint(2, 7) }

func fileEntry(id uint64, path, hash string) pb {
	f := pb{}.str(1, path)
	if hash != "" {
		f = f.msg(2, digestMsg(hash))
	}
	return pb{}.uint(1, id).msg(3, f)
}

func inputSetEntry(id uint64, inputs, transitive []uint64) pb {
	s := pb{}
	if len(inputs) > 0 {
		s = s.packed(5, inputs...)
	}
	if len(transitive) > 0 {
		s = s.packed(4, transitive...)
	}
	return pb{}.uint(1, id).msg(6, s)
}

func spawnEntry(label string, inputSet, toolSet uint64) pb {
	s := pb{}.str(1, "run").uint(4, inputSet).str(7, label).str(8, "Synthetic")
	if toolSet != 0 {
		s = s.uint(5, toolSet)
	}
	return pb{}.msg(7, s)
}

type expanded struct {
	path, hash string
	tool       bool
}

func inputsOf(s *execlog.Spawn) []expanded {
	var out []expanded
	for _, in := range s.Inputs {
		e := expanded{path: in.Path, tool: in.IsTool}
		if in.Digest != nil {
			e.hash = in.Digest.Hash
		}
		out = append(out, e)
	}
	return out
}

func TestExpandNestedInputSets(t *testing.T) {
	t.Parallel()
	t.Run("synthetic", func(t *testing.T) {
		t.Parallel()
		const tree = "bazel-out/k8-fastbuild/bin/pkg/tool.sh.runfiles"
		data := encodeLog(t,
			pb{}.msg(2, pb{}.str(1, "SHA-256").str(2, "_main").str(4, "synthetic")),
			fileEntry(1, "a", hexOf("a")),
			fileEntry(2, "b", ""),
			pb{}.uint(1, 3).msg(4, pb{}.str(1, "d").msg(2, pb{}.str(1, "x").msg(2, digestMsg(hexOf("c")))).msg(2, pb{}.str(1, "y/z").msg(2, digestMsg(hexOf("d"))))),
			inputSetEntry(4, []uint64{1}, nil),
			inputSetEntry(5, []uint64{2, 1}, []uint64{4}),
			// Set 4 is reached twice: directly and through set 5.
			inputSetEntry(6, []uint64{3}, []uint64{4, 5}),
			inputSetEntry(7, []uint64{2}, nil),
			spawnEntry("//:nested", 6, 7),
			// A second entry for path a, after set 6 in postorder, so it wins.
			fileEntry(8, "a", hexOf("e")),
			inputSetEntry(9, []uint64{8}, []uint64{6}),
			spawnEntry("//:last_wins", 9, 0),
			fileEntry(10, "bazel-out/k8-fastbuild/bin/pkg/tool.sh", hexOf("f")),
			fileEntry(11, "external/some_repo/lib/l.txt", hexOf("1")),
			inputSetEntry(12, []uint64{10, 11}, nil),
			pb{}.uint(1, 13).msg(9, pb{}.msg(1, pb{}.str(1, "custom/link").uint(2, 1))),
			pb{}.uint(1, 14).msg(10, pb{}.str(1, tree).uint(2, 12).uint(3, 13).str(5, "pkg/__init__.py").msg(6, pb{}.str(1, "_repo_mapping").msg(2, digestMsg(hexOf("2"))))),
			inputSetEntry(15, []uint64{14}, nil),
			spawnEntry("//:runfiles", 15, 0),
			inputSetEntry(16, []uint64{11}, nil),
			pb{}.uint(1, 17).msg(10, pb{}.str(1, "out/ext.runfiles").uint(2, 16)),
			inputSetEntry(18, []uint64{17}, nil),
			spawnEntry("//:external_only", 18, 0),
		)
		log, err := execlog.Read(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		if log.Cut != nil || log.Entries != 23 || len(log.Spawns) != 4 {
			t.Fatalf("Cut %v, %d entries, %d spawns; want a whole log of 23 entries and 4 spawns", log.Cut, log.Entries, len(log.Spawns))
		}
		want := map[string][]expanded{
			"//:nested": {
				{path: "a", hash: hexOf("a")},
				{path: "b", tool: true},
				{path: "d/x", hash: hexOf("c")},
				{path: "d/y/z", hash: hexOf("d")},
			},
			"//:last_wins": {
				{path: "a", hash: hexOf("e")},
				{path: "b"},
				{path: "d/x", hash: hexOf("c")},
				{path: "d/y/z", hash: hexOf("d")},
			},
			"//:runfiles": {
				{path: tree + "/_main/custom/link", hash: hexOf("a")},
				{path: tree + "/_main/pkg/__init__.py"},
				{path: tree + "/_main/pkg/tool.sh", hash: hexOf("f")},
				{path: tree + "/_repo_mapping", hash: hexOf("2")},
				{path: tree + "/some_repo/lib/l.txt", hash: hexOf("1")},
			},
			"//:external_only": {
				{path: "out/ext.runfiles/_main/.runfile"},
				{path: "out/ext.runfiles/some_repo/lib/l.txt", hash: hexOf("1")},
			},
		}
		for i := range log.Spawns {
			s := &log.Spawns[i]
			if got := inputsOf(s); !slices.Equal(got, want[s.TargetLabel]) {
				t.Errorf("%s inputs:\n got %+v\nwant %+v", s.TargetLabel, got, want[s.TargetLabel])
			}
		}
	})
	t.Run("bazel's own expansion", func(t *testing.T) {
		t.Parallel()
		// Bazel 8.9.0's expanded JSON log of the same spawns, from a second run of the same targets
		// (tools/bazelci/testdata/bazel/expanded/command.txt).
		log := readFixture(t, "expanded")
		f, err := os.Open(filepath.Join("..", "testdata", "bazel", "expanded", "execution-log.json"))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		type pair struct{ Name, Value string }
		type spawnExec struct {
			CommandArgs          []string `json:"commandArgs"`
			EnvironmentVariables []pair   `json:"environmentVariables"`
			Platform             *struct {
				Properties []pair `json:"properties"`
			} `json:"platform"`
			Inputs []struct {
				Path   string `json:"path"`
				Digest *struct {
					Hash string `json:"hash"`
				} `json:"digest"`
				IsTool bool `json:"isTool"`
			} `json:"inputs"`
			TargetLabel string `json:"targetLabel"`
			Mnemonic    string `json:"mnemonic"`
		}
		identity := func(mnemonic, label string, args []string, env []pair) string {
			parts := append([]string{mnemonic, label}, args...)
			for _, e := range env {
				parts = append(parts, e.Name+"="+e.Value)
			}
			return strings.Join(parts, "\x00")
		}
		type bazelSpawn struct {
			inputs []expanded
			// key is the input key of Bazel's own expansion of the spawn.
			key string
		}
		bazel := map[string]bazelSpawn{}
		dec := json.NewDecoder(f)
		for {
			var s spawnExec
			if err := dec.Decode(&s); errors.Is(err, io.EOF) {
				break
			} else if err != nil {
				t.Fatal(err)
			}
			var ins []expanded
			parts := execlog.KeyParts{Args: s.CommandArgs}
			for _, e := range s.EnvironmentVariables {
				parts.Env = append(parts.Env, execlog.Property{Name: e.Name, Value: e.Value})
			}
			if s.Platform != nil {
				for _, p := range s.Platform.Properties {
					parts.Platform = append(parts.Platform, execlog.Property{Name: p.Name, Value: p.Value})
				}
			}
			for _, in := range s.Inputs {
				e := expanded{path: in.Path, tool: in.IsTool}
				input := execlog.Input{Path: in.Path}
				if in.Digest != nil {
					e.hash = in.Digest.Hash
					input.Digest = &execlog.Digest{Hash: in.Digest.Hash}
				}
				ins = append(ins, e)
				parts.Inputs = append(parts.Inputs, input)
			}
			key, err := execlog.InputKey(parts)
			if err != nil {
				t.Fatal(err)
			}
			bazel[identity(s.Mnemonic, s.TargetLabel, s.CommandArgs, s.EnvironmentVariables)] = bazelSpawn{ins, key}
		}
		if len(bazel) != len(log.Spawns) || len(bazel) == 0 {
			t.Fatalf("the expanded log has %d spawns and the compact log %d", len(bazel), len(log.Spawns))
		}
		tests := 0
		for i := range log.Spawns {
			s := &log.Spawns[i]
			var env []pair
			for _, e := range s.Env {
				env = append(env, pair{e.Name, e.Value})
			}
			want, ok := bazel[identity(s.Mnemonic, s.TargetLabel, s.Args, env)]
			if !ok {
				t.Errorf("%s %s: no spawn of the expanded log has its mnemonic, label, args and environment", s.Mnemonic, s.TargetLabel)
				continue
			}
			if s.Mnemonic == execlog.TestRunnerMnemonic && !s.IsTestXMLGeneration() {
				tests++
			}
			if got := inputsOf(s); !slices.Equal(got, want.inputs) {
				t.Errorf("%s %s inputs differ from Bazel's expansion:\n got %+v\nwant %+v", s.Mnemonic, s.TargetLabel, got, want.inputs)
			}
			if key, err := log.InputKey(s); err != nil || key != want.key {
				t.Errorf("%s %s: key %s (%v), and the key of Bazel's expansion is %s", s.Mnemonic, s.TargetLabel, key, err, want.key)
			}
		}
		if tests != 5 {
			t.Errorf("%d test spawns compared, want 5", tests)
		}
	})
}

// control is one pair of structured inputs from the plan's table of key controls.
type control struct {
	name          string
	first, second execlog.KeyParts
	// firstKey and secondKey are the SHA-256 values of the plan's table, except for an input with
	// an environment entry: its value enters the key as its SHA-256
	// (dispatch://INFRA-7803/comment/405ba473-35af-494e-b926-f83257a1a534), so (MODE, x) keys to
	// envModeX in place of the plan's f1a809746ad8427863a567dd3a24f84d790b2be14ebb6cbced8b2940860276d1.
	firstKey, secondKey string
	equal               bool
}

func TestInputKeyGolden(t *testing.T) {
	t.Parallel()
	empty := execlog.EmptySHA256
	const envModeX = "609160313c9f9b5005deac76a8de5099895da3d74bd9f8fadee28fc4b0274e94"
	controls := []control{
		{
			name:      "argument_environment_boundary",
			first:     execlog.KeyParts{Args: []string{"runner", "MODE=x"}},
			second:    execlog.KeyParts{Args: []string{"runner"}, Env: []execlog.Property{{Name: "MODE", Value: "x"}}},
			firstKey:  "4939e9f57b4bf758aecfe91701d4dc32ee001f866b1b8862111516bb85352fdc",
			secondKey: envModeX,
		},
		{
			name:      "environment_platform_boundary",
			first:     execlog.KeyParts{Args: []string{"runner"}, Env: []execlog.Property{{Name: "MODE", Value: "x"}}},
			second:    execlog.KeyParts{Args: []string{"runner"}, Platform: []execlog.Property{{Name: "MODE", Value: "x"}}},
			firstKey:  envModeX,
			secondKey: "5f0b3675209ac4c2562e8e0b8225e616ef720ba63622afc1bd6ce3057fcda191",
		},
		{
			name:      "platform_input_boundary",
			first:     execlog.KeyParts{Args: []string{"runner"}, Platform: []execlog.Property{{Name: "k", Value: "v\x00" + empty}}},
			second:    execlog.KeyParts{Args: []string{"runner"}, Inputs: []execlog.Input{{Path: "k=v", Digest: &execlog.Digest{Hash: empty}}}},
			firstKey:  "713685a8827c379e498cc4a9952d85f83793d17b6fc40e3b0c21398fd2293b2a",
			secondKey: "64e4b6f9212dcd584aa58c1cac17f1e1cff8943e0b5626175cfbe12fb97a6161",
		},
		{
			name:      "platform_name_value_boundary",
			first:     execlog.KeyParts{Args: []string{"runner"}, Platform: []execlog.Property{{Name: "k=v", Value: "w"}}},
			second:    execlog.KeyParts{Args: []string{"runner"}, Platform: []execlog.Property{{Name: "k", Value: "v=w"}}},
			firstKey:  "c93660fea6d835b775c04f80da462b49a1eaae4857bd29e9d77483a3d2eabde0",
			secondKey: "c1413661ed0a965cfe3ca73bac9b5d3bce7d347dd35929f15f988a963b6c6721",
		},
		{
			name:      "platform_property_order",
			first:     execlog.KeyParts{Args: []string{"runner"}, Platform: []execlog.Property{{Name: "k", Value: "b"}, {Name: "k", Value: "a"}}},
			second:    execlog.KeyParts{Args: []string{"runner"}, Platform: []execlog.Property{{Name: "k", Value: "a"}, {Name: "k", Value: "b"}}},
			firstKey:  "5f42af4e0b252cd862ebb1587df0e85cda38c7fd64a8eb25ec0263091ca18320",
			secondKey: "5f42af4e0b252cd862ebb1587df0e85cda38c7fd64a8eb25ec0263091ca18320",
			equal:     true,
		},
	}
	for _, c := range controls {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			firstBytes, err := execlog.InputKeyBytes(c.first)
			if err != nil {
				t.Fatal(err)
			}
			secondBytes, err := execlog.InputKeyBytes(c.second)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Equal(firstBytes, secondBytes) != c.equal {
				t.Errorf("the two inputs' bytes are equal: %v, want %v", !c.equal, c.equal)
			}
			first, err := execlog.InputKey(c.first)
			if err != nil {
				t.Fatal(err)
			}
			second, err := execlog.InputKey(c.second)
			if err != nil {
				t.Fatal(err)
			}
			if first != c.firstKey || second != c.secondKey {
				t.Errorf("keys %s and %s, want the plan's %s and %s", first, second, c.firstKey, c.secondKey)
			}
		})
	}
	// The key of each test spawn of the real logs. The store child's import of this package must
	// compute the same values from the same logs. A spawn's key is the same in each shape that runs
	// it with the same inputs, served or not, with or without a cache; the two attempts of the
	// flaky test have one key, and each shard its own.
	const (
		pass    = "c75e619bc5713569c7611d5c339f96f70295c5b6035916ae05ad94b1db94a83d"
		reports = "44942feaaea003f256bbf02ef6aaf89f4139dce721a2ac5755c595319dcc029c"
		extKey  = "841a4bfd0f9e07b7520f7a6849244f44c190d378562c0619b2f9b7a60dcc4164"
		shard0  = "73ead11fca9d33fd7c409f98e35a308dd357c19a52cc49e5f571d96ff31ff547"
		shard1  = "ef0d5176d183ac2f9fff8c385db351a1e62b449f85df5dd3dc32cbc6615349ce"
		flaky   = "7bbb1d3f3bd552a6528746d0767e60fc83a062ab862b35d6dde195d50426b612"
	)
	goldens := []struct {
		shape, label, shard string
		// attempt is the spawn's place among the label's test spawns (and shard's), from 0.
		attempt int
		key     string
	}{
		{shape: "cold", label: "//:pass_test", key: pass},
		{shape: "cold", label: "//:reports_test", key: reports},
		{shape: "cold", label: "@@ext+//:ext_test", key: extKey},
		{shape: "disk-hit", label: "//:pass_test", key: pass},
		{shape: "disk-hit", label: "//:reports_test", key: reports},
		{shape: "disk-hit", label: "@@ext+//:ext_test", key: extKey},
		{shape: "remote-hit", label: "//:pass_test", key: pass},
		{shape: "remote-hit", label: "//:reports_test", key: reports},
		{shape: "remote-hit", label: "@@ext+//:ext_test", key: extKey},
		{shape: "failure", label: "//:fail_test", key: "b07d837886fe926d7e6e1c9ab85b583f74ac80d72c5544efff4302902a0ad21a"},
		{shape: "timeout", label: "//:timeout_test", key: "66e9d202c596df4c22bb89dea0d60e23314fa7bb982528f302b701b13c6e26ce"},
		{shape: "sharded", label: "//:sharded_test", shard: "0", key: shard0},
		{shape: "sharded", label: "//:sharded_test", shard: "1", key: shard1},
		{shape: "flaky", label: "//:flaky_test", attempt: 0, key: flaky},
		{shape: "flaky", label: "//:flaky_test", attempt: 1, key: flaky},
		{shape: "audit", label: "//:pass_test", key: pass},
		{shape: "audit", label: "//:reports_test", key: reports},
		{shape: "audit", label: "@@ext+//:ext_test", key: extKey},
		{shape: "expanded", label: "//:pass_test", key: pass},
		{shape: "expanded", label: "//:reports_test", key: reports},
		{shape: "expanded", label: "@@ext+//:ext_test", key: extKey},
		{shape: "expanded", label: "//:sharded_test", shard: "0", key: shard0},
		{shape: "expanded", label: "//:sharded_test", shard: "1", key: shard1},
	}
	for _, g := range goldens {
		log := readFixture(t, g.shape)
		var spawns []*execlog.Spawn
		for _, s := range log.TestSpawns(g.label) {
			if envValue(s, "TEST_SHARD_INDEX") == g.shard {
				spawns = append(spawns, s)
			}
		}
		if g.attempt >= len(spawns) {
			t.Errorf("%s %s shard %q: %d test spawns, and the golden names spawn %d", g.shape, g.label, g.shard, len(spawns), g.attempt)
			continue
		}
		key, err := log.InputKey(spawns[g.attempt])
		if err != nil {
			t.Errorf("%s %s: %v", g.shape, g.label, err)
			continue
		}
		if key != g.key {
			t.Errorf("%s %s shard %q spawn %d: key %s, want %s", g.shape, g.label, g.shard, g.attempt, key, g.key)
		}
	}
}

// onlyKey returns the key of the label's one test spawn.
func onlyKey(t *testing.T, log *execlog.Log, label string) string {
	t.Helper()
	spawns := log.TestSpawns(label)
	if len(spawns) != 1 {
		t.Fatalf("%s has %d test spawns, want 1", label, len(spawns))
	}
	key, err := log.InputKey(spawns[0])
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func TestInputKeySameForColdAndAudit(t *testing.T) {
	t.Parallel()
	cold, audit := readFixture(t, "cold"), readFixture(t, "audit")
	for _, label := range []string{"//:pass_test", "//:reports_test", "@@ext+//:ext_test"} {
		coldKey, auditKey := onlyKey(t, cold, label), onlyKey(t, audit, label)
		if coldKey != auditKey {
			t.Errorf("%s: the cold run's key %s and the audit run's %s differ", label, coldKey, auditKey)
		}
	}
	// The served run's spawn carries the same inputs, so a key computed from it would match too;
	// the writer computes none for a served result (INFRA-7799's table), but the equality shows
	// the cache flags leave the spawn's inputs alone.
	served := readFixture(t, "remote-hit")
	if a, b := onlyKey(t, cold, "//:pass_test"), onlyKey(t, served, "//:pass_test"); a != b {
		t.Errorf("//:pass_test: the cold run's key %s and the remote hit's %s differ", a, b)
	}
}

func TestInputKeyShardsDiffer(t *testing.T) {
	t.Parallel()
	log := readFixture(t, "sharded")
	spawns := log.TestSpawns("//:sharded_test")
	if len(spawns) != 2 {
		t.Fatalf("%d test spawns, want 2", len(spawns))
	}
	keys := map[string]string{}
	for _, s := range spawns {
		key, err := log.InputKey(s)
		if err != nil {
			t.Fatal(err)
		}
		keys[envValue(s, "TEST_SHARD_INDEX")] = key
	}
	if len(keys) != 2 || keys["0"] == "" || keys["1"] == "" || keys["0"] == keys["1"] {
		t.Fatalf("keys by shard index: %v, want two that differ", keys)
	}
	// Their arguments, platform and inputs are the same; their environments differ in the shard
	// index, in each shard's own temporary directory, and in the paths of each shard's own testlogs
	// directory.
	a, b := spawns[0].KeyParts(), spawns[1].KeyParts()
	if !slices.Equal(a.Args, b.Args) || !slices.Equal(a.Platform, b.Platform) || !slices.Equal(a.Inputs, b.Inputs) {
		t.Errorf("the shards differ outside their environments")
	}
	differs := 0
	for i := range a.Env {
		if i >= len(b.Env) || a.Env[i].Name != b.Env[i].Name {
			t.Fatalf("the shards' environments name different variables: %v and %v", a.Env, b.Env)
		}
		if a.Env[i].Value == b.Env[i].Value {
			continue
		}
		differs++
		t.Logf("%s: %q and %q", a.Env[i].Name, a.Env[i].Value, b.Env[i].Value)
		if name := a.Env[i].Name; name != "TEST_SHARD_INDEX" && name != "TEST_TMPDIR" && !strings.Contains(a.Env[i].Value, "/shard_") {
			t.Errorf("%s differs between the shards: %q and %q", name, a.Env[i].Value, b.Env[i].Value)
		}
	}
	if differs == 0 {
		t.Error("the shards' environments are the same")
	}
}

func TestInputKeyMissingDigestIsTheEmptyFile(t *testing.T) {
	t.Parallel()
	// The runfiles tree of capture-ext's test holds no file of capture-ws, so Bazel's log gives it
	// <tree>/_main/.runfile, an empty file with no digest (SpawnLogReconstructor).
	log := readFixture(t, "cold")
	spawns := log.TestSpawns("@@ext+//:ext_test")
	if len(spawns) != 1 {
		t.Fatalf("%d test spawns of @@ext+//:ext_test, want 1", len(spawns))
	}
	spawn := spawns[0]
	missing := slices.IndexFunc(spawn.Inputs, func(in execlog.Input) bool { return in.Digest == nil })
	if missing < 0 || !strings.HasSuffix(spawn.Inputs[missing].Path, "/_main/.runfile") {
		t.Fatalf("the cold run's @@ext+//:ext_test spawn has no _main/.runfile input with no digest: %+v", spawn.Inputs)
	}
	withDigest := func(hash string) string {
		p := spawn.KeyParts()
		p.Inputs = slices.Clone(p.Inputs)
		p.Inputs[missing].Digest = &execlog.Digest{Hash: hash}
		key, err := execlog.InputKey(p)
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	key, err := log.InputKey(spawn)
	if err != nil {
		t.Fatal(err)
	}
	if empty := withDigest(execlog.EmptySHA256); key != empty {
		t.Errorf("the key with the digest omitted is %s, and with the empty file's digest %s", key, empty)
	}
	if other := withDigest(hexOf("a")); key == other {
		t.Errorf("the key does not change when the omitted digest is another file's: %s", key)
	}
}

func TestCutLogReadsWhatItHolds(t *testing.T) {
	t.Parallel()
	cold := readFixture(t, "cold")
	if cold.Cut != nil {
		t.Fatalf("the whole cold log reads as cut: %v", cold.Cut)
	}
	t.Run("cut inside an entry", func(t *testing.T) {
		t.Parallel()
		cut := readFixture(t, "cut")
		if cut.Cut == nil || !errors.Is(cut.Cut, io.ErrUnexpectedEOF) {
			t.Fatalf("Cut = %v, want a cut entry", cut.Cut)
		}
		last := cold.Spawns[len(cold.Spawns)-1]
		if cut.Entries != last.Entry {
			t.Errorf("%d whole entries, want the %d before the cold log's last spawn", cut.Entries, last.Entry)
		}
		if len(cut.Spawns) != len(cold.Spawns)-1 {
			t.Fatalf("%d spawns, want the cold log's %d but its last", len(cut.Spawns), len(cold.Spawns))
		}
		for i, s := range cut.Spawns {
			c := &cold.Spawns[i]
			if s.Entry != c.Entry || s.TargetLabel != c.TargetLabel || s.Mnemonic != c.Mnemonic || !slices.Equal(inputsOf(&cut.Spawns[i]), inputsOf(c)) {
				t.Errorf("spawn %d is %s %s at entry %d, and the cold log's is %s %s at entry %d", i, s.Mnemonic, s.TargetLabel, s.Entry, c.Mnemonic, c.TargetLabel, c.Entry)
			}
			if s.Mnemonic != execlog.TestRunnerMnemonic || s.IsTestXMLGeneration() {
				continue
			}
			got, err := cut.InputKey(&cut.Spawns[i])
			if err != nil {
				t.Fatal(err)
			}
			want, err := cold.InputKey(c)
			if err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Errorf("%s: key %s in the cut log and %s in the whole one", s.TargetLabel, got, want)
			}
		}
		if cut.Cut.Offset <= 0 {
			t.Errorf("Cut.Offset %d", cut.Cut.Offset)
		}
	})
	t.Run("cut inside the zstd stream", func(t *testing.T) {
		t.Parallel()
		data, err := os.ReadFile(fixture("cold"))
		if err != nil {
			t.Fatal(err)
		}
		log, err := execlog.Read(bytes.NewReader(data[:len(data)/2]))
		if err != nil {
			t.Fatalf("a log cut inside its zstd frame is an error: %v", err)
		}
		if log.Cut == nil || !errors.Is(log.Cut, io.ErrUnexpectedEOF) {
			t.Fatalf("Cut = %v, want a cut", log.Cut)
		}
		if log.Entries > cold.Entries {
			t.Errorf("%d entries from half the log, and the whole log has %d", log.Entries, cold.Entries)
		}
	})
	t.Run("no zstd stream", func(t *testing.T) {
		t.Parallel()
		if _, err := execlog.Read(strings.NewReader("not a zstd stream at all")); err == nil {
			t.Fatal("bytes that are no zstd stream read as a log")
		}
	})
}
