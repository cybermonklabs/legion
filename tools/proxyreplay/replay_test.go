package proxyreplay

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestReplayServesExactSuccessAndNegativeResponses(t *testing.T) {
	t.Parallel()
	body := []byte{'i', 'n', 'f', 'o', '\r', '\n', 0, 0xff}
	negative := []byte("upstream says absent\r\nwithout final newline")
	responses := []Response{
		responseFor("/success?raw=%2F&n=1", 200, "application/octet-stream", body),
		responseFor("/missing", 404, "text/plain; charset=utf-8", negative),
		responseFor("/gone", 410, "", negative),
	}
	recordPath, bodyDir := replayTree(t, Record{Upstream: "https://proxy.example", Responses: responses}, map[string][]byte{
		responses[0].SHA256: body, responses[1].SHA256: negative,
	})
	replay, err := OpenReplay(recordPath, bodyDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = replay.Close() })
	server := httptest.NewServer(replay)
	t.Cleanup(server.Close)
	client := httpClient(t)
	for i, response := range responses {
		wantBody := negative
		if i == 0 {
			wantBody = body
		}
		got := request(t, client, "GET", server.URL+response.Path)
		want := clientAnswer{response.Status, response.ContentType, int64(len(wantBody)), wantBody}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %#v, want %#v", response.Path, got, want)
		}
		head := request(t, client, "HEAD", server.URL+response.Path)
		if head.Status != response.Status || head.ContentType != response.ContentType || head.Length != int64(len(wantBody)) || len(head.Body) != 0 {
			t.Errorf("HEAD %s = %#v", response.Path, head)
		}
	}
	if violations := replay.Violations(); len(violations) != 0 {
		t.Fatal(violations)
	}
}

func TestReplayLatchOverridesSuccessfulAndFailedCommands(t *testing.T) {
	t.Parallel()
	known := responseFor("/known", 200, "", nil)
	recordPath, bodyDir := replayTree(t, Record{Upstream: "https://proxy.example", Responses: []Response{known}}, map[string][]byte{known.SHA256: nil})
	for _, exit := range []int{0, 23} {
		t.Run(fmt.Sprintf("exit_%d", exit), func(t *testing.T) {
			t.Parallel()
			spec := clientSpec{Exit: exit, Requests: []clientRequest{{"GET", "/not-recorded?x=1"}, {"POST", "/known"}, {"HEAD", "/also-missing"}}}
			status, stdout, stderr := runReplay(t, recordPath, bodyDir, spec)
			if status != 1 {
				t.Fatalf("status = %d, stderr = %s", status, stderr)
			}
			answers := decodeAnswers(t, stdout)
			if len(answers) != len(spec.Requests) {
				t.Fatalf("answers = %#v", answers)
			}
			for i, req := range spec.Requests {
				if answers[i].Status != 404 || len(answers[i].Body) != 0 || answers[i].Length != 0 || answers[i].ContentType != "" {
					t.Errorf("unrecorded answer = %#v", answers[i])
				}
				if !strings.Contains(stderr, req.Method+" "+req.Path) {
					t.Errorf("diagnostic omitted %s %s: %s", req.Method, req.Path, stderr)
				}
			}
		})
	}
}

func TestReplayRefusesCorruptMissingAndEscapingBodiesBeforeCommandStarts(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"same-size corruption", "extra byte", "missing", "symlink outside tree"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			body := []byte("bound bytes")
			response := responseFor("/module/@v/list", 200, "text/plain", body)
			recordPath, bodyDir := replayTree(t, Record{Upstream: "https://proxy.example", Responses: []Response{response}}, map[string][]byte{response.SHA256: body})
			path := filepath.Join(bodyDir, response.SHA256)
			var err error
			switch fault {
			case "same-size corruption":
				err = os.WriteFile(path, []byte("wrong bytes"), 0o644)
			case "extra byte":
				err = os.WriteFile(path, append(body, '!'), 0o644)
			case "missing":
				err = os.Remove(path)
			case "symlink outside tree":
				outside := filepath.Join(t.TempDir(), "outside")
				if err := os.WriteFile(outside, body, 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				err = os.Symlink(outside, path)
			}
			if err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(t.TempDir(), "command-started")
			status, _, stderr := runReplay(t, recordPath, bodyDir, clientSpec{Started: marker})
			if status != 1 || !strings.Contains(stderr, response.Path) {
				t.Fatalf("status %d, stderr %q", status, stderr)
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("command ran before verification: %v", err)
			}
		})
	}
}

func TestReplayRefusesMalformedRecordBeforeCommandStarts(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	record := filepath.Join(dir, "record.json")
	if err := os.WriteFile(record, []byte(`{"responses":[],"upstream":"https://proxy.example","unknown":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "command-started")
	status, _, stderr := runReplay(t, record, dir, clientSpec{Started: marker})
	if status != 1 || !strings.Contains(stderr, record) {
		t.Fatalf("status %d, stderr %q", status, stderr)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("command ran with malformed record: %v", err)
	}
}

func TestReplayPreservesCommandFailureWithoutViolation(t *testing.T) {
	t.Parallel()
	response := responseFor("/known", 200, "", []byte("body"))
	recordPath, bodyDir := replayTree(t, Record{Upstream: "https://proxy.example", Responses: []Response{response}}, map[string][]byte{response.SHA256: []byte("body")})
	status, stdout, stderr := runReplay(t, recordPath, bodyDir, clientSpec{Exit: 37, Requests: []clientRequest{{"GET", "/known"}}})
	if status != 37 || !strings.Contains(stderr, "exit status 37") || len(decodeAnswers(t, stdout)) != 1 {
		t.Fatalf("status %d, stdout %q, stderr %q", status, stdout, stderr)
	}
}

func TestReplayPreservesEnvironmentAffixesAndStandardStreams(t *testing.T) {
	t.Parallel()
	response := responseFor("/known", 200, "", nil)
	recordPath, bodyDir := replayTree(t, Record{Upstream: "https://proxy.example", Responses: []Response{response}}, map[string][]byte{response.SHA256: nil})
	status, stdout, stderr := runReplay(t, recordPath, bodyDir, clientSpec{Echo: true, Prefix: "sum.golang.org ", Suffix: ",off", Env: map[string]string{"PATH": os.Getenv("PATH")}})
	if status != 0 || stdout != "stdin bytes" || stderr != "child stderr" {
		t.Fatalf("status %d, stdout %q, stderr %q", status, stdout, stderr)
	}
}

func TestReplayLatchSnapshotCannotBeChangedByCaller(t *testing.T) {
	t.Parallel()
	replay := &Replayer{responses: make(map[string]replayResponse)}
	for _, path := range []string{"/first", "/second", "/first"} {
		replay.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
	}
	got := replay.Violations()
	got[0] = "changed"
	want := []string{"GET /first", "GET /second", "GET /first"}
	if !reflect.DeepEqual(replay.Violations(), want) {
		t.Fatal(replay.Violations())
	}
}

func TestReplayKeepsEscapedPathsAndQueriesDistinct(t *testing.T) {
	t.Parallel()
	body := []byte("escaped only")
	response := responseFor("/module/%21name?one=1&two=2", 200, "", body)
	recordPath, bodyDir := replayTree(t, Record{Upstream: "https://proxy.example", Responses: []Response{response}}, map[string][]byte{response.SHA256: body})
	status, stdout, stderr := runReplay(t, recordPath, bodyDir, clientSpec{Requests: []clientRequest{{"GET", response.Path}, {"GET", "/module/!name?two=2&one=1"}}})
	answers := decodeAnswers(t, stdout)
	if status != 1 || len(answers) != 2 || !bytes.Equal(answers[0].Body, body) || answers[1].Status != 404 {
		t.Fatalf("status %d, answers %#v, stderr %s", status, answers, stderr)
	}
}
