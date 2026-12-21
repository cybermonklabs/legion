package runner

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const fetchToken = "ghs_reading-app"

// fakeArtifact is one artifact the fake GitHub lists and serves. Size, where set, is the size the
// listing gives in place of the zip's.
type fakeArtifact struct {
	ID        int64
	Name      string
	CreatedAt string
	Zip       []byte
	Digest    string
	Expired   bool
	Size      int64
}

// fakeRun is a captured run (testdata/native) as GitHub's API would answer it: its run, the jobs
// of each attempt, its ci.yaml, its artifacts zipped as actions/upload-artifact uploads them,
// beside files no reader reads, and ci-ok's job log where its untouched step ran.
type fakeRun struct {
	run       map[string]any
	attempts  map[int][]map[string]any
	workflow  []byte
	artifacts []fakeArtifact
	log       string
}

func zipOf(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write(files[name]); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func capturedRun(t *testing.T, run string) *fakeRun {
	t.Helper()
	dir := filepath.Join("testdata", "native", run)
	f := &fakeRun{workflow: readFile(t, filepath.Join(dir, "ci.yaml"))}
	if err := json.Unmarshal(readFile(t, filepath.Join(dir, "run.json")), &f.run); err != nil {
		t.Fatal(err)
	}
	f.run["status"], f.run["path"] = "completed", ".github/workflows/ci.yaml"
	var jobs []map[string]any
	if err := json.Unmarshal(readFile(t, filepath.Join(dir, "jobs.json")), &jobs); err != nil {
		t.Fatal(err)
	}
	for i := range jobs {
		jobs[i]["id"] = 9000 + i
	}
	f.attempts = map[int][]map[string]any{int(f.run["run_attempt"].(float64)): jobs}
	add := func(name, created string, files map[string][]byte) {
		zipped := zipOf(t, files)
		sum := sha256.Sum256(zipped)
		f.artifacts = append(f.artifacts, fakeArtifact{ID: int64(100 + len(f.artifacts)), Name: name, CreatedAt: created, Zip: zipped, Digest: fmt.Sprintf("sha256:%x", sum)})
	}
	// An earlier attempt's ci-targets, which the newest of the name replaces.
	add("ci-targets", "2026-12-20T00:00:00Z", map[string][]byte{"selection.json": []byte(`{"complete":false}`)})
	add("ci-targets", "2026-12-20T01:00:00Z", map[string][]byte{
		"selection.json": readFile(t, filepath.Join(dir, "ci-targets", "selection.json")),
		"base.txt":       []byte("b53a7a8d\n"),
	})
	add("failed-targets-test-x86_64-1", "2026-12-20T01:00:00Z", map[string][]byte{"failed-targets.json": []byte("[]")})
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		switch name := e.Name(); {
		case legArtifact.MatchString(name):
			files := map[string][]byte{"ordinary/execution-log.binpb.zst": []byte("not read")}
			for _, file := range []string{"bep.json", "test-results.jsonl"} {
				if b, err := os.ReadFile(filepath.Join(dir, name, "ordinary", file)); err == nil {
					files["ordinary/"+file] = b
				}
			}
			add(name, "2026-12-20T01:00:00Z", files)
		case rowsArtifact.MatchString(name):
			add(name, "2026-12-20T01:00:00Z", map[string][]byte{
				name + "/rows.jsonl":  readFile(t, filepath.Join(dir, name, "rows.jsonl")),
				name + "/report.json": []byte("{}"),
			})
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, "untouched-verdict.txt")); err == nil {
		f.log = "2026-12-20T01:09:17.7431461Z ##[group]Run .github/scripts/ci-ok-judge.sh\n" +
			"2026-12-20T01:09:17.7431900Z env:\n" +
			"2026-12-20T01:09:17.7468332Z   UNTOUCHED: " + strings.TrimSpace(string(b)) + "\n" +
			"2026-12-20T01:09:17.7468400Z   DECISION: \n"
	}
	return f
}

// attemptJobs is GET .../attempts/<n>/jobs.
var attemptJobs = regexp.MustCompile(`^/repos/cybermonklabs/legion/actions/runs/[0-9]+/attempts/([0-9]+)/jobs$`)

// serve answers the reads FetchNative makes, each API read under fetchToken, 25 rows a page:
// the jobs of each attempt the run holds, each artifact's zip from a storage path that GitHub's
// answer redirects to and that the token never reaches, and the log of the attempt's ci-ok job
// alone.
func (f *fakeRun) serve(t *testing.T) *githubapp.Client {
	t.Helper()
	const repo = "/repos/cybermonklabs/legion"
	id := strconv.FormatInt(int64(f.run["id"].(float64)), 10)
	ciOkLogs := ""
	for _, job := range f.attempts[int(f.run["run_attempt"].(float64))] {
		if job["name"] == "ci-ok" {
			ciOkLogs = fmt.Sprintf("%s/actions/jobs/%d/logs", repo, job["id"])
		}
	}
	page := func(w http.ResponseWriter, r *http.Request, key string, rows []any) {
		n, _ := strconv.Atoi(r.URL.Query().Get("page"))
		n = max(n, 1)
		start, end := min((n-1)*25, len(rows)), min(n*25, len(rows))
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(rows), key: rows[start:end]})
	}
	server := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/storage/") {
			if r.Header.Get("Authorization") != "" && !strings.HasPrefix(r.URL.Path, "/storage/log") {
				t.Errorf("artifact storage got an Authorization header")
			}
			if r.URL.Path == "/storage/log" {
				_, _ = w.Write([]byte(f.log))
				return
			}
			for _, a := range f.artifacts {
				if r.URL.Path == fmt.Sprintf("/storage/%d", a.ID) {
					_, _ = w.Write(a.Zip)
					return
				}
			}
		}
		if r.Header.Get("Authorization") != "Bearer "+fetchToken {
			t.Errorf("%s %s: Authorization %q, want the reading App's token", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		m := attemptJobs.FindStringSubmatch(r.URL.Path)
		attempt := -1
		if m != nil {
			attempt, _ = strconv.Atoi(m[1])
		}
		switch path := r.URL.Path; {
		case path == repo+"/actions/runs/"+id:
			_ = json.NewEncoder(w).Encode(f.run)
		case m != nil && f.attempts[attempt] != nil:
			rows := make([]any, len(f.attempts[attempt]))
			for i, job := range f.attempts[attempt] {
				rows[i] = job
			}
			page(w, r, "jobs", rows)
		case path == repo+"/contents/.github/workflows/ci.yaml" && r.URL.Query().Get("ref") == f.run["head_sha"]:
			_ = json.NewEncoder(w).Encode(map[string]any{"type": "file", "size": len(f.workflow), "encoding": "base64", "content": base64.StdEncoding.EncodeToString(f.workflow)})
		case path == repo+"/actions/runs/"+id+"/artifacts":
			rows := make([]any, len(f.artifacts))
			for i, a := range f.artifacts {
				size := a.Size
				if size == 0 {
					size = int64(len(a.Zip))
				}
				rows[i] = map[string]any{"id": a.ID, "name": a.Name, "size_in_bytes": size, "expired": a.Expired, "digest": a.Digest, "created_at": a.CreatedAt}
			}
			page(w, r, "artifacts", rows)
		case strings.HasPrefix(path, repo+"/actions/artifacts/") && strings.HasSuffix(path, "/zip"):
			http.Redirect(w, r, "/storage/"+strings.TrimSuffix(strings.TrimPrefix(path, repo+"/actions/artifacts/"), "/zip"), http.StatusFound)
		case path == ciOkLogs && f.log != "":
			http.Redirect(w, r, "/storage/log", http.StatusFound)
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	_, key := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.runner", PEM: key}, server.URL)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// fetch writes the run f serves into a directory of the test's own and reads it with LoadNative.
func (f *fakeRun) fetch(t *testing.T) (NativeEvidence, error) {
	t.Helper()
	dir := t.TempDir()
	if err := FetchNative(t.Context(), f.serve(t), fetchToken, "cybermonklabs/legion", int64(f.run["id"].(float64)), dir); err != nil {
		return NativeEvidence{}, err
	}
	n, err := LoadNative(dir)
	if err != nil {
		t.Fatal(err)
	}
	return n, nil
}

// FetchNative writes a GitHub run in the layout LoadNative reads: the fetched run reads as the
// captured run it was served from, each leg's result rows and the untouched verdict from ci-ok's
// log included, from the newest artifact of each name, with the jobs of the run's own attempt.
func TestFetchNativeWritesWhatLoadNativeReads(t *testing.T) {
	for _, row := range []struct {
		name, run string
		mutate    func(f *fakeRun, want *NativeEvidence)
	}{
		{name: "a green staging", run: greenStaging},
		{name: "a red staging, whose untouched step ran", run: redGroup},
		{
			// Attempt 1's jobs, which a later attempt replaces: one ci-ok job that failed.
			name: "a run's second attempt",
			run:  greenStaging,
			mutate: func(f *fakeRun, want *NativeEvidence) {
				f.run["run_attempt"] = 2.0
				f.attempts[2] = f.attempts[1]
				f.attempts[1] = []map[string]any{{"id": 1, "name": "ci-ok", "conclusion": "failure", "steps": []any{}}}
				want.Attempt = 2
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			f, want := capturedRun(t, row.run), load(t, row.run)
			if row.mutate != nil {
				row.mutate(f, &want)
			}
			got, err := f.fetch(t)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("the fetched run reads otherwise than the capture:\nfetched attempt %d, untouched %q, %d jobs, %d legs\ncaptured attempt %d, untouched %q, %d jobs, %d legs",
					got.Attempt, got.Untouched, len(got.Jobs), len(got.Legs), want.Attempt, want.Untouched, len(want.Jobs), len(want.Legs))
			}
			if row.run == redGroup && got.Untouched != "fail" {
				t.Fatalf("untouched verdict %q, want fail", got.Untouched)
			}
		})
	}
}

// FetchNative refuses a run it cannot read whole: one that has not completed, one of another
// workflow, an expired artifact, one past artifactLimit and a zip whose sha256 is not the digest
// GitHub lists for it, each named.
func TestFetchNativeRefusesARunItCannotReadWhole(t *testing.T) {
	artifact := func(t *testing.T, f *fakeRun, name string) *fakeArtifact {
		i := slices.IndexFunc(f.artifacts, func(a fakeArtifact) bool { return a.Name == name })
		if i < 0 {
			t.Fatalf("the capture has no %s", name)
		}
		return &f.artifacts[i]
	}
	for _, row := range []struct {
		name   string
		mutate func(t *testing.T, f *fakeRun)
		want   []string
	}{
		{"a run not completed", func(t *testing.T, f *fakeRun) { f.run["status"] = "in_progress" }, []string{"is in_progress, not completed"}},
		{"a run of another workflow", func(t *testing.T, f *fakeRun) { f.run["path"] = ".github/workflows/release.yaml" }, []string{"a run of .github/workflows/release.yaml"}},
		{"an expired artifact", func(t *testing.T, f *fakeRun) { artifact(t, f, "bazel-bep-test-x86_64-1").Expired = true }, []string{"bazel-bep-test-x86_64-1", "expired"}},
		{"an artifact past the bound", func(t *testing.T, f *fakeRun) { artifact(t, f, "ci-rows-test-arm64-1").Size = artifactLimit + 1 }, []string{"ci-rows-test-arm64-1", "over"}},
		{
			"a zip that is not its digest",
			func(t *testing.T, f *fakeRun) {
				artifact(t, f, "ci-rows-test-x86_64-1").Digest = "sha256:" + strings.Repeat("0", 64)
			},
			[]string{"ci-rows-test-x86_64-1", "sha256"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := capturedRun(t, greenStaging)
			row.mutate(t, f)
			_, err := f.fetch(t)
			if err == nil || slices.ContainsFunc(row.want, func(s string) bool { return !strings.Contains(err.Error(), s) }) {
				t.Fatalf("err = %v, want a refusal naming %q", err, row.want)
			}
		})
	}
}
