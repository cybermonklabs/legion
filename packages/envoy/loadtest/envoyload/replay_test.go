package envoyload

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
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
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/webhook"
)

func replayFixtureDirs() (string, string) {
	return filepath.Join("..", "..", "scripts", "fixtures", "github"), filepath.Join("..", "..", "internal", "webhook", "testdata")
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
	tampered[len(tampered)/2] ^= 1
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

type replayTestSink struct {
	mu        sync.Mutex
	published []contracts.Envelope
	checks    atomic.Int64
}

func (s *replayTestSink) envelopes() []contracts.Envelope {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.published)
}

// PublishEachWithin answers as the stream does that stores item on its topic.
func (s *replayTestSink) PublishEachWithin(_ context.Context, item contracts.Envelope, published func(string, bool, bool)) error {
	s.mu.Lock()
	s.published = append(s.published, item)
	s.mu.Unlock()
	if published != nil {
		published(item.Topic, false, false)
	}
	return nil
}

// MaxPayload answers no limit known, so the route weighs no envelope before its publish.
func (s *replayTestSink) MaxPayload(context.Context) (int64, bool) {
	return 0, false
}

func (s *replayTestSink) Record(context.Context, contracts.CIObservation) error {
	s.checks.Add(1)
	return nil
}

func (s *replayTestSink) RecordSuite(context.Context, contracts.CIObservation) error {
	s.checks.Add(1)
	return nil
}

func (s *replayTestSink) RecordSuiteEvent(context.Context, contracts.SuiteEventObservation) error {
	s.checks.Add(1)
	return nil
}

func (s *replayTestSink) RecordSuiteEventHeld(context.Context, contracts.SuiteEventObservation) ([]contracts.CIHead, error) {
	return nil, nil
}

func (s *replayTestSink) RecordStatusHeld(context.Context, contracts.StatusObservation) (int, error) {
	return 0, nil
}

// RecordHeld holds no commit's record, so an observation that names no pull request changes none.
func (s *replayTestSink) RecordHeld(context.Context, contracts.CIObservation) ([]contracts.CIHead, error) {
	return nil, nil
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
					ts, signature := SignSlackDelivery(secret, record.SignedAt, candidate.body)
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
				ts, signature := SignSlackDelivery(secret, record.SignedAt, request.body)
				if request.headers.Get("X-Slack-Request-Timestamp") != ts || request.headers.Get("X-Slack-Signature") != signature || ts != strconv.FormatInt(record.SignedAt.Unix(), 10) || record.SentAt.Before(record.SignedAt) {
					t.Fatalf("Slack was not signed at its signing time, before its send: %+v, %+v", record, request.headers)
				}
			}
		}
	}
	if published := len(sink.envelopes()); published == 0 || sink.checks.Load() == 0 {
		t.Fatalf("real handlers did no work: publishes=%d CI records=%d", published, sink.checks.Load())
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
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				duration := 2 * time.Second
				var sent atomic.Int64
				client := &http.Client{Transport: replayTestTransport(func(r *http.Request) (*http.Response, error) {
					index := sent.Add(1)
					if err := sleepContext(r.Context(), time.Until(start.Add(duration))); err != nil {
						return nil, err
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
				cfg := ReplayConfig{BaseURL: "http://example.invalid", GitHubSecret: "g", SlackSecret: "s", RatePerSec: rate, Duration: duration, Seed: 21, Client: client}
				result, err := ReplayCorpus(context.Background(), dir, cfg)
				if err != nil {
					t.Fatal(err)
				}
				due := func(i int) time.Duration { return time.Duration(float64(i) / rate * float64(time.Second)) }
				wantCount := int(math.Ceil(rate * cfg.Duration.Seconds()))
				wantRate := float64(wantCount-1) / due(wantCount-1).Seconds()
				if result.Sent != wantCount || sent.Load() != int64(wantCount) || math.Abs(result.AchievedRatePerSec-wantRate) > 1e-9 || !time.Now().Equal(start.Add(duration)) {
					t.Fatalf("rate %g: sent=%d received=%d achieved=%g elapsed=%s", rate, result.Sent, sent.Load(), result.AchievedRatePerSec, time.Since(start))
				}
				errCount := 0
				for i, record := range result.Deliveries {
					want := start.Add(due(i))
					wantLatency := float64(start.Add(duration).Sub(want)) / float64(time.Millisecond)
					if !record.ScheduledAt.Equal(want) || !record.SentAt.Equal(want) || record.LatencyMs != wantLatency {
						t.Fatalf("delivery %d: want time %s, latency %g ms; record=%+v", i, want, wantLatency, record)
					}
					if record.Err != "" {
						errCount++
					}
				}
				if result.ByStatus[0] != 1 || result.ByStatus[503] != 1 || errCount != 1 || result.LatencySummary.Count != wantCount || result.LatencySummary.MaxMS == nil || *result.LatencySummary.MaxMS != float64(duration/time.Millisecond) {
					t.Fatalf("answers or latencies were lost: %+v", result)
				}
				first, firstStart := result.Deliveries, start
				start = time.Now()
				sent.Store(0)
				again, err := ReplayCorpus(context.Background(), dir, cfg)
				if err != nil {
					t.Fatal(err)
				}
				for i, record := range again.Deliveries {
					if record.Route != first[i].Route || record.Event != first[i].Event || record.Action != first[i].Action || record.SentAt.Sub(start) != first[i].SentAt.Sub(firstStart) || record.DeliveryID == first[i].DeliveryID {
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
		})
	}
}

// Staging takes the corpora whose every body this repository commits, and no other: a corpus that
// is whole against its own manifest, but whose manifest is not the committed one, is refused before
// any upload.
func TestStagingTakesOnlyACommittedCorpus(t *testing.T) {
	t.Parallel()
	fixtures, manifest := replayFixtureCorpus(t)
	manifestSHA := func(dir string) string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
		if err != nil {
			t.Fatal(err)
		}
		return sha256Hex(raw)
	}
	generator := copyGeneratorTestCorpus(t)
	generated, _, err := LoadAndVerifyCorpus(generator)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]committedCorpus{manifest.Name: {manifestSHA(fixtures), len(manifest.Deliveries)}, generated.Name: {manifestSHA(generator), len(generated.Deliveries)}}; !maps.Equal(committedCorpora, want) {
		t.Errorf("the committed corpora are %v, want the fixture corpus and the generator's committed one: %v", committedCorpora, want)
	}

	private, _ := replayFixtureCorpus(t)
	body := []byte(`{"action":"opened","private":true}`)
	if err := os.WriteFile(filepath.Join(private, filepath.FromSlash(manifest.Files[0].Path)), body, 0o644); err != nil {
		t.Fatal(err)
	}
	changed := manifest
	changed.Files, changed.Deliveries = slices.Clone(manifest.Files), slices.Clone(manifest.Deliveries)
	changed.Files[0].SHA256, changed.Files[0].Bytes = sha256Hex(body), int64(len(body))
	for i := range changed.Deliveries {
		if changed.Deliveries[i].BodyFile == changed.Files[0].Path {
			changed.Deliveries[i].BodySHA256, changed.Deliveries[i].BodyBytes = sha256Hex(body), int64(len(body))
		}
	}
	writeReplayManifest(t, private, changed)
	if _, _, err := LoadAndVerifyCorpus(private); err != nil {
		t.Fatalf("the private corpus is not whole against its own manifest: %v", err)
	}

	for _, row := range []struct {
		name, dir string
		refused   bool
	}{{"fixtures", fixtures, false}, {"generator", generator, false}, {"private", private, true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var uploads atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				uploads.Add(1)
				data, _ := io.ReadAll(r.Body)
				writeAnswer(w, http.StatusOK, workloadRaw(StorageObject{Name: r.URL.Query().Get("name"), Bucket: "test-bucket", Generation: 1, Size: uint64(len(data))}))
			}))
			defer server.Close()
			staged, err := stageCorpus(t.Context(), storageTestClient(server), row.dir, "test-bucket", "results", row.name)
			switch {
			case row.refused && (err == nil || !strings.Contains(err.Error(), manifestSHA(row.dir)) || uploads.Load() != 0):
				t.Errorf("staging answered %v after %d uploads, want a refusal naming the manifest's SHA-256 before any", err, uploads.Load())
			case !row.refused && (err != nil || len(staged) == 0 || int(uploads.Load()) != len(staged)):
				t.Errorf("staging answered %v with %d objects after %d uploads, want the whole corpus", err, len(staged), uploads.Load())
			}
		})
	}
}

// The driver refuses a staged object by its size before it reads it: a manifest above the bound of
// a manifest, and a body of another size than the run's own manifest gives it.
func TestTheDriverReadsNoStagedObjectOfAnotherSize(t *testing.T) {
	t.Parallel()
	dir, manifest := replayFixtureCorpus(t)
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	const folder = "sizes"
	prefix := StageInputPrefix(folder, "corpus/"+manifest.Name)
	rate := 30.0
	for _, replaced := range []string{"manifest.json", manifest.Files[3].Path} {
		t.Run(replaced, func(t *testing.T) {
			t.Parallel()
			var asked atomic.Int64
			client, _ := stagedCorpusClient(t, dir, prefix, func(name string, data []byte) []byte {
				if name != replaced {
					return data
				}
				asked.Add(1)
				return make([]byte, maxCorpusManifestBytes+1)
			})
			w := newLoadWorkload(&ObserverContext{WorkDir: t.TempDir(), Run: &EffectiveRun{
				Run: RunFile{ResultsFolder: folder, Corpus: &RunCorpus{Name: manifest.Name, ManifestSHA256: sha256Hex(raw)},
					Phases: []RunPhase{{Name: "replay", ReplayRatePerS: &rate}}},
				Phases: []EffectivePhase{{Name: "replay", Profiles: []ResolvedProfile{{}}}},
			}}, WorkloadRuntimeOptions{CorpusClient: client, CorpusBucket: "corpus-bucket"})
			if err := w.readCorpus(t.Context()); err == nil || !strings.Contains(err.Error(), replaced) || !strings.Contains(err.Error(), strconv.Itoa(maxCorpusManifestBytes+1)+" bytes") {
				t.Errorf("the driver answered %v, want a refusal of %s naming its size", err, replaced)
			}
			if got := asked.Load(); got != 1 {
				t.Errorf("the driver asked storage for %s %d times, want its resource alone", replaced, got)
			}
		})
	}
}

// The rate a replay offered ends at its last send: an answer that comes long after it changes no
// rate, and one delivery alone shows none.
func TestTheReplaysOfferedRateEndsAtItsLastSend(t *testing.T) {
	t.Parallel()
	dir, _ := replayFixtureCorpus(t)
	for _, row := range []struct {
		rate     float64
		sent     int
		achieved float64
		offered  *float64
	}{{10, 20, 10, new(10.0)}, {0.5, 1, 0, nil}} {
		t.Run(fmt.Sprintf("%d sent", row.sent), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w, _ := timingTestWorkload(t)
				w.replay = &workloadReplay{Answers: AnswerSummary{ByStatus: map[string]int{}}}
				var sent atomic.Int64
				client := &http.Client{Transport: replayTestTransport(func(r *http.Request) (*http.Response, error) {
					if sent.Add(1) == int64(row.sent) {
						time.Sleep(30 * time.Second)
					}
					return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: make(http.Header)}, nil
				})}
				started := time.Now()
				result, err := ReplayCorpus(t.Context(), dir, ReplayConfig{BaseURL: "http://example.invalid", GitHubSecret: "g", SlackSecret: "s", RatePerSec: row.rate, Duration: 2 * time.Second, Seed: 21, Client: client})
				if err != nil {
					t.Fatal(err)
				}
				if result.Sent != row.sent || math.Abs(result.AchievedRatePerSec-row.achieved) > 1e-9 {
					t.Fatalf("%d sends at %g/s, the last answered 30 s late, achieved %g/s; want %d at %g/s", result.Sent, row.rate, result.AchievedRatePerSec, row.sent, row.achieved)
				}
				if err := w.recordReplay(t.Context(), result, &answerWindow{answerScope{"offered", 0}, started, started, time.Now()}); err != nil {
					t.Fatal(err)
				}
				if got := w.replay.OfferedPerS; (got == nil) != (row.offered == nil) || got != nil && math.Abs(*got-*row.offered) > 1e-9 {
					t.Fatalf("offered_per_s is %s, want %s", workloadRaw(got), workloadRaw(row.offered))
				}
			})
		})
	}
}

// The transport answers at once, so a delivery's answer time is small beside the time that signing
// its body of 32 MiB takes. The quickest of a route's three answers is compared, so a stall of the
// machine at one of them changes nothing. A busy machine can sign more slowly at the measurement than
// in the replay, so a tenth of the measured signing tells a time before it from one after it.
func TestAReplaysAnswerTimeStartsAfterItsSigning(t *testing.T) {
	t.Parallel()
	dir, body := t.TempDir(), make([]byte, 32<<20)
	if err := os.WriteFile(filepath.Join(dir, "body.json"), body, 0644); err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(body))
	writeReplayManifest(t, dir, CorpusManifest{Schema: 1, Name: "large-body", Source: "fixtures", Deliveries: []CorpusDelivery{
		{Route: "/webhook/github", Event: "push", BodyFile: "body.json", BodySHA256: digest, BodyBytes: int64(len(body))},
		{Route: "/webhook/slack", Event: "event_callback", BodyFile: "body.json", BodySHA256: digest, BodyBytes: int64(len(body))},
	}})
	signing := time.Hour
	for range 3 {
		began := time.Now()
		_ = SignGitHubDelivery("g", body)
		signing = min(signing, time.Since(began))
	}
	client := &http.Client{Transport: replayTestTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: make(http.Header)}, nil
	})}
	result, err := ReplayCorpus(t.Context(), dir, ReplayConfig{BaseURL: "http://example.invalid", GitHubSecret: "g", SlackSecret: "s", RatePerSec: 1000, Duration: 6 * time.Millisecond, Seed: 3, Client: client})
	if err != nil {
		t.Fatal(err)
	}
	least := map[string]float64{}
	for _, record := range result.Deliveries {
		if best, seen := least[record.Route]; !seen || record.LatencyMs < best {
			least[record.Route] = record.LatencyMs
		}
		if record.ScheduledAt.IsZero() || record.SentAt.Sub(record.ScheduledAt) < signing/10 {
			t.Errorf("the delivery due at %s was sent at %s, before a signing of %s was done", record.ScheduledAt, record.SentAt, signing)
		}
		switch record.Route {
		case "/webhook/slack":
			if record.SignedAt.Before(record.ScheduledAt) || record.SentAt.Sub(record.SignedAt) < signing/10 {
				t.Errorf("the Slack delivery names %s as its signature's time and was sent at %s, want a time of its own before a signing of %s", record.SignedAt, record.SentAt, signing)
			}
		case "/webhook/github":
			if !record.SignedAt.IsZero() {
				t.Errorf("the GitHub delivery, whose signature names no time, records %s", record.SignedAt)
			}
		}
	}
	for _, route := range []string{"/webhook/github", "/webhook/slack"} {
		if ms, seen := least[route]; !seen || ms > float64(signing/2)/float64(time.Millisecond) {
			t.Errorf("the quickest answer on %s took %g ms (sent: %t), and its transport answers at once: it counts the signing, which takes %s", route, ms, seen, signing)
		}
	}
}

// The second delivery's connection breaks after its 200 header and part of its body. Its stored row
// is a transport error with no status and names the break, whatever the header said, and the
// others are accepted; each row holds the time its schedule had it due beside the time it was sent,
// and the phase's answers hold both times' summaries.
func TestAReplayedDeliveryWhoseAnswerBreaksOffIsStoredAsATransportError(t *testing.T) {
	t.Parallel()
	dir, _ := replayFixtureCorpus(t)
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if requests.Add(1) != 2 {
			return
		}
		w.Header().Set("Content-Length", "100")
		_, _ = io.WriteString(w, "half")
		_ = http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	}))
	defer server.Close()
	w, store := timingTestWorkload(t)
	w.replay = &workloadReplay{Answers: AnswerSummary{ByStatus: map[string]int{}}}
	started := time.Now().UTC()
	result, err := ReplayCorpus(t.Context(), dir, ReplayConfig{BaseURL: server.URL, GitHubSecret: "g", SlackSecret: "s", RatePerSec: 100, Duration: 50 * time.Millisecond, Seed: 5, Client: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	window := &answerWindow{answerScope{"replay", 0}, started, started, time.Now().UTC().Add(time.Second)}
	if err := w.recordReplay(t.Context(), result, window); err != nil {
		t.Fatal(err)
	}
	if err := timingTestRequest(t, w, timingTestTransport{}, context.WithValue(t.Context(), answerScopeKey{}, window.answerScope), "/v1/messages/send", `{"target_session":"beside-the-replay"}`); err != nil {
		t.Fatal(err)
	}
	answers, parts, err := w.writeAnswers(t.Context(), window)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"200": 4, "transport_error": 1}
	if !maps.Equal(w.replay.Answers.ByStatus, want) || !maps.Equal(answers.Webhook.ByStatus, want) {
		t.Errorf("the replay's answers are %v and the phase's %v, want %v", w.replay.Answers.ByStatus, answers.Webhook.ByStatus, want)
	}
	var sinceSent, sinceScheduled []float64
	outcomes := map[string]int{}
	schema := resultsSchema(t, "#/$defs/event_part_line")
	for _, line := range timingTestLines(t, store, parts.Parts) {
		if err := eventPartLineSchemaError(schema, line); err != nil {
			t.Fatalf("a stored delivery violates event_part_line: %v", err)
		}
		if line.Kind != "webhook_delivery" {
			continue
		}
		var row struct {
			Index       int       `json:"index"`
			Status      *int      `json:"status"`
			Outcome     string    `json:"outcome"`
			Error       string    `json:"error"`
			ScheduledAt time.Time `json:"scheduled_at"`
			StartedAt   time.Time `json:"started_at"`
			AnsweredAt  time.Time `json:"answered_at"`
			MS          float64   `json:"answer_ms"`
		}
		if err := json.Unmarshal(line.Value, &row); err != nil {
			t.Fatal(err)
		}
		outcomes[row.Outcome]++
		if broke := row.Outcome == "transport_error"; broke != (row.Status == nil) || broke != strings.Contains(row.Error, "unexpected EOF") || broke != strings.Contains(row.Error, "200") {
			t.Errorf("the stored delivery %s: want a null status and the break after its 200 exactly for a transport error", line.Value)
		}
		if delivery := result.Deliveries[row.Index]; !row.ScheduledAt.Equal(delivery.ScheduledAt) || !row.StartedAt.Equal(delivery.SentAt) || row.StartedAt.Before(row.ScheduledAt) {
			t.Errorf("the stored delivery was due at %s and sent at %s, want %s and %s", row.ScheduledAt, row.StartedAt, delivery.ScheduledAt, delivery.SentAt)
		}
		sinceSent = append(sinceSent, row.MS)
		sinceScheduled = append(sinceScheduled, float64(row.AnsweredAt.Sub(row.ScheduledAt))/float64(time.Millisecond))
	}
	if !maps.Equal(outcomes, map[string]int{"accepted": 4, "transport_error": 1}) {
		t.Errorf("the stored outcomes are %v, want one transport error beside 4 accepted", outcomes)
	}
	if answers.Webhook.FromSchedule == nil || !sameLatency(answers.Webhook.LatencySummary, latencySummary(sinceSent)) || !sameLatency(*answers.Webhook.FromSchedule, latencySummary(sinceScheduled)) {
		t.Errorf("the phase's webhook answers are %s, want %s from the sends and %s from the schedule", workloadRaw(answers.Webhook), workloadRaw(latencySummary(sinceSent)), workloadRaw(latencySummary(sinceScheduled)))
	}
}
