package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/webhook"
)

// generatorTestCorpus is the committed reduction of the generator's corpus
// (testdata/generator-corpus/README.md).
var generatorTestCorpus = filepath.Join("testdata", "generator-corpus")

// generatorTestLine is one line of deliveries.jsonl, as the test reads and writes it apart from the
// reader under test, in the generator's field order and tags.
type generatorTestLine struct {
	Delivery int               `json:"delivery"`
	Route    string            `json:"route"`
	Event    string            `json:"event"`
	Action   string            `json:"action"`
	Large    bool              `json:"large,omitempty"`
	Phase    string            `json:"phase,omitempty"`
	Template bool              `json:"template,omitempty"`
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

// copyGeneratorTestCorpus copies the committed corpus into a directory of the test's own. A test
// that replays the corpus reads a copy: Bazel's runfiles hold each committed file as a symlink out
// of the directory, which the replay's os.Root refuses.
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

// rewriteGeneratorTestManifest applies change to the manifest.json of the copy in dir and writes it
// again in the generator's form, as reduce writes one.
func rewriteGeneratorTestManifest(t *testing.T, dir string, change func(*generatorManifest)) {
	t.Helper()
	path := filepath.Join(dir, "manifest.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	m, err := parseGeneratorManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	change(&m)
	raw, err = json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

// setGeneratorTestFile writes data as the file path of the copy in dir, and gives m's files entry
// of path its size and SHA-256, adding the entry in path order where m has none.
func setGeneratorTestFile(t *testing.T, dir string, m *generatorManifest, path string, data []byte) {
	t.Helper()
	target := filepath.Join(dir, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, data, 0o644); err != nil {
		t.Fatal(err)
	}
	entry := generatorFile{Path: path, Bytes: int64(len(data)), SHA256: sha256Hex(data)}
	for i := range m.Files {
		if m.Files[i].Path == path {
			m.Files[i] = entry
			return
		}
	}
	m.Files = append(m.Files, entry)
	slices.SortFunc(m.Files, func(a, b generatorFile) int { return strings.Compare(a.Path, b.Path) })
}

// appendGeneratorTestLine writes body as line's body file in the copy in dir, appends line, with
// the body's size, to the copy's deliveries.jsonl, and gives m both files entries.
func appendGeneratorTestLine(t *testing.T, dir string, m *generatorManifest, line generatorTestLine, body []byte) {
	t.Helper()
	index, err := os.ReadFile(filepath.Join(dir, "deliveries.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	line.Bytes = int64(len(body))
	encoded, err := json.Marshal(line)
	if err != nil {
		t.Fatal(err)
	}
	setGeneratorTestFile(t, dir, m, line.Body, body)
	setGeneratorTestFile(t, dir, m, "deliveries.jsonl", append(append(index, encoded...), '\n'))
}

// pointGeneratorTestLine makes the line of the copy in dir that names body name absent instead, and
// gives manifest.json's deliveries.jsonl entry the changed file, so that only the line is wrong.
func pointGeneratorTestLine(t *testing.T, dir, body, absent string) {
	t.Helper()
	index, err := os.ReadFile(filepath.Join(dir, "deliveries.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	changed := bytes.Replace(index, []byte(`"body":"`+body+`"`), []byte(`"body":"`+absent+`"`), 1)
	if bytes.Equal(changed, index) {
		t.Fatalf("no line names %s", body)
	}
	rewriteGeneratorTestManifest(t, dir, func(m *generatorManifest) {
		setGeneratorTestFile(t, dir, m, "deliveries.jsonl", changed)
	})
}

// generatorTestRow is a line a test adds to a copy of the committed corpus: large, of a phase, a
// minute template. Every row the generator writes so is supplemental, and a row with neither large
// nor a phase is a delivery at the mix, template or not.
type generatorTestRow struct {
	large    bool
	phase    string
	template bool
}

// supplementGeneratorTestCorpus adds rows to the copy in dir as the generator adds its supplemental
// bodies, each with its entry of large_bodies: row i is delivery 10001+i, a GitHub check_run
// completed line at the end of deliveries.jsonl whose body, bodies/<n>.json, is a JSON document of
// under 100 bytes, far below the generator's check_run payload. It returns each row's body by its
// path.
func supplementGeneratorTestCorpus(t *testing.T, dir string, rows ...generatorTestRow) map[string][]byte {
	t.Helper()
	bodies := make(map[string][]byte, len(rows))
	rewriteGeneratorTestManifest(t, dir, func(m *generatorManifest) {
		for i, row := range rows {
			n := 10_001 + i
			line := generatorTestLine{
				Delivery: n, Route: "github", Event: "check_run", Action: "completed",
				Large: row.large, Phase: row.phase, Template: row.template, Body: fmt.Sprintf("bodies/%05d.json", n),
				Headers: map[string]string{"Content-Type": "application/json", "X-GitHub-Event": "check_run"},
			}
			body := fmt.Appendf(nil, `{"action":"completed","check_run":{"output":{"text":"supplemental %d"}}}`, n)
			appendGeneratorTestLine(t, dir, m, line, body)
			m.LargeBodies = append(m.LargeBodies, generatorLargeBody{
				Delivery: n, Event: line.Event, Bytes: int64(len(body)), Phase: row.phase, Template: row.template,
			})
			bodies[line.Body] = body
		}
	})
	return bodies
}

// The replay reads the generator's corpus as the generator writes it: each line of
// deliveries.jsonl is sent on its listener route with its headers and its body byte for byte,
// signed again with the run's secrets and never with the manifest's test secret, and the real
// handlers answer each one 2xx. The handlers also write an envoy.webhook line for each delivery,
// naming the route, event, action and hook its deliveries.jsonl line gives, a GitHub action and a
// Slack kind as each handler reads it from the body and not from that line, so a route that answers
// 2xx and reads nothing writes a line the corpus does not name. The push, the Slack message and the
// Slack mention of the captured mix are each in the corpus, and the handlers publish each one.
//
//nolint:paralleltest // eventlinetest.Install sets the process's one eventline Log, which every webhook handler in the test binary writes to.
func TestTheReplayReadsTheGeneratorsCorpus(t *testing.T) {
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
	budget := bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil)
	webhookLines := eventlinetest.Install(t, eventline.Listener, "corpus-replay", time.Hour)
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
	result, err := ReplayCorpus(context.Background(), copyGeneratorTestCorpus(t), ReplayConfig{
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

	// The envoy.webhook line of each delivery, as the handlers write it: the labels they read and
	// the result they came to. A GitHub delivery's hook is its X-GitHub-Hook-ID, which the replay
	// sends as its line gives it; a Slack delivery's line names no hook, and a delivery whose payload
	// carries no action, which the corpus writes as none, names no action.
	type handled struct{ route, event, action, hook, result string }
	counts := map[handled]int{}
	observed := 0
	for _, entry := range webhookLines.Entries(t) {
		if entry["event"] != "envoy.webhook" {
			continue
		}
		field := func(key string) string {
			value, _ := entry[key].(string)
			return value
		}
		counts[handled{field("route"), field("webhook_event"), field("action"), field("hook"), field("result")}]++
		if field("observation") != "" {
			observed++
		}
	}
	want := map[handled]int{}
	for _, line := range lines {
		action, hook := line.Action, ""
		if action == "none" {
			action = ""
		}
		if line.Route == "github" {
			hook = line.Headers["X-GitHub-Hook-ID"]
		}
		want[handled{route: line.Route, event: line.Event, action: action, hook: hook}]++
	}
	labelled, byResult := map[handled]int{}, map[string]int{}
	for key, n := range counts {
		byResult[key.result] += n
		key.result = ""
		labelled[key] += n
	}
	if !maps.Equal(labelled, want) {
		t.Errorf("the handlers wrote deliveries by route, event, action and hook as %v, and the lines give %v", labelled, want)
	}
	// A line's stored result is either a publish the stream stored or an observation the CI
	// record took, so the two together bound it; a check run's line names what the record made of
	// its observation.
	stored := byResult[string(eventline.WebhookStored)]
	if published, checks := sink.published.Load(), sink.checks.Load(); published+checks < int64(stored) || checks < int64(observed) {
		t.Errorf("the handlers wrote %d deliveries stored and %d check runs observed, and the publisher took %d envelopes and the CI record %d observations",
			stored, observed, published, checks)
	}
	// The captured mix brings a push, which carries no action, a Slack message and a Slack
	// mention: the reduction keeps a line of each, and the real handlers publish each one.
	for _, pair := range []handled{
		{route: "github", event: "push"},
		{route: "slack", event: "message"},
		{route: "slack", event: "mention"},
	} {
		lined, published := 0, 0
		for key, n := range want {
			if key.route == pair.route && key.event == pair.event && key.action == pair.action {
				lined += n
			}
		}
		for key, n := range counts {
			if key.route == pair.route && key.event == pair.event && key.action == pair.action && key.result == string(eventline.WebhookStored) {
				published += n
			}
		}
		if lined == 0 || published != lined {
			t.Errorf("%s/%s with no action: %d lines, of which the real handler published %d; want at least one line, each published", pair.route, pair.event, lined, published)
		}
	}
}

// Nothing of a copy of the generator's corpus that differs from its manifest is sent, staged or
// reduced: the replay, the staging and reduce refuse it, naming the file, before any request or
// write. A supplemental line and its body are checked as a delivery at the mix is, before either is
// left out of the replay and the reduction.
func TestAGeneratorCorpusFileThatDiffersFromItsManifestIsRefused(t *testing.T) {
	t.Parallel()
	if _, _, err := LoadAndVerifyCorpus(copyGeneratorTestCorpus(t)); err != nil {
		t.Fatalf("the unchanged copy is refused: %v", err)
	}
	body := readGeneratorTestLines(t, generatorTestCorpus)[0].Body
	const supplementalBody = "bodies/10001.json" // the body of supplementGeneratorTestCorpus's first row
	supplement := func(t *testing.T, dir string) {
		t.Helper()
		supplementGeneratorTestCorpus(t, dir, generatorTestRow{large: true, phase: "ci-lane"})
		if _, _, err := LoadAndVerifyCorpus(dir); err != nil {
			t.Fatalf("the supplemented copy is refused before its change: %v", err)
		}
	}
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
			pointGeneratorTestLine(t, dir, body, "bodies/99999.json")
		}},
		{"a missing body file", body, func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, filepath.FromSlash(body))); err != nil {
				t.Fatal(err)
			}
		}},
		{"a changed supplemental body", supplementalBody, func(t *testing.T, dir string) {
			supplement(t, dir)
			flip(t, filepath.Join(dir, filepath.FromSlash(supplementalBody)))
		}},
		{"a changed supplemental line", "deliveries.jsonl", func(t *testing.T, dir string) {
			supplement(t, dir)
			index := filepath.Join(dir, "deliveries.jsonl")
			data, err := os.ReadFile(index)
			if err != nil {
				t.Fatal(err)
			}
			at := bytes.LastIndex(data, []byte(`"phase":"ci-lane"`))
			if at < 0 {
				t.Fatal("deliveries.jsonl holds no supplemental line")
			}
			data[at+len(`"phase":"`)] ^= 1 // Same length: only the hash can catch this change.
			if err := os.WriteFile(index, data, 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"a supplemental line naming a body that files lacks", "bodies/99998.json", func(t *testing.T, dir string) {
			supplement(t, dir)
			pointGeneratorTestLine(t, dir, supplementalBody, "bodies/99998.json")
		}},
		{"a missing supplemental body file", supplementalBody, func(t *testing.T, dir string) {
			supplement(t, dir)
			if err := os.Remove(filepath.Join(dir, filepath.FromSlash(supplementalBody))); err != nil {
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
			out := filepath.Join(t.TempDir(), "reduced")
			if _, _, err := reduceGeneratorCorpus(dir, out, 1<<20); err == nil || !strings.Contains(err.Error(), tc.file) {
				t.Fatalf("reduce: got %v, want a refusal naming %s", err, tc.file)
			}
			if _, err := os.Stat(out); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("reduce made %s before its refusal (%v)", out, err)
			}
		})
	}
}

// A supplemental line, large or of a phase and however small its body, is verified with the rest
// of the corpus and then left out: the replay sends the deliveries at the mix, in the order it sends
// the corpus without the supplement at the same seed, rate and duration, and reduce keeps no
// supplemental line or body.
func TestTheReplayAndReduceTakeOnlyTheGeneratorsDeliveriesAtTheMix(t *testing.T) {
	t.Parallel()
	committed := readGeneratorTestLines(t, generatorTestCorpus)
	committedIndex, err := os.ReadFile(filepath.Join(generatorTestCorpus, "deliveries.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(generatorTestCorpus, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	committedManifest, err := parseGeneratorManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	if committedManifest.Reduced == nil {
		t.Fatal("the committed corpus names no reduction, and so no body bound to reduce it at again")
	}
	dir := copyGeneratorTestCorpus(t)
	supplemental := supplementGeneratorTestCorpus(t, dir,
		generatorTestRow{large: true, phase: "ci-lane", template: true},
		generatorTestRow{large: true, phase: "ci-lane"},
		generatorTestRow{phase: "ci-lane"},
		generatorTestRow{large: true},
	)

	manifest, files, err := LoadAndVerifyCorpus(dir)
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, file := range manifest.Files {
		listed[file.Path] = true
	}
	for path, body := range supplemental {
		if !listed[path] || !bytes.Equal(files[path], body) {
			t.Errorf("the supplemental body %s is not among the verified files", path)
		}
	}
	if len(manifest.Deliveries) != len(committed) {
		t.Fatalf("the replay takes %d deliveries, want the %d at the mix", len(manifest.Deliveries), len(committed))
	}
	for i, d := range manifest.Deliveries {
		if d.BodyFile != committed[i].Body {
			t.Errorf("the replay's delivery %d is %s, want the line at the mix %s", i, d.BodyFile, committed[i].Body)
		}
	}

	// As many sends as the supplemented copy has lines would reach each of its lines, were the
	// replay to take them all.
	sends := len(committed) + len(supplemental)
	replay := func(corpus string) (ReplayResult, [][]byte) {
		t.Helper()
		var mu sync.Mutex
		var bodies [][]byte
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			bodies = append(bodies, body)
			mu.Unlock()
			w.WriteHeader(http.StatusAccepted)
		}))
		defer server.Close()
		clock := &replayTestClock{now: time.Now().UTC()}
		result, err := ReplayCorpus(context.Background(), corpus, ReplayConfig{
			BaseURL: server.URL, GitHubSecret: "g", SlackSecret: "s",
			RatePerSec: float64(sends), Duration: time.Second, Seed: 1, Client: server.Client(),
			Now: clock.Now, Sleep: clock.Sleep,
		})
		if err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		defer mu.Unlock()
		return result, bodies
	}
	plain, _ := replay(copyGeneratorTestCorpus(t))
	result, sent := replay(dir)
	if result.Sent != sends || len(sent) != sends || plain.Sent != sends {
		t.Fatalf("sent %d in %d requests, and %d without the supplement; want %d each", result.Sent, len(sent), plain.Sent, sends)
	}
	for i, got := range result.Deliveries {
		if want := plain.Deliveries[i]; got.Route != want.Route || got.Event != want.Event || got.Action != want.Action {
			t.Errorf("send %d was %s %s %s, and without the supplement it is %s %s %s", i, got.Route, got.Event, got.Action, want.Route, want.Event, want.Action)
		}
	}
	atMix := map[string]bool{}
	for _, line := range committed {
		atMix[string(files[line.Body])] = true
	}
	supplementalPaths := map[string]string{}
	for path, body := range supplemental {
		supplementalPaths[string(body)] = path
	}
	for i, body := range sent {
		if path, ok := supplementalPaths[string(body)]; ok {
			t.Errorf("request %d carried the supplemental body %s", i, path)
		} else if !atMix[string(body)] {
			t.Errorf("request %d carried a body of no delivery at the mix", i)
		}
	}

	out := filepath.Join(t.TempDir(), "reduced")
	_, kept, err := reduceGeneratorCorpus(dir, out, committedManifest.Reduced.MaxBodyBytes)
	if err != nil {
		t.Fatal(err)
	}
	index, err := os.ReadFile(filepath.Join(out, "deliveries.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	// The committed corpus is a reduction at that bound, so its lines are what reduce keeps again.
	if kept != len(committed) || !bytes.Equal(index, committedIndex) {
		t.Errorf("reduce kept %d deliveries in a deliveries.jsonl of %d bytes, want the committed %d lines of %d bytes byte for byte", kept, len(index), len(committed), len(committedIndex))
	}
	for path := range supplemental {
		if _, err := os.Stat(filepath.Join(out, filepath.FromSlash(path))); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("reduce wrote the supplemental body %s (%v)", path, err)
		}
	}
	reducedRaw, err := os.ReadFile(filepath.Join(out, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	reduced, err := parseGeneratorManifest(reducedRaw)
	if err != nil {
		t.Fatal(err)
	}
	if reduced.Deliveries != len(committed) || len(reduced.LargeBodies) != 0 {
		t.Errorf("the reduction gives %d deliveries and %d large bodies, want %d and none", reduced.Deliveries, len(reduced.LargeBodies), len(committed))
	}
	if _, _, err := LoadAndVerifyCorpus(out); err != nil {
		t.Errorf("the reduction is refused: %v", err)
	}
}

// A corpus whose lines are all supplemental holds no delivery a replay can send: the reader refuses
// it, so neither the replay, the staging nor reduce takes it, and no request is made.
func TestAGeneratorCorpusWithNoDeliveryAtTheMixIsRefused(t *testing.T) {
	t.Parallel()
	dir := copyGeneratorTestCorpus(t)
	supplementGeneratorTestCorpus(t, dir,
		generatorTestRow{large: true, phase: "ci-lane", template: true},
		generatorTestRow{large: true, phase: "ci-lane"},
	)
	rewriteGeneratorTestManifest(t, dir, func(m *generatorManifest) {
		index, err := os.ReadFile(filepath.Join(dir, "deliveries.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		var supplemental []byte
		for _, line := range bytes.SplitAfter(index, []byte{'\n'}) {
			if bytes.Contains(line, []byte(`"phase":"ci-lane"`)) {
				supplemental = append(supplemental, line...)
			}
		}
		setGeneratorTestFile(t, dir, m, "deliveries.jsonl", supplemental)
		m.Deliveries = 0
	})
	const refusal = "no delivery at the mix"
	if _, _, err := LoadAndVerifyCorpus(dir); err == nil || !strings.Contains(err.Error(), refusal) {
		t.Fatalf("load: got %v, want a refusal for %s", err, refusal)
	}
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.Error(w, "no request was expected", http.StatusTeapot)
	}))
	defer server.Close()
	_, err := ReplayCorpus(context.Background(), dir, ReplayConfig{
		BaseURL: server.URL, GitHubSecret: "g", SlackSecret: "s", RatePerSec: 1, Duration: time.Second, Client: server.Client(),
	})
	if err == nil || !strings.Contains(err.Error(), refusal) {
		t.Fatalf("replay: got %v, want a refusal for %s", err, refusal)
	}
	_, err = stageCorpus(context.Background(), storageTestClient(server), dir, "test-bucket", "results", "generator")
	if err == nil || !strings.Contains(err.Error(), refusal) {
		t.Fatalf("stage: got %v, want a refusal for %s", err, refusal)
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("the corpus caused %d requests before its refusal", got)
	}
	out := filepath.Join(t.TempDir(), "reduced")
	if _, _, err := reduceGeneratorCorpus(dir, out, 1<<20); err == nil || !strings.Contains(err.Error(), refusal) {
		t.Fatalf("reduce: got %v, want a refusal for %s", err, refusal)
	}
	if _, err := os.Stat(out); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("reduce made %s before its refusal (%v)", out, err)
	}
}

// The reader counts the lines at the mix, those with neither large nor a phase whatever their
// template, apart from the supplemental lines: a manifest whose deliveries and large bodies add up
// to the lines but split them otherwise is refused before any send, stage or reduction.
func TestTheGeneratorCorpusCountsItsMixAndSupplementApart(t *testing.T) {
	t.Parallel()
	// toMix moves n of the large bodies supplementGeneratorTestCorpus listed into deliveries.
	toMix := func(n int) func(*generatorManifest) {
		return func(m *generatorManifest) {
			m.Deliveries += n
			m.LargeBodies = m.LargeBodies[:len(m.LargeBodies)-n]
		}
	}
	for _, tc := range []struct {
		name     string
		rows     []generatorTestRow
		change   func(*generatorManifest)
		accepted bool
	}{
		{"a phase-only line counted at the mix", []generatorTestRow{{phase: "ci-lane"}}, toMix(1), false},
		{"a large line of no phase counted at the mix", []generatorTestRow{{large: true}}, toMix(1), false},
		{"a supplemental line counted at the mix", []generatorTestRow{{large: true, phase: "ci-lane", template: true}, {large: true, phase: "ci-lane"}}, toMix(1), false},
		{"a delivery at the mix counted as supplemental", []generatorTestRow{{large: true, phase: "ci-lane"}}, func(m *generatorManifest) {
			m.Deliveries--
			m.LargeBodies = append(m.LargeBodies, m.LargeBodies[0])
		}, false},
		{"a template line of neither large nor a phase counted as supplemental", []generatorTestRow{{template: true}}, func(*generatorManifest) {}, false},
		{"a template line of neither large nor a phase counted at the mix", []generatorTestRow{{template: true}}, toMix(1), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := copyGeneratorTestCorpus(t)
			supplementGeneratorTestCorpus(t, dir, tc.rows...)
			var deliveries int
			rewriteGeneratorTestManifest(t, dir, func(m *generatorManifest) {
				tc.change(m)
				deliveries = m.Deliveries
			})
			manifest, _, err := LoadAndVerifyCorpus(dir)
			out := filepath.Join(t.TempDir(), "reduced")
			_, _, reduceErr := reduceGeneratorCorpus(dir, out, 1<<20)
			if tc.accepted {
				if err != nil || reduceErr != nil {
					t.Fatalf("load: %v; reduce: %v; want both to accept the corpus", err, reduceErr)
				}
				if len(manifest.Deliveries) != deliveries {
					t.Fatalf("the replay takes %d deliveries, want the %d at the mix", len(manifest.Deliveries), deliveries)
				}
				return
			}
			const refusal = "lines at the mix"
			if err == nil || !strings.Contains(err.Error(), refusal) {
				t.Fatalf("load: got %v, want a refusal of the count of %s", err, refusal)
			}
			if reduceErr == nil || !strings.Contains(reduceErr.Error(), refusal) {
				t.Fatalf("reduce: got %v, want a refusal of the count of %s", reduceErr, refusal)
			}
			if _, err := os.Stat(out); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("reduce made %s before its refusal (%v)", out, err)
			}
		})
	}
}

// The reader keeps each supplemental line's and large body's phase and template as the generator
// writes them. Reduction preserves ci_lane_phase when present and adds none when absent, while
// leaving supplemental bodies out.
func TestTheGeneratorCorpusKeepsPhaseAndTemplate(t *testing.T) {
	t.Parallel()
	rows := []generatorTestRow{
		{large: true, phase: "ci-lane", template: true},
		{large: true, phase: "ci-lane", template: true},
		{large: true, phase: "ci-lane"},
	}
	dir := copyGeneratorTestCorpus(t)
	supplementGeneratorTestCorpus(t, dir, rows...)
	// The phase as the generator describes it: the minutes, chunk and text field of its constants,
	// the bytes of the rows that are no template, and as its source the payload of the rows' pair.
	var phase generatorPhase
	rewriteGeneratorTestManifest(t, dir, func(m *generatorManifest) {
		phase = generatorPhase{Minutes: 61, ChunkBytes: 128 << 10, PaddingField: "check_run.output.text"}
		for _, p := range m.Payloads {
			if p.Route == "github" && p.Event == "check_run" && p.Action == "completed" {
				phase.Source, phase.SourceSHA256 = p.File, p.SHA256
			}
		}
		for _, body := range m.LargeBodies {
			if !body.Template {
				phase.BodyBytes += body.Bytes
			}
		}
		m.CILanePhase = &phase
	})
	if phase.Source == "" {
		t.Fatal("the committed corpus has no payload of github check_run completed")
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	raw, err := root.ReadFile("manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	corpus, err := verifyGeneratorCorpus(root, raw)
	if err != nil {
		t.Fatal(err)
	}
	var lines, bodies []generatorTestRow
	for _, d := range corpus.deliveries {
		if !d.atMix() {
			lines = append(lines, generatorTestRow{large: d.Large, phase: d.Phase, template: d.Template})
		}
	}
	for _, b := range corpus.manifest.LargeBodies {
		bodies = append(bodies, generatorTestRow{large: true, phase: b.Phase, template: b.Template})
	}
	if !slices.Equal(lines, rows) || !slices.Equal(bodies, rows) {
		t.Errorf("the reader holds the supplemental lines as %+v and the large bodies as %+v, want %+v", lines, bodies, rows)
	}
	if got := corpus.manifest.CILanePhase; got == nil || *got != phase {
		t.Errorf("the reader holds ci_lane_phase as %+v, want %+v", got, phase)
	}

	out := filepath.Join(t.TempDir(), "reduced")
	if _, _, err := reduceGeneratorCorpus(dir, out, 1<<20); err != nil {
		t.Fatal(err)
	}
	raw, err = os.ReadFile(filepath.Join(out, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var reduced generatorManifest
	if err := json.Unmarshal(raw, &reduced); err != nil {
		t.Fatal(err)
	}
	if got := reduced.CILanePhase; got == nil || *got != phase {
		t.Errorf("the reduction's ci_lane_phase is %+v, want %+v", got, phase)
	}
	if len(reduced.LargeBodies) != 0 {
		t.Errorf("the reduction's large_bodies is %+v, want none", reduced.LargeBodies)
	}

	t.Run("a manifest without ci_lane_phase", func(t *testing.T) {
		dir := copyGeneratorTestCorpus(t)
		rewriteGeneratorTestManifest(t, dir, func(m *generatorManifest) { m.CILanePhase = nil })
		out := filepath.Join(t.TempDir(), "reduced")
		if _, _, err := reduceGeneratorCorpus(dir, out, 1<<20); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(filepath.Join(out, "manifest.json"))
		if err != nil {
			t.Fatal(err)
		}
		var values map[string]json.RawMessage
		if err := json.Unmarshal(raw, &values); err != nil {
			t.Fatal(err)
		}
		if phase, present := values["ci_lane_phase"]; present {
			t.Errorf("reduce wrote ci_lane_phase %s from a manifest that has none", phase)
		}
	})
}

// The reader checks each derived payload's metadata by its route: a GitHub derivation names the
// octokit schema of its event and action, and a Slack derivation, which no octokit schema
// describes, names the empty schema; each names its source and the files entry of its bytes. The
// cases change the committed corpus's own derivations: its GitHub one, and the Slack mention the
// generator derived from the recorded Slack payload of the captured mix. reduce keeps both as
// written, and their bytes unchanged.
func TestTheGeneratorCorpusChecksDerivedPayloadsByRoute(t *testing.T) {
	t.Parallel()
	// derived returns the indices in m of the committed corpus's derived GitHub payload and of its
	// derived Slack payload, which is the mention with the empty schema whose source is the
	// corpus's recorded Slack payload.
	derived := func(t *testing.T, m *generatorManifest) (github, slack int) {
		t.Helper()
		github = slices.IndexFunc(m.Payloads, func(p generatorPayload) bool { return p.Route == "github" && p.Derived != nil })
		slack = slices.IndexFunc(m.Payloads, func(p generatorPayload) bool { return p.Route == "slack" && p.Derived != nil })
		source := slices.IndexFunc(m.Payloads, func(p generatorPayload) bool { return p.Route == "slack" && p.Derived == nil })
		if github < 0 || slack < 0 || source < 0 {
			t.Fatal("the committed corpus has no derived GitHub payload, no derived Slack payload or no recorded Slack payload")
		}
		if s, r := m.Payloads[slack], m.Payloads[source]; s.Event != "mention" || s.Action != "none" || s.Derived.Schema != "" || s.Derived.From != r.File || s.Derived.FromSHA256 != r.SHA256 {
			t.Fatalf("the committed Slack derivation is %s/%s from %s (%s) with the schema %q; want the mention/none, with the empty schema, from the recorded Slack payload %s (%s)",
				s.Event, s.Action, s.Derived.From, s.Derived.FromSHA256, s.Derived.Schema, r.File, r.SHA256)
		}
		return github, slack
	}
	// sourceSchema is the octokit schema of the recorded pair a GitHub derivation was made from,
	// <event>-<action>.json, which is not the derivation's own.
	sourceSchema := func(p *generatorPayload) string {
		event, action, _ := strings.Cut(strings.TrimSuffix(p.Derived.From, ".json"), "-")
		return event + "/" + action + ".schema.json"
	}
	for _, tc := range []struct {
		name    string
		change  func(github, slack *generatorPayload)
		refused string // the route whose payload the refusal names; empty where the reader accepts
	}{
		{"the committed GitHub and Slack derived metadata", func(_, _ *generatorPayload) {}, ""},
		{"a Slack derivation that names an octokit schema", func(_, s *generatorPayload) { s.Derived.Schema = "app_mention/event.schema.json" }, "slack"},
		{"a GitHub derivation with the empty schema", func(g, _ *generatorPayload) { g.Derived.Schema = "" }, "github"},
		{"a GitHub derivation that names its source's schema", func(g, _ *generatorPayload) { g.Derived.Schema = sourceSchema(g) }, "github"},
		{"a Slack derivation with no source", func(_, s *generatorPayload) { s.Derived.From = "" }, "slack"},
		{"a GitHub derivation with no source SHA-256", func(g, _ *generatorPayload) { g.Derived.FromSHA256 = "" }, "github"},
		{"a derived payload whose file is no files entry", func(_, s *generatorPayload) { s.File = "payloads/derived/absent.json" }, "slack"},
		{"a derived payload whose SHA-256 is not its file's", func(g, _ *generatorPayload) { g.SHA256 = sha256Hex([]byte("another payload")) }, "github"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := copyGeneratorTestCorpus(t)
			var payloads map[string]generatorPayload
			rewriteGeneratorTestManifest(t, dir, func(m *generatorManifest) {
				g, s := derived(t, m)
				tc.change(&m.Payloads[g], &m.Payloads[s])
				payloads = map[string]generatorPayload{"github": m.Payloads[g], "slack": m.Payloads[s]}
			})
			_, _, err := LoadAndVerifyCorpus(dir)
			if tc.refused != "" {
				p := payloads[tc.refused]
				if pair := p.Route + "/" + p.Event + "/" + p.Action; err == nil || !strings.Contains(err.Error(), pair) {
					t.Fatalf("got %v, want a refusal naming %s", err, pair)
				}
				return
			}
			if err != nil {
				t.Fatalf("valid derived payload metadata is refused: %v", err)
			}
			out := filepath.Join(t.TempDir(), "reduced")
			if _, _, err := reduceGeneratorCorpus(dir, out, 1<<20); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(filepath.Join(out, "manifest.json"))
			if err != nil {
				t.Fatal(err)
			}
			reduced, err := parseGeneratorManifest(raw)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range payloads {
				i := slices.IndexFunc(reduced.Payloads, func(p generatorPayload) bool {
					return p.Route == want.Route && p.Event == want.Event && p.Action == want.Action
				})
				want.Deliveries = 1
				if i < 0 || !reflect.DeepEqual(reduced.Payloads[i], want) {
					t.Errorf("the reduction does not keep the derived payload of %s/%s/%s as written", want.Route, want.Event, want.Action)
					continue
				}
				data, err := os.ReadFile(filepath.Join(out, filepath.FromSlash(want.File)))
				if err != nil || sha256Hex(data) != want.SHA256 {
					t.Errorf("the reduction's %s is not the derived payload's bytes (%v)", want.File, err)
				}
			}
		})
	}
}
