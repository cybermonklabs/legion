package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/bazelci/bep"
	"github.com/sjawhar/legion/tools/bazelci/bucket"
	"github.com/sjawhar/legion/tools/bazelci/bucket/bucketfake"
	"github.com/sjawhar/legion/tools/bazelci/execlog"
)

// The upload harness: the program, run as its command line runs it, against bucketfake (through
// STORAGE_EMULATOR_HOST, so the real Cloud Storage client sends every request) and a fake of
// GitHub's REST API whose answers are GitHub's own (testdata/github) with the fields a case sets.
// The artifacts are real paired invocation artifacts that bep.Bundle wrote after real Bazel runs
// (testdata/artifacts and testdata/uploads), with their manifest's run and attempt set to the
// case's run.

const (
	testBucket  = "legion-cache-test"
	testRepo    = "cybermonklabs/legion"
	githubToken = "github-test-token"
	ciWorkflow  = ".github/workflows/ci.yaml"
)

func testdata(parts ...string) string {
	return filepath.Join(append([]string{"..", "..", "testdata"}, parts...)...)
}

// jsonFile reads a JSON object of testdata.
func jsonFile(t *testing.T, parts ...string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(testdata(parts...))
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// clone is a deep copy of a JSON value.
func clone(t *testing.T, v map[string]any) map[string]any {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var c map[string]any
	if err := json.Unmarshal(data, &c); err != nil {
		t.Fatal(err)
	}
	return c
}

// attemptSpec is one attempt of a fake run: when it ran and how it ended.
type attemptSpec struct {
	start, end time.Time
	conclusion string
}

// runSpec is a fake run of ci.yaml (or of path, where set).
type runSpec struct {
	id         int64
	event      string
	branch     string
	path       string
	fork       bool
	attempts   []attemptSpec
	inProgress bool
}

// t0 is the start of every fake run's first attempt.
var t0 = time.Date(2026, 12, 6, 1, 0, 0, 0, time.UTC)

// oneAttempt is a first attempt from t0 to an hour later, ended as conclusion.
func oneAttempt(conclusion string) []attemptSpec {
	return []attemptSpec{{start: t0, end: t0.Add(time.Hour), conclusion: conclusion}}
}

// twoAttempts is a first attempt of an hour from t0 and a second from two hours after t0.
func twoAttempts(first, second string) []attemptSpec {
	return []attemptSpec{
		{start: t0, end: t0.Add(time.Hour), conclusion: first},
		{start: t0.Add(2 * time.Hour), end: t0.Add(3 * time.Hour), conclusion: second},
	}
}

// githubFake is a fake of the REST API of one repository's runs and artifacts.
type githubFake struct {
	t   *testing.T
	srv *httptest.Server

	mu        sync.Mutex
	runs      map[int64]map[string]any
	attempts  map[string]map[string]any
	artifacts map[int64][]map[string]any
	archives  map[int64][]byte
	requests  []string
	downloads []string
	nextID    int64

	// The upload workflow's runs, for the sweep: each dispatch the sweep sent, how a dispatched
	// upload ends (outcome: after how many reads of it, and with which conclusion; -1 polls for
	// never), and how often each upload run was read.
	uploads    []map[string]any
	dispatches []string
	outcome    func(run, attempt string) (polls int, conclusion string)
	polls      map[int64]int
	ending     map[int64]uploadEnd
}

// uploadEnd is how one dispatched upload run ends.
type uploadEnd struct {
	polls      int
	conclusion string
}

func newGitHub(t *testing.T) *githubFake {
	g := &githubFake{
		t: t, runs: map[int64]map[string]any{}, attempts: map[string]map[string]any{},
		artifacts: map[int64][]map[string]any{}, archives: map[int64][]byte{}, nextID: 9000,
		polls: map[int64]int{}, ending: map[int64]uploadEnd{},
	}
	g.srv = httptest.NewServer(g)
	t.Cleanup(g.srv.Close)
	return g
}

// addRun adds a run, from GitHub's answer for a pull request's run (testdata/github), with the
// fields the spec sets.
func (g *githubFake) addRun(spec runSpec) {
	t := g.t
	t.Helper()
	path := spec.path
	if path == "" {
		path = ciWorkflow
	}
	run := clone(t, jsonFile(t, "github", "run-pull-request.json"))
	head := clone(t, run["repository"].(map[string]any))
	if spec.fork {
		head["id"] = float64(1470000001)
		head["full_name"] = "a-contributor/legion"
		head["name"] = "legion"
		head["fork"] = true
		head["owner"] = map[string]any{"login": "a-contributor", "id": float64(1), "type": "User"}
	}
	last := spec.attempts[len(spec.attempts)-1]
	set := func(m map[string]any, a attemptSpec, n int) {
		m["id"] = float64(spec.id)
		m["event"] = spec.event
		m["head_branch"] = spec.branch
		m["path"] = path
		m["head_repository"] = head
		m["run_attempt"] = float64(n)
		m["run_started_at"] = stamp(a.start)
		m["updated_at"] = stamp(a.end)
		m["status"] = "completed"
		m["conclusion"] = a.conclusion
		if spec.inProgress && n == len(spec.attempts) {
			m["status"] = "in_progress"
			m["conclusion"] = nil
		}
	}
	set(run, last, len(spec.attempts))
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runs[spec.id] = run
	for i, a := range spec.attempts {
		attempt := clone(t, jsonFile(t, "github", "run-pull-request-attempt-1.json"))
		set(attempt, a, i+1)
		g.attempts[fmt.Sprintf("%d/%d", spec.id, i+1)] = attempt
	}
}

// addArtifact adds an artifact of the run made at created, whose archive holds dir's files.
func (g *githubFake) addArtifact(run int64, name string, created time.Time, dir string) {
	g.t.Helper()
	g.addArchive(run, name, created, zipDir(g.t, dir))
}

func (g *githubFake) addArchive(run int64, name string, created time.Time, archive []byte) {
	t := g.t
	t.Helper()
	list := jsonFile(t, "github", "run-pull-request-artifacts.json")["artifacts"].([]any)
	a := clone(t, list[0].(map[string]any))
	g.mu.Lock()
	defer g.mu.Unlock()
	g.nextID++
	id := g.nextID
	a["id"] = float64(id)
	a["name"] = name
	a["size_in_bytes"] = float64(len(archive))
	a["created_at"] = stamp(created)
	a["updated_at"] = stamp(created)
	a["expires_at"] = stamp(created.Add(30 * 24 * time.Hour))
	a["url"] = fmt.Sprintf("https://api.github.com/repos/%s/actions/artifacts/%d", testRepo, id)
	a["archive_download_url"] = a["url"].(string) + "/zip"
	workflowRun := a["workflow_run"].(map[string]any)
	workflowRun["id"] = float64(run)
	g.artifacts[run] = append(g.artifacts[run], a)
	g.archives[id] = archive
}

// Downloads answers the name of each artifact downloaded, in order.
func (g *githubFake) Downloads() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.downloads...)
}

// Requests answers each request's path and query, in order.
func (g *githubFake) Requests() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.requests...)
}

var (
	runPath      = regexp.MustCompile(`^/repos/` + testRepo + `/actions/runs/([0-9]+)$`)
	attemptPath  = regexp.MustCompile(`^/repos/` + testRepo + `/actions/runs/([0-9]+)/attempts/([0-9]+)$`)
	listPath     = regexp.MustCompile(`^/repos/` + testRepo + `/actions/runs/([0-9]+)/artifacts$`)
	archivePath  = regexp.MustCompile(`^/repos/` + testRepo + `/actions/artifacts/([0-9]+)/zip$`)
	downloadPath = regexp.MustCompile(`^/download/([0-9]+)$`)
)

func (g *githubFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.requests = append(g.requests, r.URL.RequestURI())
	notFound := func() {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		data, _ := os.ReadFile(testdata("github", "run-pull-request-attempt-3.json"))
		_, _ = w.Write(data)
	}
	answer := func(v any) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(v)
	}
	if m := downloadPath.FindStringSubmatch(r.URL.Path); m != nil {
		id, _ := strconv.ParseInt(m[1], 10, 64)
		for _, list := range g.artifacts {
			for _, a := range list {
				if int64(a["id"].(float64)) == id {
					g.downloads = append(g.downloads, a["name"].(string))
				}
			}
		}
		_, _ = w.Write(g.archives[id])
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+githubToken {
		g.t.Errorf("GitHub request %s carries Authorization %q", r.URL.Path, r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/repos/"+testRepo+"/actions/workflows/cache-upload.yaml/dispatches":
		g.serveDispatch(w, r)
	case r.URL.Path == "/repos/"+testRepo+"/actions/workflows/cache-upload.yaml/runs":
		g.serveUploadRuns(w, r)
	case runPath.MatchString(r.URL.Path):
		id, _ := strconv.ParseInt(runPath.FindStringSubmatch(r.URL.Path)[1], 10, 64)
		if run, ok := g.runs[id]; ok {
			g.advance(id, run)
			answer(run)
			return
		}
		notFound()
	case attemptPath.MatchString(r.URL.Path):
		m := attemptPath.FindStringSubmatch(r.URL.Path)
		if a, ok := g.attempts[m[1]+"/"+m[2]]; ok {
			answer(a)
			return
		}
		notFound()
	case listPath.MatchString(r.URL.Path):
		id, _ := strconv.ParseInt(listPath.FindStringSubmatch(r.URL.Path)[1], 10, 64)
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		size, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
		if page < 1 || size < 1 {
			g.t.Errorf("artifact list %s names no page", r.URL.RequestURI())
		}
		all := g.artifacts[id]
		from, to := min((page-1)*size, len(all)), min(page*size, len(all))
		answer(map[string]any{"total_count": len(all), "artifacts": append([]map[string]any{}, all[from:to]...)})
	case archivePath.MatchString(r.URL.Path):
		http.Redirect(w, r, "/download/"+archivePath.FindStringSubmatch(r.URL.Path)[1], http.StatusFound)
	default:
		g.t.Errorf("unexpected GitHub request %s %s", r.Method, r.URL.RequestURI())
		notFound()
	}
}

// zipDir is a zip archive of dir's files, as GitHub serves an artifact's archive: every file at
// its path within dir.
func zipDir(t *testing.T, dir string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		header, err := zip.FileInfoHeader(info)
		if err != nil {
			return err
		}
		header.Name = filepath.ToSlash(rel)
		header.Method = zip.Deflate
		w, err := zw.CreateHeader(header)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		_, err = w.Write(data)
		return err
	})
	if err == nil {
		err = zw.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// copyDir copies the tree at src into dst.
func copyDir(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// staged is one fixture pair copied for a case: its two directories and its artifact names.
type staged struct {
	results, cache string
	suffix         string
}

func (s staged) resultsName() string { return resultsPrefix + s.suffix }
func (s staged) cacheName() string   { return cachePrefix + s.suffix }

// stage copies the fixture pair set/name (artifacts/executed, uploads/flip-pass, ...) for run and
// attempt: its manifest's origin names that run and attempt, as the job of that attempt writes it,
// and its artifacts are named for job shard-x64-0, the case's invocation and the attempt.
func stage(t *testing.T, set, name string, run int64, attempt int) staged {
	t.Helper()
	dir := t.TempDir()
	s := staged{results: filepath.Join(dir, "results"), cache: filepath.Join(dir, "cache"), suffix: fmt.Sprintf("shard-x64-0-%s-0000-%d", name, attempt)}
	copyDir(t, testdata(set, name, "results"), s.results)
	copyDir(t, testdata(set, name, "cache"), s.cache)
	manifest := filepath.Join(s.results, "manifest.json")
	data, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	origin := m["origin"].(map[string]any)
	origin["run_id"] = float64(run)
	origin["attempt"] = float64(attempt)
	origin["job"] = "shard-x64-0"
	if data, err = json.MarshalIndent(m, "", "  "); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifest, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return s
}

// addPair adds both artifacts of a staged pair to the run, made at created.
func (g *githubFake) addPair(run int64, s staged, created time.Time) {
	g.t.Helper()
	g.addArtifact(run, s.resultsName(), created, s.results)
	g.addArtifact(run, s.cacheName(), created, s.cache)
}

// harness is one case's bucket and GitHub.
type harness struct {
	t      *testing.T
	gh     *githubFake
	fake   *bucketfake.Server
	record string
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	fake := bucketfake.New(testBucket)
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	t.Setenv("STORAGE_EMULATOR_HOST", strings.TrimPrefix(srv.URL, "http://"))
	t.Setenv("GITHUB_TOKEN", githubToken)
	t.Setenv("LEGION_CACHE_ACCESS_TOKEN", "")
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_URL", "")
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN", "")
	return &harness{t: t, gh: newGitHub(t), fake: fake, record: filepath.Join(t.TempDir(), "requests.jsonl")}
}

// result is one run of the program.
type result struct {
	status int
	out    string
}

// upload runs bazel-cache upload for the run's attempt, with the harness's short waits.
func (h *harness) upload(run int64, attempt int, trigger string, extra ...string) result {
	h.t.Helper()
	args := []string{
		"upload", "--run", strconv.FormatInt(run, 10), "--attempt", strconv.Itoa(attempt), "--trigger", trigger,
		"--bucket", testBucket, "--repository", testRepo, "--github-api", h.gh.srv.URL, "--request-record", h.record,
		"--deadline", "1m", "--retry-initial", "20ms", "--retry-max", "100ms", "--try-timeout", "30s",
	}
	var out bytes.Buffer
	status := execute(context.Background(), append(args, extra...), &out, &out)
	h.t.Logf("bazel-cache %s\n%s", strings.Join(append(args, extra...), " "), out.String())
	return result{status: status, out: out.String()}
}

// object answers the bucket's object of that name, failing the test where there is none.
func (h *harness) object(name string) bucketfake.Object {
	h.t.Helper()
	o, ok := h.fake.Object(name)
	if !ok {
		h.t.Fatalf("the bucket holds no %s; it holds %v", name, h.fake.Names())
	}
	return o
}

// absent fails the test where the bucket holds the object.
func (h *harness) absent(name string) {
	h.t.Helper()
	if _, ok := h.fake.Object(name); ok {
		h.t.Errorf("the bucket holds %s, and the case writes none", name)
	}
}

// entry reads an action-cache entry of the bucket.
func (h *harness) entry(name string) (*bucket.ActionResult, bucketfake.Object) {
	h.t.Helper()
	o := h.object(name)
	a, err := bucket.ParseActionResult(o.Data)
	if err != nil {
		h.t.Fatalf("%s: %v", name, err)
	}
	return a, o
}

// requirePass fails unless the bucket's entry at name is a pass that holds the fixture's bytes.
func (h *harness) requirePass(name string, want []byte) bucketfake.Object {
	h.t.Helper()
	a, o := h.entry(name)
	if a.ExitCode != 0 || o.Metadata[bucket.MetaKind] != string(bucket.KindPass) || !bytes.Equal(o.Data, want) {
		h.t.Fatalf("%s holds exit code %d, kind %q, and the case needs the pass entry it uploaded", name, a.ExitCode, o.Metadata[bucket.MetaKind])
	}
	if o.CustomTime.IsZero() {
		h.t.Errorf("the pass %s has no customTime", name)
	}
	return o
}

// requireFailure fails unless the bucket's entry at name is a failure entry.
func (h *harness) requireFailure(name string) bucketfake.Object {
	h.t.Helper()
	a, o := h.entry(name)
	if a.ExitCode == 0 || len(a.Paths()) != 0 || o.Metadata[bucket.MetaKind] != string(bucket.KindFailure) {
		h.t.Fatalf("%s holds exit code %d, %d outputs and kind %q, and the case needs a failure entry", name, a.ExitCode, len(a.Paths()), o.Metadata[bucket.MetaKind])
	}
	if !o.CustomTime.IsZero() {
		h.t.Errorf("the failure %s has the customTime %s, and a failure has none", name, o.CustomTime)
	}
	return o
}

// kinds answers the kind of each write of the bucket's write log, in order.
func (h *harness) kinds() []string {
	var kinds []string
	for _, w := range h.fake.Writes() {
		kinds = append(kinds, w.Kind)
	}
	return kinds
}

// requireNoRequest fails where the bucket got any request or holds any object.
func (h *harness) requireNoRequest() {
	h.t.Helper()
	if reqs := h.fake.Requests(); len(reqs) != 0 {
		h.t.Errorf("the bucket got %d requests, and the case sends none: first %s %s", len(reqs), reqs[0].Method, reqs[0].Path)
	}
	if names := h.fake.Names(); len(names) != 0 {
		h.t.Errorf("the bucket holds %v, and the case writes nothing", names)
	}
}

// require fails unless the program exited status and its output holds each text.
func (r result) require(t *testing.T, status int, texts ...string) {
	t.Helper()
	if r.status != status {
		t.Fatalf("bazel-cache exited %d, want %d:\n%s", r.status, status, r.out)
	}
	for _, text := range texts {
		if !strings.Contains(r.out, text) {
			t.Errorf("the output holds no %q:\n%s", text, r.out)
		}
	}
}

// fixture reads a fixture pair's results artifact.
func fixture(t *testing.T, set, name string) *bep.Artifact {
	t.Helper()
	a, err := bep.ReadArtifact(testdata(set, name, "results"))
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// testSpawn is the one test spawn of label in a fixture's log.
func testSpawn(t *testing.T, set, name, label string) (*execlog.Spawn, *bep.Artifact) {
	t.Helper()
	a := fixture(t, set, name)
	spawns := a.Log.TestSpawns(label)
	if len(spawns) == 0 {
		t.Fatalf("%s/%s has no test spawn of %s", set, name, label)
	}
	return spawns[0], a
}

// digestOf is the action digest of label's test spawn in a fixture.
func digestOf(t *testing.T, set, name, label string) string {
	t.Helper()
	s, _ := testSpawn(t, set, name, label)
	if s.Digest == nil {
		t.Fatalf("%s/%s: %s's test spawn has no digest", set, name, label)
	}
	return s.Digest.Hash
}

// xmlDigestOf is the action digest of label's test.xml generation in a fixture.
func xmlDigestOf(t *testing.T, set, name, label string) string {
	t.Helper()
	a := fixture(t, set, name)
	for i := range a.Log.Spawns {
		if s := &a.Log.Spawns[i]; s.TargetLabel == label && s.IsTestXMLGeneration() && s.Digest != nil {
			return s.Digest.Hash
		}
	}
	t.Fatalf("%s/%s has no test.xml generation of %s", set, name, label)
	return ""
}

// cacheEntry is the bytes of the entry of hash in a fixture's cache artifact.
func cacheEntry(t *testing.T, dir, kind, hash string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "bazel-new", kind, hash[:2], hash))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// sha256Hex is the lower-case hex SHA-256 of b.
func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
