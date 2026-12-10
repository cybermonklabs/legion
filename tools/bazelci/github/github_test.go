package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const (
	standInRepo  = "cybermonklabs/legion"
	standInToken = "bazelci-recorder-fixture-token"
	blobHost     = "blob.example"
	runID        = 47573041552
	attempt      = 2
)

// standIn serves GitHub's captured run, attempt and artifact-list answers. Its request-head
// counts are independent of the recorder. The archive redirect leads to a non-API host.
type standIn struct {
	t      *testing.T
	server *httptest.Server
	run    []byte
	att    []byte
	list   []byte
	first  Artifact
	mu     sync.Mutex
	heads  map[string]int
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "testdata", "github", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func newStandIn(t *testing.T) *standIn {
	t.Helper()
	s := &standIn{t: t, run: fixture(t, "run-pull-request.json"), att: fixture(t, "run-pull-request-attempt-2.json"),
		list: fixture(t, "run-pull-request-artifacts.json"), heads: map[string]int{}}
	for name, data := range map[string][]byte{"run": s.run, "attempt": s.att} {
		var run Run
		if err := json.Unmarshal(data, &run); err != nil {
			t.Fatal(err)
		}
		if run.ID != runID || run.Path != CIWorkflow || run.Status != "completed" || run.HeadRepository == nil ||
			run.HeadRepository.ID != run.Repository.ID || run.HeadRepository.FullName != run.Repository.FullName ||
			run.Repository.FullName != standInRepo {
			t.Fatalf("the %s fixture is not a completed ci.yaml run of %s with its own head repository: %+v", name, standInRepo, run)
		}
	}
	var list struct {
		Artifacts []Artifact `json:"artifacts"`
	}
	if err := json.Unmarshal(s.list, &list); err != nil || len(list.Artifacts) == 0 {
		t.Fatalf("the artifact list fixture holds no artifact: %v", err)
	}
	s.first = list.Artifacts[0]
	s.server = httptest.NewServer(s)
	t.Cleanup(s.server.Close)
	return s
}

func (s *standIn) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.heads[r.Host+" "+r.URL.Path]++
	s.mu.Unlock()
	if r.Host == blobHost {
		if r.Header.Get("Authorization") != "" {
			s.t.Error("the blob hop carries an Authorization header")
		}
		_, _ = w.Write(make([]byte, s.first.SizeInBytes))
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+standInToken {
		http.Error(w, "no token", http.StatusUnauthorized)
		return
	}
	prefix := "/repos/" + standInRepo
	switch r.URL.Path {
	case fmt.Sprintf("%s/actions/runs/%d", prefix, runID):
		_, _ = w.Write(s.run)
	case fmt.Sprintf("%s/actions/runs/%d/attempts/%d", prefix, runID, attempt):
		_, _ = w.Write(s.att)
	case fmt.Sprintf("%s/actions/runs/%d/artifacts", prefix, runID):
		if r.URL.Query().Get("page") != "1" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(s.list)
	case fmt.Sprintf("%s/actions/artifacts/%d/zip", prefix, s.first.ID):
		w.Header().Set("Location", fmt.Sprintf("http://%s/archives/%d.zip", blobHost, s.first.ID))
		w.WriteHeader(http.StatusFound)
	default:
		http.NotFound(w, r)
	}
}

func (s *standIn) head(host, path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.heads[host+" "+path]
}

func (s *standIn) total(host string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for key, count := range s.heads {
		if strings.HasPrefix(key, host+" ") {
			n += count
		}
	}
	return n
}

// No test here runs in parallel: the client wraps http.DefaultTransport and reads process env.
func useStandIn(t *testing.T, s *standIn) {
	t.Helper()
	local := &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, s.server.Listener.Addr().String())
	}}
	saved := http.DefaultTransport
	http.DefaultTransport = local
	t.Cleanup(func() {
		http.DefaultTransport = saved
		local.CloseIdleConnections()
	})
}

func readAll(t *testing.T, s *standIn) {
	t.Helper()
	ctx := context.Background()
	c := NewClient("http://api.github.com", standInRepo, standInToken)
	if _, _, err := c.Source(ctx, runID, attempt); err != nil {
		t.Fatalf("Source: %v", err)
	}
	artifacts, err := c.Artifacts(ctx, runID)
	if err != nil || len(artifacts) == 0 || artifacts[0].ID != s.first.ID {
		t.Fatalf("Artifacts = %d artifacts, %v", len(artifacts), err)
	}
	dst := filepath.Join(t.TempDir(), "archive.zip")
	if err := c.Download(ctx, artifacts[0], dst); err != nil {
		t.Fatalf("Download: %v", err)
	}
	if info, err := os.Stat(dst); err != nil || info.Size() != s.first.SizeInBytes {
		t.Fatalf("archive info = %v (%v), listing size = %d", info, err, s.first.SizeInBytes)
	}
}

func openRecorder(t *testing.T) string {
	t.Helper()
	temp := t.TempDir()
	for key, value := range map[string]string{
		"RUNNER_TEMP": temp, "API_RECORD_TEST": "1", "API_RECORD_TEST_CHANNEL_PID": "",
		"GITHUB_REPOSITORY": standInRepo, "GITHUB_REPOSITORY_ID": "1146927990",
		"GITHUB_WORKFLOW_REF": standInRepo + "/.github/workflows/cache-upload.yaml@refs/heads/main",
		"GITHUB_EVENT_NAME":   "workflow_run", "GITHUB_RUN_ID": "123", "GITHUB_RUN_ATTEMPT": "1",
		"GITHUB_JOB": "upload", "INPUT_JOB-WORKFLOW": ".github/workflows/cache-upload.yaml", "INPUT_MATRIX": "{}",
		"INPUT_GITHUB-TOKEN": standInToken, "GH_TOKEN": "", "GITHUB_TOKEN": "", "NODE_OPTIONS": "",
	} {
		t.Setenv(key, value)
	}
	filename, err := filepath.Abs("../../../.github/actions/api-record/recorder.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command("node", "-e", `require(process.argv[1]).openJob()`, filename).CombinedOutput(); err != nil {
		t.Fatalf("open recorder: %v: %s", err, output)
	}
	return filepath.Join(temp, "api-record")
}

type observation struct {
	Kind    string `json:"kind"`
	Seq     string `json:"request_seq"`
	Host    string `json:"api_host"`
	Route   string `json:"route"`
	Status  string `json:"status"`
	Owner   string `json:"budget_owner_kind"`
	OwnerID string `json:"budget_owner_id"`
}

func journal(t *testing.T, dir string) []observation {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "journal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), standInToken) {
		t.Fatal("the journal holds the credential")
	}
	var rows []observation
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var row observation
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, row)
	}
	return rows
}

func TestEachAPIRequestOfTheClientIsRecordedAndTheBlobHopIsNot(t *testing.T) {
	s := newStandIn(t)
	useStandIn(t, s)
	dir := openRecorder(t)
	readAll(t, s)
	prefix := "/repos/" + standInRepo
	requests := []struct{ path, route, status string }{
		{fmt.Sprintf("%s/actions/runs/%d", prefix, runID), "/repos/{owner}/{repo}/actions/runs/{run_id}", "200"},
		{fmt.Sprintf("%s/actions/runs/%d/attempts/%d", prefix, runID, attempt), "/repos/{owner}/{repo}/actions/runs/{run_id}/attempts/{attempt}", "200"},
		{fmt.Sprintf("%s/actions/runs/%d/artifacts", prefix, runID), "/repos/{owner}/{repo}/actions/runs/{run_id}/artifacts", "200"},
		{fmt.Sprintf("%s/actions/artifacts/%d/zip", prefix, s.first.ID), "/repos/{owner}/{repo}/actions/artifacts/{artifact_id}/zip", "302"},
	}
	rows := journal(t, dir)
	starts, responses := map[string]observation{}, map[string]observation{}
	for _, row := range rows {
		if row.Host != "" && row.Host != "api.github.com" {
			t.Errorf("a record names a non-API host: %+v", row)
		}
		switch row.Kind {
		case "request_start":
			starts[row.Seq] = row
		case "response":
			responses[row.Seq] = row
		}
	}
	// Compare with peer heads before inspecting recorder membership; a bare transport must fail.
	if got := s.total("api.github.com"); got != len(requests) {
		t.Fatalf("stand-in counted %d API heads, want %d", got, len(requests))
	}
	if len(starts) != len(requests) || len(responses) != len(requests) {
		t.Fatalf("%d starts and %d responses, for %d independently received API requests", len(starts), len(responses), s.total("api.github.com"))
	}
	for i, want := range requests {
		seq := strconv.Itoa(i + 1)
		start, response := starts[seq], responses[seq]
		if start.Route != want.route || response.Route != want.route || s.head("api.github.com", want.path) != 1 {
			t.Errorf("request %s: start %q, response %q, heads %d; want %q once", seq, start.Route, response.Route, s.head("api.github.com", want.path), want.route)
		}
		if response.Status != want.status || response.Owner != "actions_repository" || response.OwnerID != "1146927990" {
			t.Errorf("request %s's response = %+v, want status %s in the repository budget", seq, response, want.status)
		}
	}
	if got := s.head(blobHost, fmt.Sprintf("/archives/%d.zip", s.first.ID)); got != 1 || s.total(blobHost) != 1 {
		t.Errorf("stand-in counted %d blob hops, want the one the 302 leads to", got)
	}
}

func TestWithNoRecorderTheClientReadsAsBefore(t *testing.T) {
	s := newStandIn(t)
	useStandIn(t, s)
	temp := t.TempDir()
	t.Setenv("RUNNER_TEMP", temp)
	readAll(t, s)
	if got := s.total("api.github.com"); got != 4 {
		t.Errorf("stand-in counted %d API heads, want 4", got)
	}
	if got := s.total(blobHost); got != 1 {
		t.Errorf("stand-in counted %d blob hops, want 1", got)
	}
	if _, err := os.Stat(filepath.Join(temp, "api-record")); !os.IsNotExist(err) {
		t.Errorf("a recorder directory exists with no recorder open: %v", err)
	}
}
