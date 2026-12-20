package envoyload

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/webhook"
)

func replayFixtureDirs() (string, string) {
	return filepath.Join("..", "..", "scripts", "fixtures", "github"), filepath.Join("testdata", "slack")
}

func replayFixtureCorpus(t *testing.T) (string, CorpusManifest) {
	t.Helper()
	github, slack := replayFixtureDirs()
	dir := t.TempDir()
	manifest, err := BuildFixtureCorpus(github, slack, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	return dir, manifest
}

func writeReplayManifest(t *testing.T, dir string, manifest CorpusManifest) {
	t.Helper()
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), append(raw, '\n'), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestTheFixtureCorpusIsTheCommittedFixturesByteForByte(t *testing.T) {
	t.Parallel()
	dir, built := replayFixtureCorpus(t)
	manifest, files, err := LoadAndVerifyCorpus(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(manifest, built) || manifest.Schema != 1 || manifest.Source != "fixtures" {
		t.Fatalf("loaded manifest differs from built manifest: %+v", manifest)
	}
	if len(GitHubFixtureEvents) != 33 || len(SlackFixtureEvents) != 5 || len(manifest.Deliveries) != 38 || len(manifest.Files) != 38 {
		t.Fatalf("fixture coverage: GitHub=%d Slack=%d files=%d deliveries=%d, want 33, 5, 38, 38", len(GitHubFixtureEvents), len(SlackFixtureEvents), len(manifest.Files), len(manifest.Deliveries))
	}
	github, slack := replayFixtureDirs()
	byPath := make(map[string]CorpusDelivery)
	for _, delivery := range manifest.Deliveries {
		if _, exists := byPath[delivery.BodyFile]; exists {
			t.Fatalf("duplicate delivery for %s", delivery.BodyFile)
		}
		byPath[delivery.BodyFile] = delivery
	}
	for _, source := range []struct {
		dir      string
		provider string
		pattern  string
		events   map[string]CorpusFixtureMeta
	}{
		{github, "github", "*.json", GitHubFixtureEvents},
		{slack, "slack", "slack-*.json", SlackFixtureEvents},
	} {
		paths, err := filepath.Glob(filepath.Join(source.dir, source.pattern))
		if err != nil {
			t.Fatal(err)
		}
		if len(paths) != len(source.events) {
			t.Fatalf("%s: %d fixtures, %d mappings", source.provider, len(paths), len(source.events))
		}
		for _, original := range paths {
			body, err := os.ReadFile(original)
			if err != nil {
				t.Fatal(err)
			}
			name := filepath.Base(original)
			meta, mapped := source.events[name]
			if !mapped {
				t.Fatalf("unmapped fixture %s", original)
			}
			bodyPath := "bodies/" + source.provider + "/" + name
			got := files[bodyPath]
			if !bytes.Equal(got, body) {
				t.Fatalf("%s changed: original SHA-256 %x, corpus SHA-256 %x", original, sha256.Sum256(body), sha256.Sum256(got))
			}
			delivery, exists := byPath[bodyPath]
			if !exists || delivery.Route != meta.Route || delivery.Event != meta.Event || delivery.Action != meta.Action || delivery.BodySHA256 != fmt.Sprintf("%x", sha256.Sum256(body)) || delivery.BodyBytes != int64(len(body)) {
				t.Fatalf("%s metadata: %+v; map: %+v", original, delivery, meta)
			}
			var payload struct {
				Action string `json:"action"`
				Type   string `json:"type"`
				Event  struct {
					Type string `json:"type"`
				} `json:"event"`
			}
			if err := json.Unmarshal(body, &payload); err != nil {
				t.Fatal(err)
			}
			if source.provider == "github" {
				if payload.Action != meta.Action || delivery.Headers["X-GitHub-Event"] != meta.Event || delivery.Headers["X-GitHub-Delivery"] == "" {
					t.Fatalf("%s action or GitHub headers differ from fixture metadata", name)
				}
			} else if payload.Type != meta.Event || payload.Event.Type != meta.Action {
				t.Fatalf("%s Slack types differ: outer %q, inner %q, metadata %+v", name, payload.Type, payload.Event.Type, meta)
			}
		}
	}
	for _, file := range manifest.Files {
		if file.SHA256 != fmt.Sprintf("%x", sha256.Sum256(files[file.Path])) || file.Bytes != int64(len(files[file.Path])) {
			t.Fatalf("file entry differs from its bytes: %+v", file)
		}
	}
	unnamed := manifest
	unnamed.Name = ""
	raw, err := json.MarshalIndent(unnamed, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	wantName := fmt.Sprintf("fixtures-%x", sha256.Sum256(append(raw, '\n')))
	if manifest.Name != wantName {
		t.Fatalf("name %q, want content-derived %q", manifest.Name, wantName)
	}
	other, again := replayFixtureCorpus(t)
	if again.Name != manifest.Name {
		t.Fatalf("identical fixtures changed name: %q, %q", manifest.Name, again.Name)
	}
	secondRaw, err := os.ReadFile(filepath.Join(other, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(files["manifest.json"], secondRaw) {
		t.Fatal("identical fixtures produced different manifest bytes")
	}
	t.Run("optional-byte-counts-and-extra-fields", func(t *testing.T) {
		t.Parallel()
		dir, manifest := replayFixtureCorpus(t)
		raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
		if err != nil {
			t.Fatal(err)
		}
		var document map[string]any
		if err := json.Unmarshal(raw, &document); err != nil {
			t.Fatal(err)
		}
		for _, value := range document["files"].([]any) {
			delete(value.(map[string]any), "bytes")
		}
		for _, value := range document["deliveries"].([]any) {
			delete(value.(map[string]any), "body_bytes")
		}
		document["future_metadata"] = "kept in the staged manifest"
		raw, err = json.Marshal(document)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "manifest.json"), raw, 0644); err != nil {
			t.Fatal(err)
		}
		got, files, err := LoadAndVerifyCorpus(dir)
		if err != nil {
			t.Fatal(err)
		}
		if got.Source != "fixtures" || len(got.Deliveries) != len(manifest.Deliveries) || !bytes.Equal(files["manifest.json"], raw) {
			t.Fatal("optional byte counts or unknown metadata changed the corpus")
		}
		file := manifest.Deliveries[0].BodyFile
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(file)), []byte("{}"), 0644); err != nil {
			t.Fatal(err)
		}
		if _, _, err := LoadAndVerifyCorpus(dir); err == nil || !strings.Contains(err.Error(), file) {
			t.Fatalf("omitted byte counts bypassed hash verification: %v", err)
		}
	})
	for _, provider := range []string{"github", "slack"} {
		t.Run("unmapped-"+provider, func(t *testing.T) {
			t.Parallel()
			gh, sl := t.TempDir(), t.TempDir()
			for _, fixture := range []struct{ source, target, name string }{
				{github, gh, "push.json"}, {slack, sl, "slack-url-verification.json"},
			} {
				body, err := os.ReadFile(filepath.Join(fixture.source, fixture.name))
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(fixture.target, fixture.name), body, 0644); err != nil {
					t.Fatal(err)
				}
			}
			where, name := gh, "unmapped.json"
			if provider == "slack" {
				where, name = sl, "slack-unmapped.json"
			}
			if err := os.WriteFile(filepath.Join(where, name), []byte("{}"), 0644); err != nil {
				t.Fatal(err)
			}
			if _, err := BuildFixtureCorpus(gh, sl, t.TempDir(), "test"); err == nil || !strings.Contains(err.Error(), name) {
				t.Fatalf("unmapped fixture %q: got %v", name, err)
			}
		})
	}
}

func TestAStagedCorpusFileThatDiffersFromItsManifestIsRefused(t *testing.T) {
	t.Parallel()
	dir, manifest := replayFixtureCorpus(t)
	file := manifest.Files[len(manifest.Files)-1]
	bodyPath := filepath.Join(dir, filepath.FromSlash(file.Path))
	original, err := os.ReadFile(bodyPath)
	if err != nil {
		t.Fatal(err)
	}
	tampered := bytes.Clone(original)
	tampered[len(tampered)/2] ^= 1 // Same length: only the hash can catch this change.
	if err := os.WriteFile(bodyPath, tampered, 0644); err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int64
	var uploads sync.Map
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		q := r.URL.Query()
		name := q.Get("name")
		if r.Method != http.MethodPost || q.Get("ifGenerationMatch") != "0" || !strings.HasPrefix(name, "in/results/envoy-harness/corpus/fixtures/") {
			t.Errorf("unexpected upload: %s %s", r.Method, r.URL)
			http.Error(w, "unexpected upload", http.StatusBadRequest)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		if _, duplicate := uploads.LoadOrStore(name, body); duplicate {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(StorageObject{Name: name, Bucket: "test-bucket", Generation: 1, Size: uint64(len(body))})
	}))
	defer server.Close()
	client := storageTestClient(server)
	checkMismatch := func(what string, err error) {
		t.Helper()
		actualHash := fmt.Sprintf("%x", sha256.Sum256(tampered))
		if err == nil || !strings.Contains(err.Error(), file.Path) || !strings.Contains(err.Error(), file.SHA256) || !strings.Contains(err.Error(), actualHash) {
			t.Fatalf("%s: got %v, want path and both SHA-256 values", what, err)
		}
	}
	_, _, err = LoadAndVerifyCorpus(dir)
	checkMismatch("verify", err)
	_, err = ReplayCorpus(context.Background(), dir, ReplayConfig{BaseURL: server.URL, GitHubSecret: "g", SlackSecret: "s", RatePerSec: 1, Duration: time.Second})
	checkMismatch("replay", err)
	_, err = stageCorpus(context.Background(), client, dir, "test-bucket", "results", "fixtures")
	checkMismatch("stage", err)
	if got := requests.Load(); got != 0 {
		t.Fatalf("tampered corpus caused %d HTTP requests before refusal", got)
	}
	if err := os.WriteFile(bodyPath, original, 0644); err != nil {
		t.Fatal(err)
	}
	staged, err := stageCorpus(context.Background(), client, dir, "test-bucket", "results", "fixtures")
	if err != nil {
		t.Fatal(err)
	}
	if len(staged) != len(manifest.Files)+1 || requests.Load() != int64(len(staged)) {
		t.Fatalf("staged %d objects, %d requests; want %d", len(staged), requests.Load(), len(manifest.Files)+1)
	}
	_, verified, err := LoadAndVerifyCorpus(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, object := range staged {
		rel := strings.TrimPrefix(object.Object, "in/results/envoy-harness/corpus/fixtures/")
		got, ok := uploads.Load(object.Object)
		if !ok || !bytes.Equal(got.([]byte), verified[rel]) || object.SHA256 != fmt.Sprintf("%x", sha256.Sum256(verified[rel])) || object.Bytes != uint64(len(verified[rel])) || object.Generation != "1" {
			t.Fatalf("staged bytes or reference differ for %s: %+v", rel, object)
		}
	}
	for _, tc := range []struct {
		name   string
		mutate func(*CorpusManifest)
	}{
		{"file-size", func(m *CorpusManifest) { m.Files[0].Bytes++ }},
		{"delivery-hash", func(m *CorpusManifest) {
			m.Files = nil
			m.Deliveries[0].BodySHA256 = strings.Repeat("0", 64)
		}},
		{"delivery-size", func(m *CorpusManifest) { m.Deliveries[0].BodyBytes++ }},
		{"file-traversal", func(m *CorpusManifest) { m.Files[0].Path = "bodies/../outside.json" }},
		{"file-absolute", func(m *CorpusManifest) { m.Files[0].Path = "/outside.json" }},
		{"delivery-traversal", func(m *CorpusManifest) { m.Deliveries[0].BodyFile = "../outside.json" }},
		{"delivery-absolute", func(m *CorpusManifest) { m.Deliveries[0].BodyFile = "/outside.json" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir, manifest := replayFixtureCorpus(t)
			tc.mutate(&manifest)
			writeReplayManifest(t, dir, manifest)
			if _, _, err := LoadAndVerifyCorpus(dir); err == nil {
				t.Fatal("invalid hash, size or path was accepted")
			}
		})
	}
}

// replayTestRequestKey keys, in a request's context, the number a test server gave the request,
// which the real handlers pass on to their publisher and CI record.
type replayTestRequestKey struct{}

// replayTestHandled is what the real handler of one request published and recorded.
type replayTestHandled struct {
	envelopes    []contracts.Envelope
	observations []contracts.CIObservation
}

// replayTestSink is the real handlers' publisher and CI record. It keeps what each handler handed
// it under the number of its request (replayTestRequestKey), and under -1 for a request with none.
type replayTestSink struct {
	mu       sync.Mutex
	requests map[int]*replayTestHandled
}

func (s *replayTestSink) PublishEachWithin(ctx context.Context, item contracts.Envelope, _ func(string, bool, bool)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	handled := s.request(ctx)
	handled.envelopes = append(handled.envelopes, item)
	return nil
}

func (s *replayTestSink) Record(ctx context.Context, observation contracts.CIObservation) error {
	return s.record(ctx, observation)
}

func (s *replayTestSink) RecordSuite(ctx context.Context, observation contracts.CIObservation) error {
	return s.record(ctx, observation)
}

func (s *replayTestSink) record(ctx context.Context, observation contracts.CIObservation) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	handled := s.request(ctx)
	handled.observations = append(handled.observations, observation)
	return nil
}

// request is the record of the request ctx carries the number of. The caller holds s.mu.
func (s *replayTestSink) request(ctx context.Context) *replayTestHandled {
	number, ok := ctx.Value(replayTestRequestKey{}).(int)
	if !ok {
		number = -1
	}
	if s.requests == nil {
		s.requests = map[int]*replayTestHandled{}
	}
	handled := s.requests[number]
	if handled == nil {
		handled = &replayTestHandled{}
		s.requests[number] = handled
	}
	return handled
}

// handled is what the handler of request number published and recorded.
func (s *replayTestSink) handled(number int) ([]contracts.Envelope, []contracts.CIObservation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	handled := s.requests[number]
	if handled == nil {
		return nil, nil
	}
	return slices.Clone(handled.envelopes), slices.Clone(handled.observations)
}

// totals is how many envelopes and observations every handler handed the sink.
func (s *replayTestSink) totals() (published, recorded int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, handled := range s.requests {
		published += len(handled.envelopes)
		recorded += len(handled.observations)
	}
	return published, recorded
}

type replayTestClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *replayTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *replayTestClock) Sleep(ctx context.Context, wait time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(wait)
	return nil
}

func TestTheReplaySignsEachDeliveryWithTheRunsSecret(t *testing.T) {
	t.Parallel()
	dir, manifest := replayFixtureCorpus(t)
	for i := range manifest.Deliveries {
		manifest.Deliveries[i].Headers["X-Hub-Signature-256"] = "sha256=stale"
		manifest.Deliveries[i].Headers["X-GitHub-Delivery"] = "stale"
		manifest.Deliveries[i].Headers["X-Slack-Request-Timestamp"] = "1"
		manifest.Deliveries[i].Headers["X-Slack-Signature"] = "v0=stale"
	}
	writeReplayManifest(t, dir, manifest)
	githubSecret, slackSecret, foreignSecret := "g", "s", "f"
	sink := &replayTestSink{}
	budget := bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil)
	mux := http.NewServeMux()
	mux.HandleFunc("/webhook/github", webhook.GitHubHandler(githubSecret, "@legion", "", sink, sink, budget))
	mux.HandleFunc("/webhook/slack", webhook.SlackHandler(slackSecret, sink, budget))
	type received struct {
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
		requests = append(requests, received{r.Header.Clone(), body})
		mu.Unlock()
		mux.ServeHTTP(w, r)
	}))
	defer server.Close()
	seenIDs := make(map[string]bool)
	// One second at a rate of the corpus's size sends each delivery once.
	sent := len(manifest.Deliveries)
	for _, foreignCount := range []int{0, sent, 7} {
		clock := &replayTestClock{now: time.Now().UTC()}
		result, err := ReplayCorpus(context.Background(), dir, ReplayConfig{
			BaseURL: server.URL, GitHubSecret: githubSecret, SlackSecret: slackSecret,
			ForeignSecret: foreignSecret, ForeignSecretCount: foreignCount,
			RatePerSec: float64(sent), Duration: time.Second, Seed: 17, Client: server.Client(),
			Now: clock.Now, Sleep: clock.Sleep,
		})
		if err != nil {
			t.Fatal(err)
		}
		if result.CorpusName != manifest.Name || result.Sent != sent || result.ForeignSecretSent != foreignCount || result.ForeignSecret401Count != foreignCount || result.ByStatus[200] != sent-foreignCount || result.ByStatus[401] != foreignCount || result.ByRoute["/webhook/github"] != len(GitHubFixtureEvents) || result.ByRoute["/webhook/slack"] != len(SlackFixtureEvents) || result.LatencySummary.Count != sent {
			t.Fatalf("foreign count %d: %+v", foreignCount, result)
		}
		mu.Lock()
		gotRequests := requests
		requests = nil
		mu.Unlock()
		if len(gotRequests) != len(result.Deliveries) {
			t.Fatalf("received %d, recorded %d", len(gotRequests), len(result.Deliveries))
		}
		for i, record := range result.Deliveries {
			wantStatus := http.StatusOK
			if record.ForeignSecret {
				wantStatus = http.StatusUnauthorized
			}
			if record.Status != wantStatus || record.Err != "" || record.DeliveryID == "" || record.DeliveryID == "stale" || seenIDs[record.DeliveryID] {
				t.Fatalf("delivery %d: %+v; want status %d and a fresh id", i, record, wantStatus)
			}
			seenIDs[record.DeliveryID] = true
			var request received
			secret := githubSecret
			if record.Route == "/webhook/slack" {
				secret = slackSecret
			}
			if record.ForeignSecret {
				secret = foreignSecret
			}
			found := false
			for _, candidate := range gotRequests {
				if record.Route == "/webhook/github" {
					if candidate.headers.Get("X-GitHub-Delivery") == record.DeliveryID {
						request, found = candidate, true
						break
					}
				} else {
					ts, signature := SignSlackDelivery(secret, record.SentAt, candidate.body)
					if candidate.headers.Get("X-Slack-Request-Timestamp") == ts && candidate.headers.Get("X-Slack-Signature") == signature {
						request, found = candidate, true
						break
					}
				}
			}
			if !found {
				t.Fatalf("no request matches send record %d: %+v", i, record)
			}
			if record.Route == "/webhook/github" {
				if request.headers.Get("X-GitHub-Delivery") != record.DeliveryID || request.headers.Get("X-GitHub-Event") != record.Event || request.headers.Get("X-Hub-Signature-256") != SignGitHubDelivery(secret, request.body) {
					t.Fatalf("GitHub headers differ from send record %d: %+v", i, request.headers)
				}
			} else {
				ts, signature := SignSlackDelivery(secret, record.SentAt, request.body)
				if request.headers.Get("X-Slack-Request-Timestamp") != ts || request.headers.Get("X-Slack-Signature") != signature || ts != strconv.FormatInt(record.SentAt.Unix(), 10) {
					t.Fatalf("Slack was not signed at its send time: %+v", request.headers)
				}
			}
		}
	}
	if published, recorded := sink.totals(); published == 0 || recorded == 0 {
		t.Fatalf("real handlers did no work: publishes=%d CI records=%d", published, recorded)
	}
}

type replayTestTransport func(*http.Request) (*http.Response, error)

func (f replayTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestTheReplayHoldsItsStatedRate(t *testing.T) {
	t.Parallel()
	dir, _ := replayFixtureCorpus(t)
	for _, rate := range []float64{100, 37.5} {
		t.Run(fmt.Sprintf("rate-%g", rate), func(t *testing.T) {
			t.Parallel()
			start := time.Unix(1_800_000_000, 0)
			duration := 2 * time.Second
			clock := &replayTestClock{now: start}
			var sent atomic.Int64
			release := make(chan struct{})
			released := false
			// Hold every response until the entire window has passed. The pacer
			// must issue the remaining requests without waiting for an answer.
			sleep := func(ctx context.Context, wait time.Duration) error {
				if err := clock.Sleep(ctx, wait); err != nil {
					return err
				}
				if !released && !clock.Now().Before(start.Add(duration)) {
					close(release)
					released = true
				}
				return nil
			}
			client := &http.Client{Transport: replayTestTransport(func(r *http.Request) (*http.Response, error) {
				index := sent.Add(1)
				select {
				case <-release:
				case <-r.Context().Done():
					return nil, r.Context().Err()
				}
				if index == 2 {
					return nil, errors.New("test transport failure")
				}
				status := http.StatusOK
				if index == 3 {
					status = http.StatusServiceUnavailable
				}
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader("ok")), Header: make(http.Header)}, nil
			})}
			cfg := ReplayConfig{BaseURL: "http://example.invalid", GitHubSecret: "g", SlackSecret: "s", RatePerSec: rate, Duration: duration, Seed: 21, Client: client, Now: clock.Now, Sleep: sleep}
			result, err := ReplayCorpus(context.Background(), dir, cfg)
			if err != nil {
				t.Fatal(err)
			}
			wantCount := int(math.Ceil(rate * cfg.Duration.Seconds()))
			if result.Sent != wantCount || sent.Load() != int64(wantCount) || math.Abs(result.AchievedRatePerSec-rate) > 1e-9 || !clock.Now().Equal(start.Add(duration)) {
				t.Fatalf("rate %g: sent=%d received=%d achieved=%g elapsed=%s", rate, result.Sent, sent.Load(), result.AchievedRatePerSec, clock.Now().Sub(start))
			}
			errCount := 0
			for i, record := range result.Deliveries {
				want := start.Add(time.Duration(float64(i) / rate * float64(time.Second)))
				wantLatency := float64(start.Add(duration).Sub(want)) / float64(time.Millisecond)
				if record.SentAt.Sub(want).Abs() > time.Nanosecond || record.LatencyMs != wantLatency {
					t.Fatalf("delivery %d: want time %s, latency %g ms; record=%+v", i, want, wantLatency, record)
				}
				if record.Err != "" {
					errCount++
				}
			}
			if result.ByStatus[0] != 1 || result.ByStatus[503] != 1 || errCount != 1 || result.LatencySummary.Count != wantCount || result.LatencySummary.MaxMS == nil || *result.LatencySummary.MaxMS != float64(duration/time.Millisecond) {
				t.Fatalf("answers or latencies were lost: %+v", result)
			}
			first := result.Deliveries
			clock = &replayTestClock{now: start}
			cfg.Now = clock.Now
			sent.Store(0)
			release = make(chan struct{})
			released = false
			again, err := ReplayCorpus(context.Background(), dir, cfg)
			if err != nil {
				t.Fatal(err)
			}
			for i, record := range again.Deliveries {
				if record.Route != first[i].Route || record.Event != first[i].Event || record.Action != first[i].Action || !record.SentAt.Equal(first[i].SentAt) || record.DeliveryID == first[i].DeliveryID {
					t.Fatalf("seed changed schedule or reused an identifier at %d", i)
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			before := sent.Load()
			cancelled, err := ReplayCorpus(ctx, dir, cfg)
			if !errors.Is(err, context.Canceled) || cancelled.Sent != 0 || sent.Load() != before {
				t.Fatalf("cancelled replay: sent=%d err=%v", cancelled.Sent, err)
			}
		})
	}
}
