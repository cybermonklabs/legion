package runner

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

// fakePublisher stores each event it is given, failing the first fail tries.
type fakePublisher struct {
	mu     sync.Mutex
	fail   int
	stored []Event
	tries  int
}

func (f *fakePublisher) Publish(_ context.Context, e Event) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tries++
	if f.fail > 0 {
		f.fail--
		return errors.New("no acknowledgement")
	}
	for _, s := range f.stored {
		if s.SourceEventID() == e.SourceEventID() {
			return nil
		}
	}
	f.stored = append(f.stored, e)
	return nil
}

func (f *fakePublisher) kinds(run string) []EventKind {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []EventKind
	for _, e := range f.stored {
		if e.RunID == run {
			out = append(out, e.Kind)
		}
	}
	return out
}

// archiveEntries reads a run's archive from the spool: each entry's name and bytes.
func archiveEntries(t *testing.T, path string) map[string][]byte {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := zstd.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	out := map[string][]byte{}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		out[h.Name] = data
	}
}

func fileSHA256(t *testing.T, path string) (string, int64) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), int64(len(data))
}

// A run writes one archive of its outputs to the spool, its header first, holding its build
// events, its compact execution log, its evidence, its failed-target file, its selection, the
// part's Go tests, and each test's test.xml and test.log the build events name; the result names
// the archive by its SHA-256 and each output by its REAPI digest.
func TestARunArchivesItsOutputs(t *testing.T) {
	f := newRunFixture(t)
	if err := os.WriteFile(filepath.Join(f.rec, "fail"), []byte("//a:a_test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := f.runner(t, "arm64")
	main := f.origin.tip(t, "main")
	staged := f.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
	result := start(t, r, testRequest("archived", "automation/merge-bot-run", stagingA, 1, staged, main))
	digest, size, ok := strings.Cut(result.Outputs.Digests[ArchiveName], "/")
	if !ok {
		t.Fatalf("the result names no archive: %v", result.Outputs.Digests)
	}
	path := r.archivePath(digest)
	if got, n := fileSHA256(t, path); got != digest || strconv.FormatInt(n, 10) != size {
		t.Fatalf("the spool's archive is %s/%d, the result says %s/%s", got, n, digest, size)
	}
	entries := archiveEntries(t, path)
	var header struct {
		Run, Staging, SHA, Arch string
		Push                    int
	}
	if err := json.Unmarshal(entries["run.json"], &header); err != nil || header.Run != "archived" || header.Arch != "arm64" || header.Staging != stagingA || header.Push != 1 || header.SHA != staged {
		t.Fatalf("the archive's header is %+v (%v), want the run's identity and architecture", header, err)
	}
	for _, name := range []string{"run/leg/ordinary/bep.json", "run/leg/part.txt", "run/leg/go-tests", "run/leg-failed/failed-targets.json", "run/ci-targets/selection.json", "testlogs/a/a_test/test.log", "testlogs/a/a_test/test.xml"} {
		if _, ok := entries[name]; !ok {
			t.Errorf("the archive holds no %s; it holds %d entries", name, len(entries))
		}
	}
	if got := string(entries["run/leg/go-tests"]); got != "//a:a_test\n" {
		t.Errorf("the run's leg/go-tests is %q, want the part's Go test //a:a_test", got)
	}
	keyed := false
	for _, target := range result.Targets {
		keyed = keyed || (target.Label == "//a:a_test" && target.Key == strings.Repeat("a", 64))
	}
	if !keyed {
		t.Errorf("//a:a_test has no Key from bazel-cache keys: %+v", result.Targets)
	}
	for _, name := range []string{"bep.json", "failed-targets.json", "selection.json"} {
		if !strings.Contains(result.Outputs.Digests[name], "/") {
			t.Errorf("the result names no REAPI digest of %s: %v", name, result.Outputs.Digests)
		}
	}
}

// The spool keeps an archive until the bot drops it, whatever its age; above its limit the runner
// refuses new runs, spool_full, and takes them again once an archive is dropped.
func TestTheSpoolRefusesRunsAboveItsLimitUntilAnArchiveIsDropped(t *testing.T) {
	f := newRunFixture(t)
	r := f.runner(t, "arm64")
	main := f.origin.tip(t, "main")
	staged := f.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
	result := start(t, r, testRequest("first", "automation/merge-bot-run", stagingA, 1, staged, main))
	digest, _, _ := strings.Cut(result.Outputs.Digests[ArchiveName], "/")
	r.s.SpoolLimit = 1
	var refusal *APIError
	if _, _, err := r.Start(testRequest("second", "automation/merge-bot-run", stagingC, 1, staged, main)); !errors.As(err, &refusal) || refusal.Status != http.StatusServiceUnavailable || refusal.Code != CodeSpoolFull {
		t.Fatalf("a start above the spool's limit answered %v, want 503 %s", err, CodeSpoolFull)
	}
	if _, err := os.Stat(r.archivePath(digest)); err != nil {
		t.Fatalf("the spool dropped an archive nobody acknowledged: %v", err)
	}
	if err := r.DropArchive(digest); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.Start(testRequest("second", "automation/merge-bot-run", stagingC, 1, staged, main)); err != nil {
		t.Fatalf("the runner refused a run after the spool emptied: %v", err)
	}
	r.wait("second")
}

// What a run the process stopped in left in the spool, its partial archive and the header written
// before that archive's rename, is gone once the runner opens again, and counts toward no limit:
// with the limit at exactly what the spool's one whole archive and its header hold, a start is
// taken. The whole archive and its header stay.
func TestOpeningTheRunnerRemovesWhatAStoppedRunLeftInTheSpool(t *testing.T) {
	f := newRunFixture(t)
	s := testSettings(t, f.origin, f.bazel)
	s.Arch, s.Path, s.Bazelrc = "arm64", f.path, filepath.Join(f.rec, "operator.bazelrc")
	spool := filepath.Join(s.Workdir, "spool")
	if err := os.MkdirAll(spool, 0o700); err != nil {
		t.Fatal(err)
	}
	whole := []byte("a whole archive")
	sum := sha256.Sum256(whole)
	digest, orphan := hex.EncodeToString(sum[:]), strings.Repeat("f", 64)
	kept := map[string][]byte{digest + ".tar.zst": whole, digest + ".json": []byte(`{"digest":"` + digest + `"}`)}
	left := map[string][]byte{".archive-1234": make([]byte, 4096), orphan + ".json": []byte(`{"digest":"` + orphan + `"}`)}
	s.SpoolLimit = 0
	for name, data := range kept {
		s.SpoolLimit += int64(len(data))
		if err := os.WriteFile(filepath.Join(spool, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, data := range left {
		if err := os.WriteFile(filepath.Join(spool, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r := openRunner(t, s)
	for name := range left {
		if _, err := os.Stat(filepath.Join(spool, name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the spool still holds the stopped run's %s: %v", name, err)
		}
	}
	for name := range kept {
		if _, err := os.Stat(filepath.Join(spool, name)); err != nil {
			t.Errorf("opening removed the spool's %s: %v", name, err)
		}
	}
	main := f.origin.tip(t, "main")
	staged := f.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
	if _, _, err := r.Start(testRequest("first", "automation/merge-bot-run", stagingA, 1, staged, main)); err != nil {
		t.Fatalf("a start with the spool at its limit once the leftovers are gone answered %v", err)
	}
	r.wait("first")
}

// The run publishes started once its selection is made, then its finished event; each event goes
// to the stream again after a try the stream did not acknowledge, and a restarted runner publishes
// what the stream still owes.
func TestARunPublishesItsEventsUntilTheStreamStoresThem(t *testing.T) {
	f := newRunFixture(t)
	pub := &fakePublisher{fail: 2}
	s := testSettings(t, f.origin, f.bazel)
	s.Arch, s.Path, s.Bazelrc, s.Events = "arm64", f.path, filepath.Join(f.rec, "operator.bazelrc"), pub
	r := openRunner(t, s)
	main := f.origin.tip(t, "main")
	staged := f.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
	start(t, r, testRequest("evented", "automation/merge-bot-run", stagingA, 1, staged, main))
	deadline := time.Now().Add(30 * time.Second)
	for len(pub.kinds("evented")) < 2 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if got := pub.kinds("evented"); len(got) != 2 || got[0] != EventStarted || got[1] != EventFinished {
		t.Fatalf("the stream stored %v, want started then finished", got)
	}
	for _, e := range pub.stored {
		if e.Repository != "owner/name" || e.StagingID != stagingA || e.Push != 1 || e.SHA != staged || e.Arch != "arm64" || e.OccurredAt.IsZero() {
			t.Errorf("event %s lacks the run's envelope: %+v", e.Kind, e)
		}
	}
	if pub.stored[0].RequestedTargets != 1 || pub.stored[0].SelectionDigest == "" || pub.stored[1].Verdict != Green {
		t.Errorf("the events' own fields are wrong: %+v", pub.stored)
	}
	// A run the volume holds as running when the runner starts ends runner_lost, and its
	// unavailable event reaches the stream.
	r.Close()
	rec, err := r.load("evented")
	if err != nil {
		t.Fatal(err)
	}
	rec.Result.State, rec.Events = StateRunning, nil
	if err := r.save(rec); err != nil {
		t.Fatal(err)
	}
	openRunner(t, s)
	deadline = time.Now().Add(30 * time.Second)
	for len(pub.kinds("evented")) < 3 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if got := pub.kinds("evented"); len(got) != 3 || got[2] != EventUnavailable {
		t.Fatalf("after the restart the stream stored %v, want unavailable last", got)
	}
}

// publicRunner is a runner with one archive in its spool, and its two listeners.
func publicRunner(t *testing.T) (*Runner, string, *httptest.Server, *httptest.Server) {
	t.Helper()
	r := openRunner(t, apiSettings(t))
	data := []byte("the archive's bytes")
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	if err := os.WriteFile(r.archivePath(digest), data, 0o600); err != nil {
		t.Fatal(err)
	}
	h, _ := json.Marshal(header{Run: "run-a", Arch: r.s.Arch, Digest: digest, Size: int64(len(data))})
	if err := os.WriteFile(r.headerPath(digest), h, 0o600); err != nil {
		t.Fatal(err)
	}
	public, private := httptest.NewServer(r.Public()), httptest.NewServer(r.API())
	t.Cleanup(public.Close)
	t.Cleanup(private.Close)
	return r, digest, public, private
}

func get(t *testing.T, method, target string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, body
}

// The public boundary: a signed GET of one archive on the public listener returns its bytes; an
// unsigned request, a missing expires or sig, an expired URL, and a URL whose digest or expiry
// was changed each answer 403; every other method and path on the public listener answers 404 or
// 405 and changes no state, also with a valid signature attached; the private API answers on its
// own listener alone.
func TestThePublicListenerServesSignedArchivesAndNothingElse(t *testing.T) {
	r, digest, public, private := publicRunner(t)
	signed, _, err := r.SignedURL(digest)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(signed)
	if err != nil {
		t.Fatal(err)
	}
	valid := public.URL + u.Path + "?" + u.RawQuery
	if status, body := get(t, http.MethodGet, valid); status != http.StatusOK || string(body) != "the archive's bytes" {
		t.Fatalf("a signed GET answered %d %q, want 200 with the archive", status, body)
	}
	query := u.Query()
	expires, _ := strconv.ParseInt(query.Get("expires"), 10, 64)
	other := strings.Repeat("0", 64)
	for name, target := range map[string]string{
		"unsigned":         public.URL + "/a/" + digest,
		"no expires":       public.URL + "/a/" + digest + "?sig=" + query.Get("sig"),
		"no sig":           public.URL + "/a/" + digest + "?expires=" + query.Get("expires"),
		"expired":          public.URL + "/a/" + digest + "?expires=" + strconv.FormatInt(time.Now().Add(-time.Minute).Unix(), 10) + "&sig=" + r.signature(digest, time.Now().Add(-time.Minute).Unix()),
		"a changed digest": public.URL + "/a/" + other + "?" + u.RawQuery,
		"a changed expiry": public.URL + "/a/" + digest + "?expires=" + strconv.FormatInt(expires+1, 10) + "&sig=" + query.Get("sig"),
		"too far ahead":    public.URL + "/a/" + digest + "?expires=" + strconv.FormatInt(time.Now().Add(2*time.Hour).Unix(), 10) + "&sig=" + r.signature(digest, time.Now().Add(2*time.Hour).Unix()),
	} {
		if status, _ := get(t, http.MethodGet, target); status != http.StatusForbidden {
			t.Errorf("%s: answered %d, want 403", name, status)
		}
	}
	for _, c := range []struct{ method, path string }{
		{http.MethodPost, "/v1/runs"},
		{http.MethodGet, "/v1/runs/run-a"},
		{http.MethodPost, "/v1/archives/" + digest + "/url"},
		{http.MethodDelete, "/v1/archives/" + digest},
		{http.MethodGet, "/v1/health"},
		{http.MethodGet, "/a/"},
		{http.MethodGet, "/"},
		{http.MethodPost, "/a/" + digest},
		{http.MethodDelete, "/a/" + digest},
		{http.MethodPut, "/a/" + digest},
		{http.MethodHead, "/a/" + digest},
	} {
		target := public.URL + c.path + "?" + u.RawQuery
		if status, _ := get(t, c.method, target); status != http.StatusNotFound && status != http.StatusMethodNotAllowed {
			t.Errorf("public %s %s answered %d, want 404 or 405", c.method, c.path, status)
		}
	}
	if _, err := os.Stat(r.archivePath(digest)); err != nil {
		t.Fatalf("a request on the public listener changed the spool: %v", err)
	}
	if status, _ := get(t, http.MethodGet, private.URL+"/v1/health"); status != http.StatusOK {
		t.Fatalf("the private API's health answered %d on its own listener", status)
	}
	if status, _ := get(t, http.MethodGet, private.URL+u.Path+"?"+u.RawQuery); status != http.StatusNotFound && status != http.StatusMethodNotAllowed {
		t.Fatalf("the private listener served the public archive route: %d", status)
	}
}

// The private API signs an archive URL at most 30 minutes ahead, and drops an acknowledged
// archive; an unknown digest answers 404.
func TestThePrivateAPISignsAndDropsArchives(t *testing.T) {
	r, digest, _, private := publicRunner(t)
	status, body := get(t, http.MethodPost, private.URL+"/v1/archives/"+digest+"/url")
	var signed ArchiveURL
	if err := json.Unmarshal(body, &signed); err != nil || status != http.StatusOK || !strings.HasPrefix(signed.URL, r.s.PublicURL+"/a/"+digest+"?") {
		t.Fatalf("the URL request answered %d %s, want 200 with a URL of the public base", status, body)
	}
	if ahead := time.Until(signed.Expires); ahead > urlLifetime || ahead < urlLifetime-time.Minute {
		t.Fatalf("the URL expires %s ahead, want at most %s", ahead, urlLifetime)
	}
	if status, _ := get(t, http.MethodPost, private.URL+"/v1/archives/"+strings.Repeat("1", 64)+"/url"); status != http.StatusNotFound {
		t.Fatalf("a URL for an unknown archive answered %d, want 404", status)
	}
	if status, _ := get(t, http.MethodDelete, private.URL+"/v1/archives/"+digest); status != http.StatusNoContent {
		t.Fatalf("the drop answered %d, want 204", status)
	}
	if _, err := os.Stat(r.archivePath(digest)); !os.IsNotExist(err) {
		t.Fatalf("the dropped archive is still in the spool: %v", err)
	}
	if status, _ := get(t, http.MethodDelete, private.URL+"/v1/archives/"+digest); status != http.StatusNotFound {
		t.Fatalf("a second drop answered %d, want 404", status)
	}
}

// A download that names its workflow run and artifact, served whole, records the run's published
// event once; one that names neither records nothing.
func TestAWholeNamedDownloadPublishes(t *testing.T) {
	pub := &fakePublisher{}
	s := apiSettings(t)
	s.Events = pub
	r := openRunner(t, s)
	r.mu.Lock()
	rec := &record{Request: Request{Run: "run-a", Repo: "owner/name", Staging: stagingA, Push: 1, SHA: shaA}, Result: Result{Run: "run-a", State: StateFinished, EndedAt: time.Now()}}
	r.runs["run-a"] = rec.Request
	err := r.save(rec)
	r.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("bytes")
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	h, _ := json.Marshal(header{Run: "run-a", Arch: r.s.Arch, Digest: digest, Size: int64(len(data))})
	if err := errors.Join(os.WriteFile(r.archivePath(digest), data, 0o600), os.WriteFile(r.headerPath(digest), h, 0o600)); err != nil {
		t.Fatal(err)
	}
	public := httptest.NewServer(r.Public())
	t.Cleanup(public.Close)
	signed, _, err := r.SignedURL(digest)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(signed)
	get(t, http.MethodGet, public.URL+u.Path+"?"+u.RawQuery)
	time.Sleep(200 * time.Millisecond)
	if got := pub.kinds("run-a"); len(got) != 0 {
		t.Fatalf("an unnamed download published %v", got)
	}
	get(t, http.MethodGet, public.URL+u.Path+"?"+u.RawQuery+"&run=12345&artifact=merge-bot-runner-arm64")
	get(t, http.MethodGet, public.URL+u.Path+"?"+u.RawQuery+"&run=12345&artifact=merge-bot-runner-arm64")
	deadline := time.Now().Add(10 * time.Second)
	for len(pub.kinds("run-a")) == 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if got := pub.kinds("run-a"); len(got) != 1 || got[0] != EventPublished {
		t.Fatalf("two named downloads published %v, want one published", got)
	}
	if e := pub.stored[0]; e.ArtifactDigest != digest || e.ArtifactName != "merge-bot-runner-arm64" || e.WorkflowRunID != "12345" {
		t.Fatalf("the published event is %+v", e)
	}
}
