package bep_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/sjawhar/legion/tools/bazelci/bep"
	"github.com/sjawhar/legion/tools/bazelci/bucket"
	"github.com/sjawhar/legion/tools/bazelci/execlog"
)

// testOrigin is the origin a test hands Bundle; Bundle fills BazelUUID from the build events.
var testOrigin = bep.Origin{
	Repository:   "cybermonklabs/legion",
	HeadSHA:      strings.Repeat("a", 40),
	Event:        "pull_request",
	RunID:        1,
	Attempt:      1,
	Job:          "shard-x64-0",
	Invocation:   "ci-0000",
	Architecture: "x64",
	Command:      "test",
}

// stage puts a captured shape where Bundle reads it as it would after the invocation: the
// shape's testlogs copy in a directory of the test's own and its bep.json with each file://
// reference into Bazel's testlogs directory pointed there. A shape that keeps no testlogs copy (a
// rerun of the cold run's targets, such as disk-hit and audit) takes the cold run's, whose reports
// have the same names. edit, when not nil, changes each event before it is written.
func stage(t *testing.T, shape string, edit func(event map[string]any)) bep.BundleInput {
	t.Helper()
	dir := t.TempDir()
	testlogs := filepath.Join(shapeDir(shape), "testlogs")
	if _, err := os.Stat(testlogs); errors.Is(err, fs.ErrNotExist) {
		testlogs = filepath.Join(shapeDir("cold"), "testlogs")
	}
	copyTree(t, testlogs, filepath.Join(dir, "testlogs"))
	data, err := os.ReadFile(filepath.Join(shapeDir(shape), "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	root := ""
	for _, r := range readShape(t, shape).TestResults {
		for _, o := range r.Outputs {
			if before, _, ok := strings.Cut(o.URI, "/testlogs/"); ok && root == "" {
				root = before + "/testlogs/"
			}
		}
	}
	if root == "" {
		t.Fatalf("%s/bep.json names no file under a testlogs directory", shape)
	}
	data = bytes.ReplaceAll(data, []byte(root), []byte("file://"+filepath.Join(dir, "testlogs")+"/"))
	if edit != nil {
		var out bytes.Buffer
		s := bufio.NewScanner(bytes.NewReader(data))
		s.Buffer(nil, 16<<20)
		for s.Scan() {
			var event map[string]any
			if err := json.Unmarshal(s.Bytes(), &event); err != nil {
				t.Fatal(err)
			}
			edit(event)
			line, err := json.Marshal(event)
			if err != nil {
				t.Fatal(err)
			}
			out.Write(append(line, '\n'))
		}
		data = out.Bytes()
	}
	if err := os.WriteFile(filepath.Join(dir, "bep.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	copyTree(t, filepath.Join(shapeDir(shape), "execution-log.binpb.zst"), filepath.Join(dir, "execution-log.binpb.zst"))
	in := bep.BundleInput{
		BEP:     filepath.Join(dir, "bep.json"),
		ExecLog: filepath.Join(dir, "execution-log.binpb.zst"),
		Origin:  testOrigin,
		Results: filepath.Join(dir, "out", "results"),
		Cache:   filepath.Join(dir, "out", "cache"),
	}
	if _, err := os.Stat(filepath.Join(shapeDir(shape), "disk-cache")); err == nil {
		in.DiskCache = filepath.Join(dir, "disk-cache")
		copyTree(t, filepath.Join(shapeDir(shape), "disk-cache"), in.DiskCache)
	}
	return in
}

// testResultOf returns the testResult payload of an event that reports label, or nil.
func testResultOf(event map[string]any, label string) map[string]any {
	id, _ := event["id"].(map[string]any)
	tr, _ := id["testResult"].(map[string]any)
	if tr == nil || tr["label"] != label {
		return nil
	}
	payload, _ := event["testResult"].(map[string]any)
	return payload
}

// listFiles maps each file under root (slash paths) to its bytes, and each symlink to its target.
func listFiles(t *testing.T, root string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if d.Type()&fs.ModeSymlink != 0 {
			link, err := os.Readlink(path)
			files[filepath.ToSlash(rel)] = "-> " + link
			return err
		}
		data, err := os.ReadFile(path)
		files[filepath.ToSlash(rel)] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestBundleKeepsAllReferencedOutputs(t *testing.T) {
	t.Parallel()
	in := stage(t, "cold", nil)
	m, err := bep.Bundle(in)
	if err != nil {
		t.Fatal(err)
	}
	a, err := bep.ReadArtifact(in.Results)
	if err != nil {
		t.Fatalf("the bundle's results do not validate: %v", err)
	}
	if a.Manifest.Origin.BazelUUID == "" || a.Manifest.Origin.BazelUUID != m.Origin.BazelUUID || a.Manifest.Origin.Job != testOrigin.Job {
		t.Errorf("origin %+v", a.Manifest.Origin)
	}
	// The native files, unchanged.
	for _, pair := range [][2]string{{in.BEP, "bep.json"}, {in.ExecLog, "execution-log.binpb.zst"}} {
		want, err := os.ReadFile(pair[0])
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(in.Results, pair[1]))
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("results/%s is not the invocation's file unchanged (%v)", pair[1], err)
		}
	}
	// Each reference of each result, copied with its bytes.
	stream := a.Stream
	for i, r := range a.Manifest.Results {
		tr := stream.TestResults[i]
		if r.Result != tr.ID || r.Event != tr.Event || len(r.Reports) != len(tr.Outputs) {
			t.Fatalf("result %d: %+v, and the stream's is %+v with %d references", i, r, tr.ID, len(tr.Outputs))
		}
		for j, rep := range r.Reports {
			source := strings.TrimPrefix(tr.Outputs[j].URI, "file://")
			want, err := os.ReadFile(source)
			if err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(filepath.Join(in.Results, filepath.FromSlash(rep.Path)))
			if err != nil || !bytes.Equal(got, want) {
				t.Errorf("%s %s: %s is not a copy of %s (%v)", r.Result.Label, rep.Reference.Name, rep.Path, source, err)
			}
		}
	}
	// Each test's testlogs directory whole, its files that no reference names included.
	if len(a.Manifest.Directories) != 3 {
		t.Fatalf("%d directories, want one per test: %+v", len(a.Manifest.Directories), a.Manifest.Directories)
	}
	for _, d := range a.Manifest.Directories {
		want := listFiles(t, d.Source)
		got := listFiles(t, filepath.Join(in.Results, filepath.FromSlash(d.Path)))
		if len(got) != len(want) || got["test.cache_status"] == "" || len(d.Members) != len(want) {
			t.Errorf("%s: %d files and %d members, and %s has %d", d.Path, len(got), len(d.Members), d.Source, len(want))
		}
		for name, data := range want {
			if got[name] != data {
				t.Errorf("%s/%s differs from its source", d.Path, name)
			}
		}
	}
	// The cache partner: the UUID and the disk cache's ac/ and cas/, and nothing else.
	id, err := os.ReadFile(filepath.Join(in.Cache, "invocation-id.txt"))
	if err != nil || string(id) != m.Origin.BazelUUID+"\n" {
		t.Errorf("invocation-id.txt %q (%v)", id, err)
	}
	want := listFiles(t, in.DiskCache)
	got := listFiles(t, filepath.Join(in.Cache, "bazel-new"))
	if len(got) != len(want) || len(want) == 0 {
		t.Errorf("cache/bazel-new holds %d files and the disk cache %d", len(got), len(want))
	}
	for name, data := range want {
		if got[name] != data {
			t.Errorf("cache/bazel-new/%s differs from the disk cache's", name)
		}
	}
	for name := range listFiles(t, in.Results) {
		if strings.HasPrefix(name, "bazel-new/") || strings.HasPrefix(name, "ac/") || strings.HasPrefix(name, "cas/") || name == "invocation-id.txt" {
			t.Errorf("results/ holds %s, a cache artifact's file", name)
		}
	}

	t.Run("a result that names no report", func(t *testing.T) {
		t.Parallel()
		in := stage(t, "cold", func(event map[string]any) {
			if tr := testResultOf(event, "//:pass_test"); tr != nil {
				delete(tr, "testActionOutput")
			}
		})
		if _, err := bep.Bundle(in); err != nil {
			t.Fatal(err)
		}
		a, err := bep.ReadArtifact(in.Results)
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(in.Results, "manifest.json"))
		if err != nil {
			t.Fatal(err)
		}
		var raw struct {
			Results []struct {
				Result  bep.ResultID      `json:"result"`
				Reports []json.RawMessage `json:"reports"`
			} `json:"results"`
		}
		if err := json.Unmarshal(data, &raw); err != nil {
			t.Fatal(err)
		}
		found := false
		for i, r := range raw.Results {
			if r.Result.Label != "//:pass_test" {
				continue
			}
			found = true
			if r.Reports == nil || len(r.Reports) != 0 || a.Manifest.Results[i].Reports == nil {
				t.Errorf("//:pass_test's reports: %s, want an empty list", r.Reports)
			}
		}
		if !found || !bytes.Contains(data, []byte(`"reports": []`)) {
			t.Errorf("manifest.json has no empty report list for //:pass_test")
		}
	})
}

func TestBundleKeepsRetryReportsSeparate(t *testing.T) {
	t.Parallel()
	in := stage(t, "flaky", nil)
	if _, err := bep.Bundle(in); err != nil {
		t.Fatal(err)
	}
	a, err := bep.ReadArtifact(in.Results)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Manifest.Results) != 2 {
		t.Fatalf("%d results, want one per attempt", len(a.Manifest.Results))
	}
	logs := map[int32]string{}
	paths := map[string]bool{}
	for _, r := range a.Manifest.Results {
		for _, rep := range r.Reports {
			if paths[rep.Path] {
				t.Errorf("%s holds two reports", rep.Path)
			}
			paths[rep.Path] = true
			if rep.Reference.Name == "test.log" {
				data, err := os.ReadFile(filepath.Join(in.Results, filepath.FromSlash(rep.Path)))
				if err != nil {
					t.Fatal(err)
				}
				logs[r.Result.Attempt] = rep.Path + "\n" + string(data)
			}
		}
	}
	if !strings.Contains(logs[1], "test_attempts/attempt_1.log\n") || !strings.Contains(logs[1], "flaky_test: first try fails") {
		t.Errorf("attempt 1's test.log: %q", logs[1])
	}
	if !strings.HasSuffix(strings.SplitN(logs[2], "\n", 2)[0], "/test.log") || !strings.Contains(logs[2], "flaky_test: second try passes") {
		t.Errorf("attempt 2's test.log: %q", logs[2])
	}
	// test_attempts/ lies inside the test's own testlogs directory: one directory, each file
	// copied once.
	if len(a.Manifest.Directories) != 1 {
		t.Errorf("%d directories, want the test's one: %+v", len(a.Manifest.Directories), a.Manifest.Directories)
	}
	copied := 0
	for name := range listFiles(t, filepath.Join(in.Results, "testlogs")) {
		_ = name
		copied++
	}
	if want := len(listFiles(t, filepath.Join(filepath.Dir(in.BEP), "testlogs", "flaky_test"))); copied != want {
		t.Errorf("results/testlogs holds %d files, and the test's testlogs directory %d", copied, want)
	}
}

func TestBundleFailsForAnUnavailableNamedReport(t *testing.T) {
	t.Parallel()
	t.Run("a referenced file that is gone", func(t *testing.T) {
		t.Parallel()
		in := stage(t, "cold", nil)
		gone := filepath.Join(filepath.Dir(in.BEP), "testlogs", "reports_test", "test.outputs", "playwright-report.json")
		if err := os.Remove(gone); err != nil {
			t.Fatal(err)
		}
		_, err := bep.Bundle(in)
		if err == nil || !strings.Contains(err.Error(), "test.outputs/playwright-report.json") || !strings.Contains(err.Error(), "//:reports_test") {
			t.Fatalf("Bundle: %v, want an error naming the report and its result", err)
		}
		if _, err := os.Stat(filepath.Join(in.Results, "manifest.json")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("manifest.json was written: %v", err)
		}
	})
	t.Run("a reference Bundle cannot read", func(t *testing.T) {
		t.Parallel()
		in := stage(t, "cold", func(event map[string]any) {
			if tr := testResultOf(event, "//:pass_test"); tr != nil {
				outputs := tr["testActionOutput"].([]any)
				outputs[0].(map[string]any)["uri"] = "bytestream://127.0.0.1:9092/blobs/" + strings.Repeat("0", 64) + "/174"
			}
		})
		_, err := bep.Bundle(in)
		if err == nil || !strings.Contains(err.Error(), "--nobuild_event_json_file_path_conversion") {
			t.Fatalf("Bundle: %v, want an error naming --nobuild_event_json_file_path_conversion", err)
		}
	})
}

// A compact log cut short, as a runner that stopped leaves it, is refused: the pair would miss each
// spawn after the cut, and with it a failed test's record. Bundle writes no manifest.json.
func TestBundleRefusesACutLog(t *testing.T) {
	t.Parallel()
	in := stage(t, "cold", nil)
	cut := filepath.Join(t.TempDir(), "execution-log.binpb.zst")
	copyTree(t, in.ExecLog, cut)
	cutLog(t, cut)
	in.ExecLog = cut
	_, err := bep.Bundle(in)
	if err == nil || !strings.Contains(err.Error(), "the log is cut after") {
		t.Fatalf("Bundle: %v, want an error naming the cut", err)
	}
	if _, err := os.Stat(filepath.Join(in.Results, "manifest.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("manifest.json was written: %v", err)
	}
}

func TestInlineAndURIReportsResolveToTheirOwnResult(t *testing.T) {
	t.Parallel()
	// Bazel's test reports carry URIs; a reference may also carry its contents inline (File.contents)
	// or name an unresolved symlink. The cold run's events, with //:reports_test's test.xml inline
	// and //:pass_test's test.xml a symlink reference.
	inline := []byte("<testsuites>inline</testsuites>\n")
	in := stage(t, "cold", func(event map[string]any) {
		if tr := testResultOf(event, "//:reports_test"); tr != nil {
			ref := tr["testActionOutput"].([]any)[1].(map[string]any)
			delete(ref, "uri")
			ref["contents"] = inline
		}
		if tr := testResultOf(event, "//:pass_test"); tr != nil {
			ref := tr["testActionOutput"].([]any)[1].(map[string]any)
			delete(ref, "uri")
			ref["symlinkTargetPath"] = "../elsewhere/test.xml"
		}
	})
	if _, err := bep.Bundle(in); err != nil {
		t.Fatal(err)
	}
	a, err := bep.ReadArtifact(in.Results)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[bep.FileKind]int{}
	for i, r := range a.Manifest.Results {
		tr := a.Stream.TestResults[i]
		for j, rep := range r.Reports {
			if r.Result != tr.ID || r.Event != tr.Event || !rep.Reference.Equal(tr.Outputs[j]) {
				t.Errorf("%s %s resolves to %+v event %d, not its own result", r.Result.Label, rep.Reference.Name, r.Result, r.Event)
			}
			kinds[rep.Reference.Kind]++
			path := filepath.Join(in.Results, filepath.FromSlash(rep.Path))
			switch rep.Reference.Kind {
			case bep.FileContents:
				data, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(data, inline) || r.Result.Label != "//:reports_test" {
					t.Errorf("the inline report of %s: %q (%v)", r.Result.Label, data, err)
				}
			case bep.FileSymlink:
				link, err := os.Readlink(path)
				if err != nil || link != "../elsewhere/test.xml" || r.Result.Label != "//:pass_test" {
					t.Errorf("the symlink report of %s: %q (%v)", r.Result.Label, link, err)
				}
			case bep.FileURI:
				source := strings.TrimPrefix(rep.Reference.URI, "file://")
				if !strings.Contains(source, "/testlogs/"+map[string]string{"//:pass_test": "pass_test/", "//:reports_test": "reports_test/", ext: "external/ext+/ext_test/"}[r.Result.Label]) {
					t.Errorf("%s: a URI report of another test, %s", r.Result.Label, source)
				}
			}
		}
	}
	if kinds[bep.FileContents] != 1 || kinds[bep.FileSymlink] != 1 || kinds[bep.FileURI] == 0 {
		t.Errorf("report kinds %v, want one inline, one symlink and the URIs", kinds)
	}
	// The inline report and the symlink report exchanged between their two results, each list
	// keeping its length, is refused for the association itself.
	editManifest(t, in.Results, func(m *bep.Manifest) {
		var reports, pass *bep.ResultReports
		for i := range m.Results {
			switch m.Results[i].Result.Label {
			case "//:reports_test":
				reports = &m.Results[i]
			case "//:pass_test":
				pass = &m.Results[i]
			}
		}
		reports.Reports[1], pass.Reports[1] = pass.Reports[1], reports.Reports[1]
	})
	requireRefused(t, in.Results, "the inline and the symlink report exchanged between their results", "and the event's reference 1 is")
}

// stageArtifact puts a captured pair, testdata/<name>/{results,cache}, where Bundle reads it as it
// would after the invocation: each testlogs directory the results hold back in a directory of the
// test's own, the results' bep.json with each reference into it pointed there, the results'
// compact log, and the cache directory's bazel-new/, the disk cache the invocation left, as the
// disk cache.
func stageArtifact(t *testing.T, name string) bep.BundleInput {
	t.Helper()
	src := filepath.Join("..", "testdata", name)
	a, err := bep.ReadArtifact(filepath.Join(src, "results"))
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(src, "results", "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for i, d := range a.Manifest.Directories {
		if d.Source == "" {
			continue
		}
		staged := filepath.Join(dir, "testlogs", strconv.Itoa(i))
		copyTree(t, filepath.Join(src, "results", filepath.FromSlash(d.Path)), staged)
		data = bytes.ReplaceAll(data, []byte("file://"+d.Source+"/"), []byte("file://"+staged+"/"))
	}
	if err := os.WriteFile(filepath.Join(dir, "bep.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	copyTree(t, filepath.Join(src, "results", "execution-log.binpb.zst"), filepath.Join(dir, "execution-log.binpb.zst"))
	disk := filepath.Join(dir, "disk-cache")
	if _, err := os.Stat(filepath.Join(src, "cache", "bazel-new")); err == nil {
		copyTree(t, filepath.Join(src, "cache", "bazel-new"), disk)
	}
	return bep.BundleInput{
		BEP: filepath.Join(dir, "bep.json"), ExecLog: filepath.Join(dir, "execution-log.binpb.zst"),
		DiskCache: disk, Origin: testOrigin,
		Results: filepath.Join(dir, "out", "results"), Cache: filepath.Join(dir, "out", "cache"),
	}
}

// rebundle collects the staged invocation in again in the scope, into directories of the test's
// own, and answers the input it collected.
func rebundle(t *testing.T, in bep.BundleInput, scope bep.CacheScope) bep.BundleInput {
	t.Helper()
	out := t.TempDir()
	// Each rebundle represents a separate job, even when given a shared fixture.
	// Its mutable disk cache and collection record belong to that job alone.
	if in.DiskCache != "" {
		disk := filepath.Join(out, "disk-cache")
		if _, err := os.Stat(in.DiskCache); err == nil {
			copyTree(t, in.DiskCache, disk)
		}
		in.DiskCache = disk
	}
	in.Scope, in.Results, in.Cache = scope, filepath.Join(out, "results"), filepath.Join(out, "cache")
	if _, err := bep.Bundle(in); err != nil {
		t.Fatalf("Bundle, taking %s: %v", scope, err)
	}
	return in
}

// entryPath and blobPath are the slash paths of an entry and of a blob in a disk cache.
func entryPath(hash string) string { return "ac/" + hash[:2] + "/" + hash }

func blobPath(hash string) string { return "cas/" + hash[:2] + "/" + hash }

// cacheFiles maps each file under dir to its bytes, and is empty where dir is missing, as the
// bazel-new/ of a cache directory that took nothing is.
func cacheFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return map[string]string{}
	}
	return listFiles(t, dir)
}

// payload maps each file of a cache directory's bazel-new/ to its bytes.
func payload(t *testing.T, cache string) map[string]string {
	t.Helper()
	return cacheFiles(t, filepath.Join(cache, "bazel-new"))
}

func readLog(t *testing.T, path string) *execlog.Log {
	t.Helper()
	log, err := execlog.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return log
}

func readEntry(t *testing.T, disk, entry string) ([]byte, *bucket.ActionResult) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(disk, filepath.FromSlash(entry)))
	if err != nil {
		t.Fatal(err)
	}
	a, err := bucket.ParseActionResult(data)
	if err != nil {
		t.Fatalf("the entry %s: %v", entry, err)
	}
	return data, a
}

// testEntriesOf are the paths of the entries the disk cache holds of the test spawns the log
// records as executed with an action digest, its tests' own and their test.xml generations', each
// once: what the scope CacheTestEntries takes of a disk cache that holds each whole.
func testEntriesOf(t *testing.T, log *execlog.Log, disk string) []string {
	t.Helper()
	var entries []string
	for i := range log.Spawns {
		s := &log.Spawns[i]
		if s.CacheHit || s.Mnemonic != execlog.TestRunnerMnemonic || s.Digest == nil {
			continue
		}
		e := entryPath(s.Digest.Hash)
		if _, err := os.Stat(filepath.Join(disk, filepath.FromSlash(e))); err == nil && !slices.Contains(entries, e) {
			entries = append(entries, e)
		}
	}
	return entries
}

// namedBlobs are the paths of the blobs the entry names, as the upload lists them: each output
// file's not held inline, its standard output's and error's, and each output directory's Tree,
// root Directory and the files of its Tree, less the empty blob, which every CAS holds.
func namedBlobs(t *testing.T, disk, entry string) []string {
	t.Helper()
	_, a := readEntry(t, disk, entry)
	var digests []bucket.Digest
	for _, f := range a.Files {
		if !f.Inline {
			digests = append(digests, f.Digest)
		}
	}
	for _, d := range []*bucket.Digest{a.StdoutDigest, a.StderrDigest} {
		if d != nil {
			digests = append(digests, *d)
		}
	}
	for _, d := range a.Directories {
		digests = append(digests, d.TreeDigest)
		if d.RootDigest != nil {
			digests = append(digests, *d.RootDigest)
		}
		tree, err := os.ReadFile(filepath.Join(disk, filepath.FromSlash(blobPath(d.TreeDigest.Hash))))
		if err != nil {
			t.Fatal(err)
		}
		files, err := bucket.TreeFiles(tree)
		if err != nil {
			t.Fatalf("the tree of %s: %v", entry, err)
		}
		digests = append(digests, files...)
	}
	var blobs []string
	for _, d := range digests {
		if d.Hash != execlog.EmptySHA256 || d.SizeBytes != 0 {
			blobs = append(blobs, blobPath(d.Hash))
		}
	}
	return blobs
}

// wantPayload maps each of the entries, and each blob it names, to its bytes in the disk cache.
func wantPayload(t *testing.T, disk string, entries []string) map[string]string {
	t.Helper()
	want := map[string]string{}
	for _, e := range entries {
		for _, p := range append(namedBlobs(t, disk, e), e) {
			data, err := os.ReadFile(filepath.Join(disk, filepath.FromSlash(p)))
			if err != nil {
				t.Fatalf("the disk cache's %s, of the entry %s: %v", p, e, err)
			}
			want[p] = string(data)
		}
	}
	return want
}

// requireFiles fails unless got holds each file of want with its bytes, and no other file.
func requireFiles(t *testing.T, what string, got, want map[string]string) {
	t.Helper()
	for p, data := range want {
		if g, ok := got[p]; !ok {
			t.Errorf("%s lacks %s", what, p)
		} else if g != data {
			t.Errorf("%s holds other bytes at %s", what, p)
		}
	}
	for p := range got {
		if _, ok := want[p]; !ok {
			t.Errorf("%s holds %s", what, p)
		}
	}
}

// The scope of a CI job's invocation follows its run's event and full ref, as the upload's scope
// of the run does: every entry for a merge group's run, a run of refs/heads/main that a push, the
// schedule or a dispatch started, and a dispatched run of a refs/heads/scratch/ branch; the test
// entries alone for every other run, a run of a tag named main, a staging run of the merge bot and
// a run of a branch whose name only starts with scratch among them.
func TestBundleScopeFollowsTheRunsEventAndRef(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		event, ref string
		want       bep.CacheScope
	}{
		{"merge_group", "refs/heads/gh-readonly-queue/main/pr-7-0123456789abcdef0123456789abcdef01234567", bep.CacheEverything},
		{"push", "refs/heads/main", bep.CacheEverything},
		{"schedule", "refs/heads/main", bep.CacheEverything},
		{"workflow_dispatch", "refs/heads/main", bep.CacheEverything},
		{"workflow_dispatch", "refs/heads/scratch/drill", bep.CacheEverything},
		{"pull_request", "refs/pull/7/merge", bep.CacheTestEntries},
		{"pull_request", "refs/heads/main", bep.CacheTestEntries},
		{"workflow_run", "refs/heads/main", bep.CacheTestEntries},
		{"push", "refs/tags/main", bep.CacheTestEntries},
		{"schedule", "refs/tags/main", bep.CacheTestEntries},
		{"workflow_dispatch", "refs/tags/main", bep.CacheTestEntries},
		{"push", "refs/heads/automation/merge-bot/7", bep.CacheTestEntries},
		{"workflow_dispatch", "refs/heads/automation/merge-bot/7", bep.CacheTestEntries},
		{"push", "refs/heads/scratch/drill", bep.CacheTestEntries},
		{"workflow_dispatch", "refs/heads/scratch-drill", bep.CacheTestEntries},
		{"workflow_dispatch", "refs/tags/scratch/drill", bep.CacheTestEntries},
		{"workflow_dispatch", "refs/heads/feature", bep.CacheTestEntries},
		{"", "", bep.CacheTestEntries},
	} {
		if got := bep.CacheScopeOf(c.event, c.ref); got != c.want {
			t.Errorf("a %q run of %q takes %s, want %s", c.event, c.ref, got, c.want)
		}
	}
}

// In the scope CacheTestEntries the cache directory holds the entry of each test spawn the
// invocation executed, its own test's and its test.xml generation's, and each blob the entry
// names, and nothing else: no build action's entry (a Genrule's, a CppCompile's, a CppLink's), no
// blob only such an entry names (the program the link wrote among them), and no blob no entry
// names. In the scope CacheEverything it holds the disk cache whole. The results are the same in
// both, for a sharded, a retried and a failed test too.
func TestBundleTakesItsOwnTestEntriesAlone(t *testing.T) {
	t.Parallel()
	artifact := func(name string) func(*testing.T) bep.BundleInput {
		return func(t *testing.T) bep.BundleInput { return stageArtifact(t, name) }
	}
	for _, c := range []struct {
		name  string
		stage func(*testing.T) bep.BundleInput
		// build are the mnemonics of the build actions the invocation executed, in the log's order.
		build []string
		// failed says its one test failed, so that the disk cache holds no entry of the test's
		// own action, only of its test.xml generation.
		failed bool
	}{
		{"bazel-cold", func(t *testing.T) bep.BundleInput { return stage(t, "cold", nil) }, []string{"Genrule"}, false},
		{"uploads-staging", artifact("uploads/staging"), []string{"CppCompile", "CppLink"}, false},
		{"artifacts-executed", artifact("artifacts/executed"), nil, false},
		{"artifacts-sharded", artifact("artifacts/sharded"), nil, false},
		{"artifacts-retry", artifact("artifacts/retry"), nil, false},
		{"uploads-flip-fail", artifact("uploads/flip-fail"), nil, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			in := c.stage(t)
			tests, every := rebundle(t, in, bep.CacheTestEntries), rebundle(t, in, bep.CacheEverything)
			if _, err := bep.ReadArtifact(tests.Results); err != nil {
				t.Fatalf("the results of the test entries' scope do not validate: %v", err)
			}
			requireFiles(t, "the results of the test entries' scope", listFiles(t, tests.Results), listFiles(t, every.Results))
			requireFiles(t, "the cache directory of every entry's scope", payload(t, every.Cache), listFiles(t, in.DiskCache))
			log := readLog(t, in.ExecLog)
			want := wantPayload(t, in.DiskCache, testEntriesOf(t, log, in.DiskCache))
			got := payload(t, tests.Cache)
			requireFiles(t, "the cache directory of the test entries' scope", got, want)

			var build []string
			var own, xml int
			for i := range log.Spawns {
				s := &log.Spawns[i]
				if s.CacheHit || s.Digest == nil {
					continue
				}
				e := entryPath(s.Digest.Hash)
				if s.Mnemonic == execlog.TestRunnerMnemonic {
					if _, ok := got[e]; ok && s.IsTestXMLGeneration() {
						xml++
					} else if ok {
						own++
					}
					continue
				}
				// Each build entry the disk cache holds, and each blob it alone names, are what
				// the scope leaves out.
				build = append(build, s.Mnemonic)
				leftOut := 0
				for _, b := range namedBlobs(t, in.DiskCache, e) {
					if _, ok := want[b]; !ok {
						leftOut++
					}
				}
				if leftOut == 0 {
					t.Errorf("the %s entry %s names no blob that no test entry names", s.Mnemonic, e)
				}
			}
			if !slices.Equal(build, c.build) {
				t.Errorf("the invocation executed the build actions %v, want %v", build, c.build)
			}
			if xml == 0 || (own == 0) != c.failed {
				t.Errorf("the test entries' scope took %d entries of tests' own actions and %d of test.xml generations (a failed test: %v)", own, xml, c.failed)
			}
		})
	}
}

// outputDirectory and digestMessage are an ActionResult's OutputDirectory and a Digest, in the
// field numbers of remote_execution.proto.
func outputDirectory(path string, tree, root bucket.Digest) []byte {
	b := protowire.AppendTag(nil, 1, protowire.BytesType)
	b = protowire.AppendString(b, path)
	b = protowire.AppendTag(b, 3, protowire.BytesType)
	b = protowire.AppendBytes(b, digestMessage(tree))
	b = protowire.AppendTag(b, 5, protowire.BytesType)
	return protowire.AppendBytes(b, digestMessage(root))
}

func digestMessage(d bucket.Digest) []byte {
	b := protowire.AppendTag(nil, 1, protowire.BytesType)
	b = protowire.AppendString(b, d.Hash)
	b = protowire.AppendTag(b, 2, protowire.VarintType)
	return protowire.AppendVarint(b, uint64(d.SizeBytes))
}

// The scope CacheTestEntries takes each blob a test entry names: its output files', its standard
// output's, each output directory's Tree and every file of the Tree, and where the entry names
// them a root Directory and a standard error that is not empty. artifacts/executed's
// //:reports_test names output files, a standard output and a Tree of its undeclared outputs; its
// entry is given a second output directory of the same Tree with a root Directory, and a standard
// error, each a blob of the disk cache that no other entry names.
func TestBundleCarriesEachBlobATestEntryNames(t *testing.T) {
	t.Parallel()
	in := stageArtifact(t, "artifacts/executed")
	disk := filepath.Join(t.TempDir(), "disk-cache")
	copyTree(t, in.DiskCache, disk)
	in.DiskCache = disk
	log := readLog(t, in.ExecLog)
	reports := ""
	for i := range log.Spawns {
		if s := &log.Spawns[i]; s.TargetLabel == "//:reports_test" && s.Mnemonic == execlog.TestRunnerMnemonic && !s.IsTestXMLGeneration() && s.Digest != nil {
			reports = entryPath(s.Digest.Hash)
		}
	}
	data, a := readEntry(t, disk, reports)
	if len(a.Files) == 0 || len(a.Directories) != 1 || a.StdoutDigest == nil || a.StdoutDigest.SizeBytes == 0 {
		t.Fatalf("//:reports_test's entry %s holds %+v, want output files, one directory and a standard output", reports, a)
	}
	dir := a.Directories[0]
	tree, err := os.ReadFile(filepath.Join(disk, filepath.FromSlash(blobPath(dir.TreeDigest.Hash))))
	if err != nil {
		t.Fatal(err)
	}
	treeFiles, err := bucket.TreeFiles(tree)
	if err != nil || len(treeFiles) == 0 {
		t.Fatalf("the Tree of %s holds the files %v (%v), want some", dir.Path, treeFiles, err)
	}
	named := map[string]bool{}
	files := listFiles(t, disk)
	for p := range files {
		if strings.HasPrefix(p, "ac/") {
			for _, b := range namedBlobs(t, disk, p) {
				named[b] = true
			}
		}
	}
	var unnamed []bucket.Digest
	for p, blob := range files {
		if strings.HasPrefix(p, "cas/") && !named[p] {
			unnamed = append(unnamed, bucket.Digest{Hash: filepath.Base(p), SizeBytes: int64(len(blob))})
		}
	}
	if len(unnamed) < 2 {
		t.Fatalf("the disk cache holds %d blobs no entry names, and the case needs two", len(unnamed))
	}
	slices.SortFunc(unnamed, func(a, b bucket.Digest) int { return strings.Compare(a.Hash, b.Hash) })
	root, stderr := unnamed[0], unnamed[1]
	data = protowire.AppendTag(data, 3, protowire.BytesType)
	data = protowire.AppendBytes(data, outputDirectory(dir.Path, dir.TreeDigest, root))
	// A second standard error replaces the first, an empty one, as protobuf reads a message.
	data = protowire.AppendTag(data, 8, protowire.BytesType)
	data = protowire.AppendBytes(data, digestMessage(stderr))
	if err := os.WriteFile(filepath.Join(disk, filepath.FromSlash(reports)), data, 0o644); err != nil {
		t.Fatal(err)
	}
	files[reports] = string(data)
	got := payload(t, rebundle(t, in, bep.CacheTestEntries).Cache)
	want := []string{reports, blobPath(a.StdoutDigest.Hash), blobPath(dir.TreeDigest.Hash), blobPath(root.Hash), blobPath(stderr.Hash)}
	for _, f := range a.Files {
		want = append(want, blobPath(f.Digest.Hash))
	}
	for _, d := range treeFiles {
		want = append(want, blobPath(d.Hash))
	}
	for _, p := range want {
		if got[p] != files[p] {
			t.Errorf("the cache directory lacks %s of //:reports_test's entry, or holds other bytes there", p)
		}
	}
}

// An entry the scope CacheTestEntries cannot carry whole is left out, with each blob only it names,
// and the results keep every report, with no error: where the disk cache has no ac/ or no cas/,
// where it holds no entry of a test spawn, or not the Tree, a file of the Tree or another blob an
// entry names (a digest of the empty blob's hash and another size, which is no empty blob, among
// them), where an entry is no ActionResult, and where a test action's digest names a build
// action's entry.
func TestBundleLeavesOutAnEntryItCannotCarryWhole(t *testing.T) {
	t.Parallel()
	in := stage(t, "cold", nil)
	results := listFiles(t, rebundle(t, in, bep.CacheEverything).Results)
	log := readLog(t, in.ExecLog)
	entries := testEntriesOf(t, log, in.DiskCache)
	entry := func(label, mnemonic string, xml bool) string {
		for i := range log.Spawns {
			if s := &log.Spawns[i]; s.TargetLabel == label && s.Mnemonic == mnemonic && s.IsTestXMLGeneration() == xml && s.Digest != nil {
				return entryPath(s.Digest.Hash)
			}
		}
		t.Fatalf("the cold log has no %s spawn of %s", mnemonic, label)
		return ""
	}
	pass, passXML := entry("//:pass_test", execlog.TestRunnerMnemonic, false), entry("//:pass_test", execlog.TestRunnerMnemonic, true)
	reports, ext := entry("//:reports_test", execlog.TestRunnerMnemonic, false), entry("@@ext+//:ext_test", execlog.TestRunnerMnemonic, false)
	gen := entry("//:gen", "Genrule", false)
	_, reportsEntry := readEntry(t, in.DiskCache, reports)
	tree := reportsEntry.Directories[0].TreeDigest.Hash
	treeData, err := os.ReadFile(filepath.Join(in.DiskCache, filepath.FromSlash(blobPath(tree))))
	if err != nil {
		t.Fatal(err)
	}
	treeFiles, err := bucket.TreeFiles(treeData)
	if err != nil || len(treeFiles) == 0 {
		t.Fatalf("the Tree of //:reports_test holds %v (%v)", treeFiles, err)
	}
	remove := func(paths ...string) func(*testing.T, string) {
		return func(t *testing.T, disk string) {
			for _, p := range paths {
				if err := os.RemoveAll(filepath.Join(disk, filepath.FromSlash(p))); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	write := func(path string, data func(t *testing.T, disk string) []byte) func(*testing.T, string) {
		return func(t *testing.T, disk string) {
			if err := os.WriteFile(filepath.Join(disk, filepath.FromSlash(path)), data(t, disk), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, c := range []struct {
		name string
		edit func(t *testing.T, disk string)
		// out are the entries the scope leaves out.
		out []string
	}{
		{"a disk cache with neither ac nor cas", remove("ac", "cas"), entries},
		{"a disk cache with no cas", remove("cas"), entries},
		{"a disk cache with no ac", remove("ac"), entries},
		{"a test spawn whose entry the disk cache lacks", remove(reports), []string{reports}},
		{"an entry whose Tree the disk cache lacks", remove(blobPath(tree)), []string{reports}},
		{"an entry whose Tree's file the disk cache lacks", remove(blobPath(treeFiles[0].Hash)), []string{reports}},
		{"an entry that names the empty blob's hash with another size", write(passXML, func(t *testing.T, disk string) []byte {
			data, _ := readEntry(t, disk, passXML)
			data = protowire.AppendTag(data, 8, protowire.BytesType)
			return protowire.AppendBytes(data, digestMessage(bucket.Digest{Hash: execlog.EmptySHA256, SizeBytes: 1}))
		}), []string{passXML}},
		{"an entry that is no ActionResult", write(ext, func(*testing.T, string) []byte {
			// output_files of five bytes, cut after one.
			return []byte{0x12, 0x05, 0x00}
		}), []string{ext}},
		{"a build action's entry under a test action's digest", write(pass, func(t *testing.T, disk string) []byte {
			data, _ := readEntry(t, disk, gen)
			return data
		}), []string{pass}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			disk := filepath.Join(t.TempDir(), "disk-cache")
			copyTree(t, in.DiskCache, disk)
			c.edit(t, disk)
			edited := in
			edited.DiskCache = disk
			out := rebundle(t, edited, bep.CacheTestEntries)
			requireFiles(t, "the results", listFiles(t, out.Results), results)
			kept := slices.DeleteFunc(slices.Clone(entries), func(e string) bool { return slices.Contains(c.out, e) })
			requireFiles(t, "the cache directory", payload(t, out.Cache), wantPayload(t, disk, kept))
		})
	}
}

// The scope CacheTestEntries takes no entry an earlier invocation left in the job's disk cache:
// none a cached spawn read from it (disk-hit's, and the audit's test.xml generations'), none of a
// spawn with no action digest (the audit's tests, and artifacts/audit's, which had no disk cache
// at all), and none no spawn of the invocation's log names. The scope CacheEverything takes the
// disk cache whole, and the results are the same in both.
func TestBundleTakesNoEntryOfAnotherInvocation(t *testing.T) {
	t.Parallel()
	cold := filepath.Join(shapeDir("cold"), "disk-cache")
	// The cold run's disk cache with the entries and blobs of two other invocations of capture-ws.
	merged := filepath.Join(t.TempDir(), "disk-cache")
	for _, src := range []string{cold, filepath.Join("..", "testdata", "artifacts", "sharded", "cache", "bazel-new"), filepath.Join("..", "testdata", "uploads", "staging", "cache", "bazel-new")} {
		copyTree(t, src, merged)
	}
	shape := func(name, disk string) func(*testing.T) bep.BundleInput {
		return func(t *testing.T) bep.BundleInput {
			in := stage(t, name, nil)
			in.DiskCache = disk
			return in
		}
	}
	for _, c := range []struct {
		name  string
		stage func(*testing.T) bep.BundleInput
	}{
		{"disk-hit", shape("disk-hit", cold)},
		{"audit", shape("audit", cold)},
		{"artifacts-audit", func(t *testing.T) bep.BundleInput { return stageArtifact(t, "artifacts/audit") }},
		{"cold over other invocations' entries", shape("cold", merged)},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			in := c.stage(t)
			tests, every := rebundle(t, in, bep.CacheTestEntries), rebundle(t, in, bep.CacheEverything)
			requireFiles(t, "the results of the test entries' scope", listFiles(t, tests.Results), listFiles(t, every.Results))
			disk := cacheFiles(t, in.DiskCache)
			requireFiles(t, "the cache directory of every entry's scope", payload(t, every.Cache), disk)
			log := readLog(t, in.ExecLog)
			requireFiles(t, "the cache directory of the test entries' scope", payload(t, tests.Cache), wantPayload(t, in.DiskCache, testEntriesOf(t, log, in.DiskCache)))
			// Each case's disk cache, but the one the uncached audit had none of, holds an entry
			// no executed spawn of the log has the digest of, for the scope to leave out.
			executed := map[string]bool{}
			for i := range log.Spawns {
				if s := &log.Spawns[i]; !s.CacheHit && s.Digest != nil {
					executed[entryPath(s.Digest.Hash)] = true
				}
			}
			other := 0
			for p := range disk {
				if strings.HasPrefix(p, "ac/") && !executed[p] {
					other++
				}
			}
			if (other == 0) != (len(disk) == 0) {
				t.Errorf("the disk cache holds %d entries no executed spawn names, and %d files", other, len(disk))
			}
		})
	}
}

// These are mutations of captured invocations, not new native captures.
// A is pass_test; B is hello's link; C is the external test's unexecuted entry.
// X is B's output, planted before collection 1 but named by no spawn there.
func TestBundleFullScopeTakesEachNewOrChangedFileOnce(t *testing.T) {
	t.Parallel()
	first := stage(t, "cold", nil)
	disk := filepath.Join(t.TempDir(), "disk-cache")
	copyTree(t, first.DiskCache, disk)
	first.DiskCache = disk
	second := stageArtifact(t, "uploads/staging")
	markBundleTestsServed(t, second.ExecLog)
	third := stage(t, "cold", nil)
	log := readLog(t, first.ExecLog)
	entries := testEntriesOf(t, log, disk)
	a, c, reports := "", "", ""
	for _, s := range log.Spawns {
		if s.Digest != nil && !s.IsTestXMLGeneration() {
			switch s.TargetLabel {
			case "//:pass_test":
				a = entryPath(s.Digest.Hash)
			case "@@ext+//:ext_test":
				c = entryPath(s.Digest.Hash)
			case "//:reports_test":
				reports = entryPath(s.Digest.Hash)
			}
		}
	}
	if a == "" || c == "" {
		t.Fatal("the cold population lacks A or C")
	}
	// Add a root Directory and stderr, using real orphan CAS bytes.
	// Invocation 3 must repeat those too, along with files, stdout, Trees and Tree files.
	referenced := map[string]bool{}
	for _, e := range entries {
		for _, p := range namedBlobs(t, disk, e) {
			referenced[p] = true
		}
	}
	var extra []bucket.Digest
	coldFiles := cacheFiles(t, disk)
	for _, p := range slices.Sorted(maps.Keys(coldFiles)) {
		if strings.HasPrefix(p, "cas/") && !referenced[p] {
			extra = append(extra, bucket.Digest{Hash: filepath.Base(p), SizeBytes: int64(len(coldFiles[p]))})
		}
	}
	if len(extra) < 2 {
		t.Fatal("no orphan CAS bytes for the root and stderr controls")
	}
	data, result := readEntry(t, disk, reports)
	data = protowire.AppendTag(data, 3, protowire.BytesType)
	data = protowire.AppendBytes(data, outputDirectory("extra-directory", result.Directories[0].TreeDigest, extra[0]))
	data = protowire.AppendTag(data, 8, protowire.BytesType)
	data = protowire.AppendBytes(data, digestMessage(extra[1]))
	writeCacheFile(t, disk, reports, string(data))
	staging := cacheFiles(t, second.DiskCache)
	var b, x, missing string
	for _, s := range readLog(t, second.ExecLog).Spawns {
		if s.Mnemonic == "CppLink" {
			b = entryPath(s.Digest.Hash)
			x = namedBlobs(t, second.DiskCache, b)[0]
		}
		if s.Mnemonic == "CppCompile" {
			missing = namedBlobs(t, second.DiskCache, entryPath(s.Digest.Hash))[0]
		}
	}
	if b == "" || x == "" || missing == "" {
		t.Fatal("the staging population lacks B, X or the missing-blob control")
	}
	for _, e := range append(entries, entryPath(log.Spawns[0].Digest.Hash)) {
		if slices.Contains(namedBlobs(t, disk, e), x) {
			t.Fatalf("X is already named by invocation 1's %s", e)
		}
	}
	writeCacheFile(t, disk, x, staging[x])
	u := blobPath(strings.Repeat("ab", 32))
	changedCAS := ""
	named := map[string]bool{}
	for p := range cacheFiles(t, disk) {
		if strings.HasPrefix(p, "ac/") {
			for _, blob := range namedBlobs(t, disk, p) {
				named[blob] = true
			}
		}
	}
	for _, p := range slices.Sorted(maps.Keys(cacheFiles(t, disk))) {
		if strings.HasPrefix(p, "cas/") && p != x && !named[p] {
			changedCAS = p
			break
		}
	}
	if changedCAS == "" {
		t.Fatal("the cold disk has no unnamed CAS size-change control")
	}
	reconstructed := map[string]string{}
	var snapshots, payloads []map[string]string
	for i, in := range []bep.BundleInput{first, second, third} {
		if i == 1 {
			// Only build entries change: A and its XML generation were served.
			for p, data := range staging {
				if strings.HasPrefix(p, "ac/") && slices.Contains(entries, p) {
					continue
				}
				if p != missing {
					writeCacheFile(t, disk, p, data)
				}
			}
			other := stageArtifact(t, "artifacts/executed")
			writeCacheFile(t, disk, c, cacheFiles(t, other.DiskCache)[c])
			writeCacheFile(t, disk, u, "unnamed blob U\n")
			writeCacheFile(t, disk, changedCAS, cacheFiles(t, disk)[changedCAS]+"\x00")
		}
		out := t.TempDir()
		in.DiskCache, in.Results, in.Cache = disk, filepath.Join(out, "results"), filepath.Join(out, "cache")
		snapshot := cacheFiles(t, disk)
		if _, err := bep.Bundle(in); err != nil {
			t.Fatal(err)
		}
		got := payload(t, in.Cache)
		snapshots, payloads = append(snapshots, snapshot), append(payloads, got)
		maps.Copy(reconstructed, got)
		requireFiles(t, fmt.Sprintf("reconstructed snapshot %d", i+1), reconstructed, snapshot)
		if i == 0 {
			requireFiles(t, "the first whole payload", got, snapshot)
		}
		if _, err := os.Stat(disk + ".collected.json"); err != nil {
			t.Errorf("collection %d did not keep its common record beside the disk cache: %v", i+1, err)
		}
	}
	for p, data := range snapshots[0] {
		if _, ok := payloads[1][p]; ok && snapshots[1][p] == data && p != x {
			t.Errorf("payload 2 repeats unchanged %s", p)
		}
	}
	for _, p := range []string{b, x, c, u, changedCAS} {
		if got, ok := payloads[1][p]; !ok || got != snapshots[1][p] {
			t.Errorf("payload 2 lacks the bytes of %s", p)
		}
	}
	if _, ok := payloads[1][a]; ok {
		t.Error("payload 2 repeats A's served entry")
	}
	if _, ok := payloads[1][missing]; ok {
		t.Error("payload 2 invented the absent closure blob")
	}
	var executed []string
	for _, s := range readLog(t, third.ExecLog).Spawns {
		if !s.CacheHit && s.Digest != nil {
			executed = append(executed, entryPath(s.Digest.Hash))
		}
	}
	requireFiles(t, "payload 3's complete executed closure", payloads[2], wantPayload(t, disk, executed))
}

func TestBundleFullScopeRecordMissingOrUnreadable(t *testing.T) {
	t.Parallel()
	t.Run("missing record", func(t *testing.T) {
		in := stage(t, "cold", nil)
		first := rebundle(t, in, bep.CacheEverything)
		record := first.DiskCache + ".collected.json"
		if err := os.Remove(record); err != nil {
			t.Fatal(err)
		}
		out := t.TempDir()
		first.Results, first.Cache = filepath.Join(out, "results"), filepath.Join(out, "cache")
		if _, err := bep.Bundle(first); err != nil {
			t.Fatal(err)
		}
		requireFiles(t, "missing record's whole copy", payload(t, first.Cache), cacheFiles(t, first.DiskCache))
	})
	for _, data := range []string{"not JSON\n", "null\n", "{}\n"} {
		t.Run(strings.TrimSpace(data), func(t *testing.T) {
			in := stage(t, "cold", nil)
			record := in.DiskCache + ".collected.json"
			if err := os.WriteFile(record, []byte(data), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := bep.Bundle(in)
			if err == nil || !strings.Contains(err.Error(), "collection record") || !strings.Contains(err.Error(), record) {
				t.Errorf("Bundle: %v, want a specific collection-record error", err)
			}
			got, err := os.ReadFile(record)
			if err != nil || string(got) != data {
				t.Errorf("unreadable record changed: %q (%v)", got, err)
			}
			requireBundleReportsMatchSource(t, in)
		})
	}
	t.Run("record is a directory", func(t *testing.T) {
		in := stage(t, "cold", nil)
		record := in.DiskCache + ".collected.json"
		if err := os.Mkdir(record, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := bep.Bundle(in); err == nil || !strings.Contains(err.Error(), "collection record") {
			t.Errorf("Bundle: %v, want a collection-record error", err)
		}
		if st, err := os.Stat(record); err != nil || !st.IsDir() {
			t.Errorf("record directory changed: %v", err)
		}
		requireBundleReportsMatchSource(t, in)
	})
}

func TestBundleCacheFailureKeepsValidatedResults(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"cache output", "cache payload"} {
		t.Run(fault, func(t *testing.T) {
			in := stage(t, "cold", nil)
			var before []byte
			if fault == "cache output" {
				if err := os.MkdirAll(in.Cache, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(in.Cache, "occupied"), []byte("keep\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			} else {
				// Keep the Unix socket path below its platform limit.
				parent, err := os.MkdirTemp("", "bundle-cache-")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { os.RemoveAll(parent) })
				disk := filepath.Join(parent, "disk-cache")
				copyTree(t, in.DiskCache, disk)
				in.DiskCache = disk
				first := in
				out := t.TempDir()
				first.Results, first.Cache = filepath.Join(out, "results"), filepath.Join(out, "cache")
				if _, err := bep.Bundle(first); err != nil {
					t.Fatal(err)
				}
				before, err = os.ReadFile(in.DiskCache + ".collected.json")
				if err != nil {
					t.Fatal(err)
				}
				// A socket faults the cache walk after output preparation, independently of
				// permissions and of results collection.
				listener, err := net.Listen("unix", filepath.Join(in.DiskCache, "cas", "socket"))
				if err != nil {
					t.Fatal(err)
				}
				defer listener.Close()
			}
			if _, err := bep.Bundle(in); err == nil || !strings.Contains(err.Error(), "cache collection") {
				t.Errorf("Bundle: %v, want a cache collection error", err)
			}
			requireBundleReportsMatchSource(t, in)
			if before != nil {
				after, err := os.ReadFile(in.DiskCache + ".collected.json")
				if err != nil || !bytes.Equal(before, after) {
					t.Errorf("failed cache collection advanced its record (%v)", err)
				}
			}
		})
	}
}

func requireBundleReportsMatchSource(t *testing.T, in bep.BundleInput) {
	t.Helper()
	want, err := bep.ReadFile(in.BEP)
	if err != nil {
		t.Fatal(err)
	}
	a, err := bep.ReadArtifact(in.Results)
	if err != nil {
		t.Fatalf("cache failure lost validated results: %v", err)
	}
	if a.Manifest.Origin.BazelUUID != want.Started.UUID || !reflect.DeepEqual(a.Stream.TestResults, want.TestResults) {
		t.Errorf("retained native results:\n%+v\nwant source invocation %s:\n%+v", a.Stream.TestResults, want.Started.UUID, want.TestResults)
	}
	for _, r := range want.TestResults {
		for i, ref := range r.Outputs {
			if ref.Kind != bep.FileURI {
				t.Fatalf("source %s report %d is not the fixture's file URI: %+v", r.ID.Label, i, ref)
			}
			source := strings.TrimPrefix(ref.URI, "file://")
			expected, err := os.ReadFile(source)
			if err != nil {
				t.Fatal(err)
			}
			got, err := a.ReadReport(r, i)
			if err != nil || !bytes.Equal(got, expected) {
				t.Errorf("retained %s result %+v report %d differs from source %s: %v", r.ID.Label, r.ID, i, source, err)
			}
		}
	}
}

func writeCacheFile(t *testing.T, disk, rel, data string) {
	t.Helper()
	p := filepath.Join(disk, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

// markBundleTestsServed changes only the execution state of the staging capture's test
// spawns. Its build spawns still execute; the same test digests exist in the cold cache.
func markBundleTestsServed(t *testing.T, logPath string) {
	t.Helper()
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := dec.DecodeAll(data, nil)
	dec.Close()
	if err != nil {
		t.Fatal(err)
	}
	var out []byte
	marked := 0
	for len(raw) > 0 {
		entry, n := protowire.ConsumeBytes(raw)
		if n < 0 {
			t.Fatal(protowire.ParseError(n))
		}
		raw = raw[n:]
		var rewritten []byte
		for len(entry) > 0 {
			num, typ, tag := protowire.ConsumeTag(entry)
			n := protowire.ConsumeFieldValue(num, typ, entry[tag:])
			if n < 0 {
				t.Fatal(protowire.ParseError(n))
			}
			field := entry[:tag+n]
			if num == 7 && typ == protowire.BytesType {
				spawn, _ := protowire.ConsumeBytes(entry[tag:])
				if bytes.Contains(spawn, []byte(execlog.TestRunnerMnemonic)) {
					spawn = protowire.AppendTag(slices.Clone(spawn), 12, protowire.VarintType)
					spawn = protowire.AppendVarint(spawn, 1)
					spawn = protowire.AppendTag(spawn, 11, protowire.BytesType)
					spawn = protowire.AppendString(spawn, "disk cache hit")
					field = protowire.AppendBytes(protowire.AppendTag(nil, 7, protowire.BytesType), spawn)
					marked++
				}
			}
			rewritten = append(rewritten, field...)
			entry = entry[tag+n:]
		}
		out = protowire.AppendBytes(out, rewritten)
	}
	if marked != 2 {
		t.Fatalf("marked %d staging test spawns, want 2", marked)
	}
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	if err := os.WriteFile(logPath, enc.EncodeAll(out, nil), 0o644); err != nil {
		t.Fatal(err)
	}
}
