package runner

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const fetchToken = "ghs_reading-app"

// appPEM is an App key the client parses and signs with; the fake GitHub checks no signature.
var appPEM = sync.OnceValues(func() (string, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})), nil
})

// fakeArtifact is one artifact the fake GitHub lists and serves.
type fakeArtifact struct {
	ID        int64
	Name      string
	CreatedAt string
	Zip       []byte
	Digest    string
}

// fakeRun is a captured run (testdata/native) as GitHub's API would answer it: its run and jobs,
// its ci.yaml, its artifacts zipped as actions/upload-artifact uploads them, beside files no
// reader reads, and ci-ok's job log where its untouched step ran.
type fakeRun struct {
	run       map[string]any
	jobs      []map[string]any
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
	if err := json.Unmarshal(readFile(t, filepath.Join(dir, "jobs.json")), &f.jobs); err != nil {
		t.Fatal(err)
	}
	for i := range f.jobs {
		f.jobs[i]["id"] = 9000 + i
	}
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

// serve answers the reads FetchNative makes, each API read under fetchToken, 25 rows a page, and
// each artifact's zip from a storage path that GitHub's answer redirects to and that the token
// never reaches.
func (f *fakeRun) serve(t *testing.T) *githubapp.Client {
	t.Helper()
	const repo = "/repos/cybermonklabs/legion"
	id := strconv.FormatInt(int64(f.run["id"].(float64)), 10)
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
		switch path := r.URL.Path; {
		case path == repo+"/actions/runs/"+id:
			_ = json.NewEncoder(w).Encode(f.run)
		case path == repo+"/actions/runs/"+id+"/attempts/1/jobs":
			rows := make([]any, len(f.jobs))
			for i := range f.jobs {
				rows[i] = f.jobs[i]
			}
			page(w, r, "jobs", rows)
		case path == repo+"/contents/.github/workflows/ci.yaml" && r.URL.Query().Get("ref") == f.run["head_sha"]:
			_ = json.NewEncoder(w).Encode(map[string]any{"type": "file", "size": len(f.workflow), "encoding": "base64", "content": base64.StdEncoding.EncodeToString(f.workflow)})
		case path == repo+"/actions/runs/"+id+"/artifacts":
			rows := make([]any, len(f.artifacts))
			for i, a := range f.artifacts {
				rows[i] = map[string]any{"id": a.ID, "name": a.Name, "size_in_bytes": len(a.Zip), "expired": false, "digest": a.Digest, "created_at": a.CreatedAt}
			}
			page(w, r, "artifacts", rows)
		case strings.HasPrefix(path, repo+"/actions/artifacts/") && strings.HasSuffix(path, "/zip"):
			http.Redirect(w, r, "/storage/"+strings.TrimSuffix(strings.TrimPrefix(path, repo+"/actions/artifacts/"), "/zip"), http.StatusFound)
		case strings.HasPrefix(path, repo+"/actions/jobs/") && strings.HasSuffix(path, "/logs") && f.log != "":
			http.Redirect(w, r, "/storage/log", http.StatusFound)
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	key, err := appPEM()
	if err != nil {
		t.Fatal(err)
	}
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.runner", PEM: key}, server.URL)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// FetchNative writes a GitHub run in the layout LoadNative reads: the fetched run reads as the
// captured run it was served from, each leg's result rows and the untouched verdict from ci-ok's
// log included, from the newest artifact of each name.
func TestFetchNativeWritesWhatLoadNativeReads(t *testing.T) {
	for _, run := range []string{greenStaging, redGroup} {
		t.Run(run, func(t *testing.T) {
			client := capturedRun(t, run).serve(t)
			runID, _ := strconv.ParseInt(run, 10, 64)
			dir := t.TempDir()
			if err := FetchNative(t.Context(), client, fetchToken, "cybermonklabs/legion", runID, dir); err != nil {
				t.Fatal(err)
			}
			got, err := LoadNative(dir)
			if err != nil {
				t.Fatal(err)
			}
			want := load(t, run)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("the fetched run reads otherwise than the capture:\nfetched untouched %q, %d legs\ncaptured untouched %q, %d legs", got.Untouched, len(got.Legs), want.Untouched, len(want.Legs))
			}
			if run == redGroup && got.Untouched != "fail" {
				t.Fatalf("untouched verdict %q, want fail", got.Untouched)
			}
		})
	}
}

// FetchNative refuses a zip whose sha256 is not the digest GitHub lists for its artifact.
func TestFetchNativeRefusesAZipThatIsNotItsDigest(t *testing.T) {
	f := capturedRun(t, greenStaging)
	i := slices.IndexFunc(f.artifacts, func(a fakeArtifact) bool { return a.Name == "ci-rows-test-x86_64-1" })
	if i < 0 {
		t.Fatal("the capture has no ci-rows-test-x86_64-1")
	}
	f.artifacts[i].Digest = "sha256:" + strings.Repeat("0", 64)
	err := FetchNative(t.Context(), f.serve(t), fetchToken, "cybermonklabs/legion", 50503770135, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "ci-rows-test-x86_64-1") || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("err = %v, want a refusal of ci-rows-test-x86_64-1's sha256", err)
	}
}
