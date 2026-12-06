package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/sjawhar/legion/tools/bazelci/bucket"
)

// The upload's refusals of what a run's own code controls: the run's ref, the action digests its
// compact log names, the sizes and counts its artifacts claim, and the text it prints.

// GitHub names a run of a tag by the tag's name, so a pushed run of a tag named main reads as a
// run on main. Its head commit is no commit of refs/heads/main, so the upload writes nothing of it,
// names it in a warning and succeeds; a run on main whose head commit is one of main's takes every
// entry, build actions' among them.
func TestUploadRefusesARunOfATagNamedMain(t *testing.T) {
	gen := executedDigest(t, uploads, "build", "//:gen", "Genrule")
	t.Run("tag", func(t *testing.T) {
		h := newHarness(t)
		h.gh.addRun(runSpec{id: 801, event: "push", branch: "main", sha: strings.Repeat("7", 40), attempts: oneAttempt("success")})
		h.gh.addPair(801, stage(t, uploads, "build", 801, 1), t0.Add(10*time.Minute))
		h.upload(801, 1, "workflow_run").require(t, 0,
			"::warning::upload of run 801 attempt 1: run 801 is a push run named for main, and its head commit "+strings.Repeat("7", 40)+" is no commit of refs/heads/main (GitHub compares it as diverged with main): nothing written")
		h.requireNoRequest()
		if got := h.gh.Downloads(); len(got) != 0 {
			t.Errorf("the upload of a tag's run downloaded %v", got)
		}
	})
	t.Run("main", func(t *testing.T) {
		h := newHarness(t)
		h.gh.addRun(runSpec{id: 802, event: "push", branch: "main", sha: strings.Repeat("8", 40), attempts: oneAttempt("success")})
		h.gh.addMainCommit(strings.Repeat("8", 40))
		s := stage(t, uploads, "build", 802, 1)
		h.gh.addPair(802, s, t0.Add(10*time.Minute))
		h.upload(802, 1, "workflow_run").require(t, 0, "(a run on main)", "takes every first-attempt entry")
		h.requirePass(bucket.Shared.AC(gen), cacheEntry(t, s.cache, "ac", gen))
		compared := slices.ContainsFunc(h.gh.Requests(), func(r string) bool {
			return strings.HasPrefix(r, "/repos/"+testRepo+"/compare/refs/heads/main..."+strings.Repeat("8", 40))
		})
		if !compared {
			t.Errorf("the upload of a run on main read no compare of its head commit with refs/heads/main: %v", h.gh.Requests())
		}
	})
}

// forgeDigest rewrites the compact log of a staged results artifact so that the spawn whose action
// digest is from names to instead, a string of the same length, so the log still parses.
func forgeDigest(t *testing.T, results, from, to string) {
	t.Helper()
	if len(from) != len(to) {
		t.Fatalf("the forged digest %q is not as long as %q", to, from)
	}
	path := filepath.Join(results, "execution-log.binpb.zst")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	dec, err := zstd.NewReader(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	raw, err := dec.DecodeAll(data, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte(from)) {
		t.Fatalf("the compact log names no digest %s", from)
	}
	raw = bytes.ReplaceAll(raw, []byte(from), []byte(to))
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, enc.EncodeAll(raw, nil), 0o644); err != nil {
		t.Fatal(err)
	}
}

// An action digest comes from the run's own compact log: one that is no lower-case hex SHA-256,
// here a path that climbs out of the payload, is refused as a problem of its artifact, before it
// names a file, an object or an index row. The upload writes nothing of the pair, names it in a
// warning and succeeds.
func TestUploadRefusesADigestThatIsNoSHA256(t *testing.T) {
	h := newHarness(t)
	h.gh.addRun(runSpec{id: 811, event: "merge_group", branch: "gh-readonly-queue/main/pr-30-" + strings.Repeat("a", 40), attempts: oneAttempt("success")})
	s := stage(t, uploads, "build", 811, 1)
	forged := strings.Repeat("../", 21) + "x"
	forgeDigest(t, s.results, digestOf(t, uploads, "build", "//:pass_test"), forged)
	h.gh.addPair(811, s, t0.Add(10*time.Minute))
	h.upload(811, 1, "workflow_run").require(t, 0,
		"::warning::upload of run 811 attempt 1: the results artifact "+s.resultsName(),
		fmt.Sprintf("names the action digest %q, which is no lower-case hex SHA-256", forged))
	for _, name := range h.fake.Names() {
		if strings.Contains(name, "..") {
			t.Errorf("the bucket holds %s, named by the forged digest", name)
		}
	}
	for _, w := range h.fake.Writes() {
		if w.Kind != bucket.KindMarker {
			t.Errorf("the upload wrote %s (%s) of a pair it refused", w.Name, w.Kind)
		}
	}
	if slices.Contains(h.gh.Downloads(), s.cacheName()) {
		t.Errorf("the upload downloaded the cache artifact of a results artifact it refused")
	}
}

// zipWith is a zip archive of dir's files and of the members more given, each written raw: its
// header claims the size given, whatever few bytes it holds, as an archive a run made can claim.
func zipWith(t *testing.T, dir string, claims map[string]uint64) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := copyZip(t, &buf, dir)
	data := []byte("a few bytes")
	for _, name := range slices.Sorted(maps.Keys(claims)) {
		w, err := zw.CreateRaw(&zip.FileHeader{
			Name: name, Method: zip.Store, CRC32: crc32.ChecksumIEEE(data),
			CompressedSize64: uint64(len(data)), UncompressedSize64: claims[name],
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// copyZip is a zip writer into buf that holds dir's files, as zipDir writes them.
func copyZip(t *testing.T, buf *bytes.Buffer, dir string) *zip.Writer {
	t.Helper()
	src := zipDir(t, dir)
	r, err := zip.NewReader(bytes.NewReader(src), int64(len(src)))
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(buf)
	for _, f := range r.File {
		if err := zw.Copy(f); err != nil {
			t.Fatal(err)
		}
	}
	return zw
}

// zipWithFiles is a zip archive of dir's files and of n empty files more, under junk/.
func zipWithFiles(t *testing.T, dir string, n int) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := copyZip(t, &buf, dir)
	for i := range n {
		if _, err := zw.CreateHeader(&zip.FileHeader{Name: fmt.Sprintf("junk/%06d", i), Method: zip.Store}); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// requireNoWriteOf fails where the upload wrote any object of the kinds given.
func (h *harness) requireNoWriteOf(kinds ...bucket.Kind) {
	h.t.Helper()
	for _, w := range h.fake.Writes() {
		if slices.Contains(kinds, w.Kind) {
			h.t.Errorf("the upload wrote %s (%s)", w.Name, w.Kind)
		}
	}
}

// A run's cache artifacts that GitHub lists as archives of more than 20 GiB are refused before
// any of them is downloaded: no blob or pass of the run is written, its results' failure records
// and rows are, and the upload names the refusal in a warning and succeeds.
func TestUploadRefusesARunsCacheArtifactsOverTheBoundFromTheListing(t *testing.T) {
	h := newHarness(t)
	h.gh.addRun(runSpec{id: 821, event: "merge_group", branch: "gh-readonly-queue/main/pr-31-" + strings.Repeat("b", 40), attempts: oneAttempt("failure")})
	s := stage(t, uploads, "flip-fail", 821, 1)
	h.gh.addPair(821, s, t0.Add(10*time.Minute))
	h.gh.listSize(s.cacheName(), 21<<30)
	h.upload(821, 1, "workflow_run").require(t, 0, "::warning::upload of run 821 attempt 1: the run's 1 cache artifacts are archives of 22548578304 bytes, over the 21474836480 a run's blobs may hold")
	if slices.Contains(h.gh.Downloads(), s.cacheName()) {
		t.Errorf("the upload downloaded a cache artifact of a run over the bound")
	}
	h.requireNoWriteOf(bucket.KindPass, bucket.KindBlob)
	h.requireFailure(bucket.Shared.AC(digestOf(t, uploads, "flip-fail", "//:flaky_test")))
}

// A cache archive whose headers claim more than 20 GiB of entries and blobs, though GitHub lists a
// small archive, is refused before it is extracted: no blob or pass of the run is written, and its
// results' failure records and rows are.
func TestUploadRefusesARunsCacheArtifactsOverTheBoundFromTheHeaders(t *testing.T) {
	h := newHarness(t)
	h.gh.addRun(runSpec{id: 822, event: "merge_group", branch: "gh-readonly-queue/main/pr-32-" + strings.Repeat("c", 40), attempts: oneAttempt("success")})
	s := stage(t, artifacts, "executed", 822, 1)
	h.gh.addArtifact(822, s.resultsName(), t0.Add(10*time.Minute), s.results)
	blob := strings.Repeat("ab", 32)
	h.gh.addArchive(822, s.cacheName(), t0.Add(10*time.Minute), zipWith(t, s.cache, map[string]uint64{"bazel-new/cas/ab/" + blob: 21 << 30}))
	h.upload(822, 1, "workflow_run").require(t, 0, "::warning::upload of run 822 attempt 1: the run's cache artifacts hold more than the 21474836480 bytes of entries and blobs a run may bring, "+s.cacheName())
	h.requireNoWriteOf(bucket.KindPass, bucket.KindBlob)
	if len(rowsOf(t, h, bucket.Shared, digestOf(t, artifacts, "executed", "//:pass_test"))) != 1 {
		t.Errorf("the results' index row was not written")
	}
}

// A results artifact that GitHub lists as an archive of more than 2 GiB is refused before it is
// downloaded, and so is its cache artifact: nothing of the pair is written, and the upload names it
// in a warning and succeeds.
func TestUploadRefusesAResultsArtifactOverTheBoundFromTheListing(t *testing.T) {
	h := newHarness(t)
	h.gh.addRun(runSpec{id: 831, event: "merge_group", branch: "gh-readonly-queue/main/pr-33-" + strings.Repeat("d", 40), attempts: oneAttempt("failure")})
	s := stage(t, uploads, "flip-fail", 831, 1)
	h.gh.addPair(831, s, t0.Add(10*time.Minute))
	h.gh.listSize(s.resultsName(), 3<<30)
	h.upload(831, 1, "workflow_run").require(t, 0, "::warning::upload of run 831 attempt 1: the results artifact "+s.resultsName(), "is an archive of 3221225472 bytes, over the 2147483648 a results artifact may hold")
	if got := h.gh.Downloads(); len(got) != 0 {
		t.Errorf("the upload downloaded %v of a pair it refused", got)
	}
	h.requireNoWriteOf(bucket.KindFailure, bucket.KindPass, bucket.KindBlob, bucket.KindRow)
}

// A results archive whose headers claim more than 2 GiB of files, or that holds more than 50,000
// files, is refused before any file of it is written: nothing of the pair is written, and the
// upload names it in a warning and succeeds.
func TestUploadBoundsTheResultsExtraction(t *testing.T) {
	for _, c := range []struct {
		name    string
		archive func(t *testing.T, dir string) []byte
		why     string
	}{
		{"bytes", func(t *testing.T, dir string) []byte {
			return zipWith(t, dir, map[string]uint64{"testlogs/huge.bin": 3 << 30})
		}, "the archive's files hold more than the 2147483648 bytes an artifact may hold"},
		{"files", func(t *testing.T, dir string) []byte { return zipWithFiles(t, dir, maxResultsFiles) }, "the archive holds more than the 50000 files an artifact may hold"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			h.gh.addRun(runSpec{id: 841, event: "merge_group", branch: "gh-readonly-queue/main/pr-34-" + strings.Repeat("e", 40), attempts: oneAttempt("failure")})
			s := stage(t, uploads, "flip-fail", 841, 1)
			h.gh.addArchive(841, s.resultsName(), t0.Add(10*time.Minute), c.archive(t, s.results))
			h.gh.addArtifact(841, s.cacheName(), t0.Add(10*time.Minute), s.cache)
			h.upload(841, 1, "workflow_run").require(t, 0, "::warning::upload of run 841 attempt 1: the results artifact "+s.resultsName(), c.why)
			h.requireNoWriteOf(bucket.KindFailure, bucket.KindPass, bucket.KindBlob, bucket.KindRow)
		})
	}
}

// rehash records the copied file rel of a staged results artifact anew in its manifest: each
// member and report at that path takes the file's SHA-256 and length.
func rehash(t *testing.T, results, rel string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(results, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	path := filepath.Join(results, "manifest.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	found := 0
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			if v["path"] == rel {
				v["sha256"], v["bytes"] = hex.EncodeToString(sum[:]), float64(len(data))
				found++
			}
			for _, child := range v {
				walk(child)
			}
		case []any:
			for _, child := range v {
				walk(child)
			}
		}
	}
	walk(m)
	if found == 0 {
		t.Fatalf("the manifest names no %s", rel)
	}
	if raw, err = json.MarshalIndent(m, "", "  "); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

// Text the run controls prints on one line of the job's log, where a line that starts with :: is
// a workflow command: a Playwright row's title that holds a newline and ::error:: prints with the
// newline escaped, and no line of the output starts with the forged command.
func TestUploadPrintsTheRunsTextOnOneLine(t *testing.T) {
	h := newHarness(t)
	h.gh.addRun(runSpec{id: 851, event: "merge_group", branch: "gh-readonly-queue/main/pr-35-" + strings.Repeat("f", 40), attempts: oneAttempt("success")})
	s := stage(t, uploads, "browser-retry", 851, 1)
	report := "testlogs/d000001/test.outputs/playwright-report.json"
	file := filepath.Join(s.results, filepath.FromSlash(report))
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	title := `"passes once its marker exists"`
	if !bytes.Contains(data, []byte(title)) {
		t.Fatalf("the report holds no row titled %s", title)
	}
	data = bytes.ReplaceAll(data, []byte(title), []byte(`"passes once\n::error::forged by the run"`))
	if err := os.WriteFile(file, data, 0o644); err != nil {
		t.Fatal(err)
	}
	rehash(t, s.results, report)
	h.gh.addPair(851, s, t0.Add(10*time.Minute))
	r := h.upload(851, 1, "workflow_run")
	r.require(t, 0, `passes once\n::error::forged by the run (failed on try 1)`)
	for _, line := range strings.Split(r.out, "\n") {
		if strings.HasPrefix(line, "::error::") {
			t.Errorf("a line of the output is a workflow command the run wrote: %q", line)
		}
	}
	h.requireFailure(bucket.Shared.AC(digestOf(t, uploads, "browser-retry", "//:browser_retry_test")))
}
