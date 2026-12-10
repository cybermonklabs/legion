package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/webhook"
)

// generatorTestCorpus is the committed reduction of the generator's corpus
// (testdata/generator-corpus/README.md).
var generatorTestCorpus = filepath.Join("testdata", "generator-corpus")

// generatorTestLine is one line of deliveries.jsonl, as the test reads it apart from the reader
// under test.
type generatorTestLine struct {
	Delivery int               `json:"delivery"`
	Route    string            `json:"route"`
	Event    string            `json:"event"`
	Action   string            `json:"action"`
	Body     string            `json:"body"`
	Bytes    int64             `json:"bytes"`
	Headers  map[string]string `json:"headers"`
}

func readGeneratorTestLines(t *testing.T, dir string) []generatorTestLine {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "deliveries.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var lines []generatorTestLine
	decoder := json.NewDecoder(bytes.NewReader(data))
	for {
		var line generatorTestLine
		if err := decoder.Decode(&line); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, line)
	}
	if len(lines) == 0 {
		t.Fatalf("%s holds no delivery", dir)
	}
	return lines
}

// copyGeneratorTestCorpus copies the committed corpus into a directory of the test's own.
func copyGeneratorTestCorpus(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	err := filepath.WalkDir(generatorTestCorpus, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(generatorTestCorpus, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dir, rel)
		if entry.IsDir() {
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
	return dir
}

// The replay reads the generator's corpus as the generator writes it: each line of
// deliveries.jsonl is sent on its listener route with its headers and its body byte for byte,
// signed again with the run's secrets and never with the manifest's test secret, and the real
// handlers answer each one 2xx.
func TestTheReplayReadsTheGeneratorsCorpus(t *testing.T) {
	t.Parallel()
	lines := readGeneratorTestLines(t, generatorTestCorpus)
	raw, err := os.ReadFile(filepath.Join(generatorTestCorpus, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var written struct {
		TestSecret string `json:"test_secret"`
	}
	if err := json.Unmarshal(raw, &written); err != nil || written.TestSecret == "" {
		t.Fatalf("manifest.json names no test_secret: %v", err)
	}
	routes := map[string]int{}
	for _, line := range lines {
		routes[line.Route]++
	}
	if len(routes) != 2 || routes["github"] == 0 || routes["slack"] == 0 {
		t.Fatalf("deliveries by route %v, want GitHub and Slack deliveries alone", routes)
	}

	githubSecret, slackSecret := "run-github-secret", "run-slack-secret"
	sink := &replayTestSink{}
	budget := webhook.NewBodyBudget(webhook.DefaultBodyBudget, nil)
	mux := http.NewServeMux()
	mux.HandleFunc("/webhook/github", webhook.GitHubHandler(githubSecret, "@legion", "", sink, sink, budget))
	mux.HandleFunc("/webhook/slack", webhook.SlackHandler(slackSecret, sink, budget))
	type received struct {
		path    string
		headers http.Header
		body    []byte
	}
	var mu sync.Mutex
	var requests []received
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		mu.Lock()
		requests = append(requests, received{r.URL.Path, r.Header.Clone(), body})
		mu.Unlock()
		mux.ServeHTTP(w, r)
	}))
	defer server.Close()

	// One delivery a second for as many seconds as there are lines sends each line once.
	clock := &replayTestClock{now: time.Now().UTC()}
	result, err := ReplayCorpus(context.Background(), generatorTestCorpus, ReplayConfig{
		BaseURL: server.URL, GitHubSecret: githubSecret, SlackSecret: slackSecret,
		RatePerSec: float64(len(lines)), Duration: time.Second, Seed: 1, Client: server.Client(),
		Now: clock.Now, Sleep: clock.Sleep,
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := "webhook-corpus-" + sha256Hex(raw); result.CorpusName != want || result.Sent != len(lines) {
		t.Fatalf("replayed %s, sent %d; want %s and each of the %d lines once", result.CorpusName, result.Sent, want, len(lines))
	}
	deliveryIDs := map[string]bool{}
	for i, record := range result.Deliveries {
		if record.Status < 200 || record.Status > 299 || record.Err != "" {
			t.Errorf("send %d (%s %s %s) was answered %d %q, want 2xx", i, record.Route, record.Event, record.Action, record.Status, record.Err)
		}
		if record.Route == "/webhook/github" {
			deliveryIDs[record.DeliveryID] = true
		}
	}
	mu.Lock()
	got := requests
	mu.Unlock()
	if len(got) != len(lines) {
		t.Fatalf("the server took %d requests, want one for each of the %d lines", len(got), len(lines))
	}

	replaced := map[string]bool{}
	for _, header := range []string{"X-Hub-Signature-256", "X-GitHub-Delivery", "X-Slack-Request-Timestamp", "X-Slack-Signature"} {
		replaced[http.CanonicalHeaderKey(header)] = true
	}
	taken := make([]bool, len(got))
	for _, line := range lines {
		body, err := os.ReadFile(filepath.Join(generatorTestCorpus, filepath.FromSlash(line.Body)))
		if err != nil {
			t.Fatal(err)
		}
		if int64(len(body)) != line.Bytes {
			t.Fatalf("delivery %d: %s has %d bytes, and its line gives %d", line.Delivery, line.Body, len(body), line.Bytes)
		}
		route := "/webhook/" + line.Route
		match := -1
		for j, request := range got {
			if !taken[j] && request.path == route && bytes.Equal(request.body, body) {
				match = j
				break
			}
		}
		if match < 0 {
			t.Fatalf("delivery %d (%s %s %s): no request on %s carried %s byte for byte", line.Delivery, line.Route, line.Event, line.Action, route, line.Body)
		}
		taken[match] = true
		request := got[match]
		for key, value := range line.Headers {
			if replaced[http.CanonicalHeaderKey(key)] {
				continue
			}
			if sent := request.headers.Get(key); sent != value {
				t.Errorf("delivery %d: %s was sent as %q, and its line gives %q", line.Delivery, key, sent, value)
			}
		}
		switch line.Route {
		case "github":
			signature := request.headers.Get("X-Hub-Signature-256")
			if signature != SignGitHubDelivery(githubSecret, body) || signature == SignGitHubDelivery(written.TestSecret, body) {
				t.Errorf("delivery %d: X-Hub-Signature-256 %q does not verify under the run's secret alone", line.Delivery, signature)
			}
			if id := request.headers.Get("X-GitHub-Delivery"); id == line.Headers["X-GitHub-Delivery"] || !deliveryIDs[id] {
				t.Errorf("delivery %d: X-GitHub-Delivery %q is not a new id the replay recorded (the line's is %q)", line.Delivery, id, line.Headers["X-GitHub-Delivery"])
			}
		case "slack":
			timestamp, signature := request.headers.Get("X-Slack-Request-Timestamp"), request.headers.Get("X-Slack-Signature")
			atSend := false
			for _, record := range result.Deliveries {
				if record.Route != "/webhook/slack" {
					continue
				}
				if ts, sig := SignSlackDelivery(slackSecret, record.SentAt, body); ts == timestamp && sig == signature {
					atSend = true
					break
				}
			}
			if !atSend {
				t.Errorf("delivery %d: Slack timestamp %q and signature %q are not the run's secret's at a send time", line.Delivery, timestamp, signature)
			}
		}
	}
}

// Nothing of a copy of the generator's corpus that differs from its manifest is sent or staged: the
// replay and the staging refuse it, naming the file, before any request.
func TestAGeneratorCorpusFileThatDiffersFromItsManifestIsRefused(t *testing.T) {
	t.Parallel()
	if _, _, err := LoadAndVerifyCorpus(copyGeneratorTestCorpus(t)); err != nil {
		t.Fatalf("the unchanged copy is refused: %v", err)
	}
	body := readGeneratorTestLines(t, generatorTestCorpus)[0].Body
	flip := func(t *testing.T, path string) {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		data[len(data)/2] ^= 1 // Same length: only the hash can catch this change.
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name   string
		file   string // the file the refusal names
		change func(t *testing.T, dir string)
	}{
		{"a changed body", body, func(t *testing.T, dir string) { flip(t, filepath.Join(dir, filepath.FromSlash(body))) }},
		{"a changed deliveries.jsonl", "deliveries.jsonl", func(t *testing.T, dir string) { flip(t, filepath.Join(dir, "deliveries.jsonl")) }},
		{"a line naming a body that files lacks", "bodies/99999.json", func(t *testing.T, dir string) {
			index := filepath.Join(dir, "deliveries.jsonl")
			data, err := os.ReadFile(index)
			if err != nil {
				t.Fatal(err)
			}
			changed := bytes.Replace(data, []byte(`"body":"`+body+`"`), []byte(`"body":"bodies/99999.json"`), 1)
			if bytes.Equal(changed, data) {
				t.Fatalf("no line names %s", body)
			}
			if err := os.WriteFile(index, changed, 0o644); err != nil {
				t.Fatal(err)
			}
			// The manifest names the changed deliveries.jsonl, so only the line's body is wrong.
			raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
			if err != nil {
				t.Fatal(err)
			}
			m, err := parseGeneratorManifest(raw)
			if err != nil {
				t.Fatal(err)
			}
			for i := range m.Files {
				if m.Files[i].Path == "deliveries.jsonl" {
					m.Files[i].Bytes, m.Files[i].SHA256 = int64(len(changed)), sha256Hex(changed)
				}
			}
			raw, err = json.MarshalIndent(m, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "manifest.json"), append(raw, '\n'), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"a missing body file", body, func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, filepath.FromSlash(body))); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := copyGeneratorTestCorpus(t)
			tc.change(t, dir)
			var requests atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				http.Error(w, "no request was expected", http.StatusTeapot)
			}))
			defer server.Close()
			_, err := ReplayCorpus(context.Background(), dir, ReplayConfig{
				BaseURL: server.URL, GitHubSecret: "g", SlackSecret: "s", RatePerSec: 1, Duration: time.Second, Client: server.Client(),
			})
			if err == nil || !strings.Contains(err.Error(), tc.file) {
				t.Fatalf("replay: got %v, want a refusal naming %s", err, tc.file)
			}
			_, err = stageCorpus(context.Background(), storageTestClient(server), dir, "test-bucket", "results", "generator")
			if err == nil || !strings.Contains(err.Error(), tc.file) {
				t.Fatalf("stage: got %v, want a refusal naming %s", err, tc.file)
			}
			if got := requests.Load(); got != 0 {
				t.Fatalf("the changed corpus caused %d requests before its refusal", got)
			}
		})
	}
}
