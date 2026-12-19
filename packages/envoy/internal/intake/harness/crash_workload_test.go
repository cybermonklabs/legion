//go:build intake_harness && unix

package harness

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/loadtest/envoyload"
)

const (
	crashProfileVersion = "provisional-measure-2026-12-01"
	crashProfileScale   = "1"
	crashReplaySeed     = int64(8421)
)

// crashCorpusInfo captures verified corpus provenance and resolved 1x profile rates.
type crashCorpusInfo struct {
	Dir             string                        `json:"dir"`
	CorpusName      string                        `json:"corpus_name"`
	Source          string                        `json:"source"`
	ManifestSHA256  string                        `json:"manifest_sha256"`
	DeliveryCount   int                           `json:"delivery_count"`
	FileCount       int                           `json:"file_count"`
	ProfileVersion  string                        `json:"profile_version"`
	ProfileScale    string                        `json:"profile_scale"`
	GitHubRatePerS  float64                       `json:"github_rate_per_s"`
	SlackRatePerS   float64                       `json:"slack_rate_per_s"`
	TotalRatePerS   float64                       `json:"total_rate_per_s"`
	WebhookRateAxes map[string]map[string]float64 `json:"webhook_rate_axes"`
}

func crashLoadCorpusAndProfile(t testing.TB, rec *crashRecorder) crashCorpusInfo {
	t.Helper()
	dir := strings.TrimSpace(os.Getenv("CORPUS_DIR"))
	if dir == "" {
		dir = strings.TrimSpace(os.Getenv("INTAKE_HARNESS_CORPUS"))
	}
	if dir == "" {
		dir = strings.TrimSpace(os.Getenv("ENVOY_INTAKE_CORPUS"))
	}
	if dir == "" {
		t.Fatal("set CORPUS_DIR (or INTAKE_HARNESS_CORPUS / ENVOY_INTAKE_CORPUS) to the staged provisional-mix corpus directory")
	}
	manifest, files, err := envoyload.LoadAndVerifyCorpus(dir)
	if err != nil {
		t.Fatalf("verify corpus %s: %v", dir, err)
	}
	rawManifest, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatalf("read corpus manifest.json: %v", err)
	}
	manifestSum := sha256.Sum256(rawManifest)

	pf, err := envoyload.CommittedProfiles()
	if err != nil {
		t.Fatalf("load committed profiles: %v", err)
	}
	resolved, err := envoyload.ResolveProfile(pf, crashProfileVersion, crashProfileScale, nil)
	if err != nil {
		t.Fatalf("resolve 1x profile %s: %v", crashProfileVersion, err)
	}
	var ghRate, slackRate float64
	for _, r := range resolved.Axes.WebhookDeliveriesPerS.Value["github"] {
		ghRate += r
	}
	for _, r := range resolved.Axes.WebhookDeliveriesPerS.Value["slack"] {
		slackRate += r
	}
	totalRate := ghRate + slackRate
	if totalRate <= 0 {
		t.Fatalf("resolved 1x profile has non-positive webhook rate: %+v", resolved.Axes.WebhookDeliveriesPerS.Value)
	}

	info := crashCorpusInfo{
		Dir:             dir,
		CorpusName:      manifest.Name,
		Source:          manifest.Source,
		ManifestSHA256:  hex.EncodeToString(manifestSum[:]),
		DeliveryCount:   len(manifest.Deliveries),
		FileCount:       len(files),
		ProfileVersion:  resolved.Version,
		ProfileScale:    resolved.Scale,
		GitHubRatePerS:  ghRate,
		SlackRatePerS:   slackRate,
		TotalRatePerS:   totalRate,
		WebhookRateAxes: resolved.Axes.WebhookDeliveriesPerS.Value,
	}
	rec.writeJSON(t, "corpus-manifest.json", info)
	rec.assert(t, "corpus-verified-and-1x-profile-resolved", len(manifest.Deliveries) > 0 && totalRate > 0, info)
	return info
}

// crashFixtureRepo derives the stack's fixture repository from the exact same
// captured status response that harness/fixtures.go uses for PROVENANCE.json.
func crashFixtureRepo(t testing.TB) (fullName, owner, repoName string) {
	t.Helper()
	resp, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(proctest.GitHubCapture("head-open-status.txt"))), nil)
	if err != nil {
		t.Fatalf("read head-open-status capture: %v", err)
	}
	defer resp.Body.Close()
	var status capturedStatus
	if err := json.NewDecoder(resp.Body).Decode(&status); err != nil {
		t.Fatalf("decode head-open-status capture: %v", err)
	}
	o, r, ok := strings.Cut(status.Repository.FullName, "/")
	if !ok || o == "" || r == "" {
		t.Fatalf("invalid captured fixture repository %q", status.Repository.FullName)
	}
	return status.Repository.FullName, o, r
}

func crashSettlementHeads(count int) []ReadersHead {
	heads := make([]ReadersHead, count)
	for i := range count {
		heads[i] = ReadersHead{
			Number: 9001 + i,
			SHA:    fmt.Sprintf("c4a5%036x", i+1),
		}
	}
	return heads
}

func crashBuildCheckRunBody(t testing.TB, stack *Stack, owner, repoName string, head ReadersHead, checkRunID, checkSuiteID int64) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(stack.module, "scripts/fixtures/github/check-run-first.json"))
	if err != nil {
		t.Fatalf("read check-run fixture: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode check-run fixture: %v", err)
	}
	now := time.Now().UTC()
	cr := payload["check_run"].(map[string]any)
	cr["id"] = checkRunID
	cr["head_sha"] = head.SHA
	cr["name"] = "build"
	cr["status"] = "completed"
	cr["conclusion"] = "success"
	cr["started_at"] = now.Add(-2 * time.Minute).Format(time.RFC3339)
	cr["completed_at"] = now.Format(time.RFC3339)
	cr["html_url"] = fmt.Sprintf("https://example.invalid/%s/%s/runs/%d", owner, repoName, checkRunID)
	cr["check_suite"] = map[string]any{"id": checkSuiteID}
	cr["pull_requests"] = []any{map[string]any{"number": head.Number}}
	repo := payload["repository"].(map[string]any)
	repo["name"] = repoName
	repo["full_name"] = owner + "/" + repoName
	repo["owner"] = map[string]any{"login": owner}
	out, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("encode check-run body: %v", err)
	}
	return out
}

func crashBuildMultiEnvelopeCommentBody(t testing.TB, stack *Stack, owner, repoName string, issueNumber int, marker string) ([]byte, []string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(stack.module, "scripts/fixtures/github/issue-comment-created.json"))
	if err != nil {
		t.Fatalf("read issue-comment fixture: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode issue-comment fixture: %v", err)
	}
	issue := payload["issue"].(map[string]any)
	issue["number"] = issueNumber
	issue["html_url"] = fmt.Sprintf("https://example.invalid/%s/%s/issues/%d", owner, repoName, issueNumber)
	comment := payload["comment"].(map[string]any)
	comment["body"] = "@legion crash proof multi-envelope delivery " + marker
	comment["html_url"] = fmt.Sprintf("https://example.invalid/%s/%s/issues/%d#issuecomment-%d", owner, repoName, issueNumber, issueNumber)
	repo := payload["repository"].(map[string]any)
	repo["name"] = repoName
	repo["full_name"] = owner + "/" + repoName
	repo["owner"] = map[string]any{"login": owner}
	out, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("encode issue-comment body: %v", err)
	}
	items := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{
		Event:    "issue_comment",
		Delivery: "probe-" + marker,
		Body:     payload,
	}, "@legion")
	if len(items) < 2 {
		t.Fatalf("issue_comment mention body mapped to %d envelopes, need >= 2", len(items))
	}
	topics := make([]string, len(items))
	for i, item := range items {
		topics[i] = item.Topic
	}
	return out, topics
}

// crashStampedID stands in for the event and trace ids the processor stamps on each publication,
// which the mappers take from their caller, so Validate judges the fields the mappers fill.
const crashStampedID = "crash-expected"

// crashFirstValidity is Validate's answer for the first of items, for a failure message.
func crashFirstValidity(items []contracts.Envelope) error {
	if len(items) == 0 {
		return errors.New("no envelope")
	}
	return items[0].Validate()
}

func crashBuildSingleEnvelopeIssuesBody(t testing.TB, stack *Stack, owner, repoName string, issueNumber int, marker string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(stack.module, "scripts/fixtures/github/recorded/issues-opened.json"))
	if err != nil {
		t.Fatalf("read issues-opened fixture: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode issues-opened fixture: %v", err)
	}
	if issue, ok := payload["issue"].(map[string]any); ok {
		issue["number"] = issueNumber
		issue["title"] = "crash proof issue " + marker
	}
	if repo, ok := payload["repository"].(map[string]any); ok {
		repo["name"] = repoName
		repo["full_name"] = owner + "/" + repoName
		if o, ok := repo["owner"].(map[string]any); ok {
			o["login"] = owner
		}
	}
	out, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("encode issues-opened body: %v", err)
	}
	return out
}

func crashBuildLargeGitHubBody(t testing.TB, stack *Stack, owner, repoName string, issueNumber int, marker string, minBytes int) []byte {
	t.Helper()
	base := crashBuildSingleEnvelopeIssuesBody(t, stack, owner, repoName, issueNumber, marker)
	var payload map[string]any
	if err := json.Unmarshal(base, &payload); err != nil {
		t.Fatal(err)
	}
	padLen := max(minBytes-len(base), 1024)
	if issue, ok := payload["issue"].(map[string]any); ok {
		issue["body"] = marker + "-" + strings.Repeat("a", padLen)
	} else {
		payload["padding"] = marker + "-" + strings.Repeat("a", padLen)
	}
	out, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) <= delivery.InlineLimit {
		t.Fatalf("constructed large GitHub body is %d bytes, must exceed %d", len(out), delivery.InlineLimit)
	}
	return out
}

func crashBuildSlackEventBody(t testing.TB, stack *Stack, eventID, text string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(stack.module, "internal/webhook/testdata/slack-app-mention.json"))
	if err != nil {
		t.Fatalf("read slack-app-mention fixture: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode slack-app-mention fixture: %v", err)
	}
	payload["event_id"] = eventID
	if ev, ok := payload["event"].(map[string]any); ok {
		ev["text"] = text
		ev["ts"] = fmt.Sprintf("%d.%06d", time.Now().Unix(), time.Now().Nanosecond()/1000)
	}
	out, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("encode slack body: %v", err)
	}
	return out
}

// crashDeliveryEntry tracks one 2xx-accepted delivery in the workload ledger.
type crashDeliveryEntry struct {
	Route             string             `json:"route"`
	Event             string             `json:"event"`
	DeliveryID        string             `json:"delivery_id"`
	BodySHA256        string             `json:"body_sha256"`
	BodyBytes         int                `json:"body_bytes"`
	SentAt            time.Time          `json:"sent_at"`
	Status            int                `json:"status"`
	Source            string             `json:"source"`
	ExpectedEnvelopes []crashEnvelopeKey `json:"expected_envelopes,omitempty"`
	ExpectedCIHeads   []string           `json:"expected_ci_heads,omitempty"`
	body              []byte
	ciHeads           []contracts.CIHead
}

// crashLedger records every 2xx delivery from background ReplayCorpus and
// targeted crash cases so final inspection proves 0 lost and selects exact
// 1h-later resends.
type crashLedger struct {
	mu      sync.Mutex
	rec     *crashRecorder
	entries []crashDeliveryEntry
	seenGH  map[string]bool
	seenSL  map[string]bool
	ghKeep  int
	slKeep  int
}

func crashNewLedger(rec *crashRecorder) *crashLedger {
	return &crashLedger{
		rec:    rec,
		seenGH: map[string]bool{},
		seenSL: map[string]bool{},
	}
}

func (l *crashLedger) recordGitHub(t testing.TB, deliveryID, event string, body []byte, sentAt time.Time, status int, source string) {
	t.Helper()
	if status < 200 || status >= 300 {
		return
	}
	sum := sha256.Sum256(body)
	var payload map[string]any
	var expectedEnvs []crashEnvelopeKey
	var expectedHeads []string
	var ciHeads []contracts.CIHead
	if json.Unmarshal(body, &payload) == nil && payload != nil {
		obs := contracts.GithubCIObservations(event, payload, GitHubAppID)
		if len(obs) > 0 {
			for _, o := range obs {
				head := contracts.CIHead{Owner: o.Owner, Repo: o.Repo, Number: o.Number, SHA: o.SHA}
				key, err := crashCIHeadKey(head)
				if err != nil {
					t.Fatalf("accepted GitHub delivery %s has an invalid expected CI head: %v", deliveryID, err)
				}
				expectedHeads = append(expectedHeads, key)
				ciHeads = append(ciHeads, head)
			}
		} else {
			items := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{
				Event:    event,
				Delivery: deliveryID,
				Body:     payload,
				EventID:  crashStampedID,
				TraceID:  crashStampedID,
			}, "@legion")
			for _, item := range items {
				if item.Validate() == nil {
					expectedEnvs = append(expectedEnvs, crashEnvelopeKey{Topic: item.Topic, DedupeKey: item.DedupeKey})
				}
			}
		}
	}

	entry := crashDeliveryEntry{
		Route:             "github",
		Event:             event,
		DeliveryID:        deliveryID,
		BodySHA256:        hex.EncodeToString(sum[:]),
		BodyBytes:         len(body),
		SentAt:            sentAt.UTC(),
		Status:            status,
		Source:            source,
		ExpectedEnvelopes: expectedEnvs,
		ExpectedCIHeads:   expectedHeads,
		ciHeads:           ciHeads,
	}

	l.mu.Lock()
	if !l.seenGH[deliveryID] {
		l.seenGH[deliveryID] = true
		// Retain body bytes only for bounded single-envelope resend candidates
		// so large replay volumes stay memory-bounded.
		if len(expectedEnvs) == 1 && len(expectedHeads) == 0 && len(body) <= delivery.InlineLimit && l.ghKeep < 150 {
			entry.body = slices.Clone(body)
			l.ghKeep++
		}
		l.entries = append(l.entries, entry)
	}
	l.mu.Unlock()
	l.rec.appendJSONL(t, "workload-ledger.jsonl", entry)
}

func (l *crashLedger) recordSlack(t testing.TB, body []byte, sentAt time.Time, status int, source string) {
	t.Helper()
	if status < 200 || status >= 300 {
		return
	}
	sum := sha256.Sum256(body)
	var payload map[string]any
	var eventID string
	var expectedEnvs []crashEnvelopeKey
	if json.Unmarshal(body, &payload) == nil && payload != nil {
		kind, _ := payload["type"].(string)
		eventID, _ = payload["event_id"].(string)
		if kind == "event_callback" && eventID != "" {
			items := contracts.SlackEnvelopes(contracts.SlackEnvelopeInput{Body: payload, EventID: crashStampedID, TraceID: crashStampedID})
			for _, item := range items {
				if item.Validate() == nil {
					expectedEnvs = append(expectedEnvs, crashEnvelopeKey{Topic: item.Topic, DedupeKey: item.DedupeKey})
				}
			}
		}
	}
	if eventID == "" {
		return
	}
	entry := crashDeliveryEntry{
		Route:             "slack",
		Event:             "event_callback",
		DeliveryID:        eventID,
		BodySHA256:        hex.EncodeToString(sum[:]),
		BodyBytes:         len(body),
		SentAt:            sentAt.UTC(),
		Status:            status,
		Source:            source,
		ExpectedEnvelopes: expectedEnvs,
	}
	l.mu.Lock()
	if !l.seenSL[eventID] {
		l.seenSL[eventID] = true
		if len(expectedEnvs) == 1 && len(body) <= delivery.InlineLimit && l.slKeep < 40 {
			entry.body = slices.Clone(body)
			l.slKeep++
		}
		l.entries = append(l.entries, entry)
	}
	l.mu.Unlock()
	l.rec.appendJSONL(t, "workload-ledger.jsonl", entry)
}

func (l *crashLedger) snapshot() []crashDeliveryEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]crashDeliveryEntry, len(l.entries))
	copy(out, l.entries)
	return out
}

// crashReceiverTransport adapts envoyload.ReplayCorpus to a restarting receiver
// whose loopback port changes across SIGKILL restarts, injects the stack's
// configured GitHub App hook headers, and records every 2xx delivery.
type crashReceiverTransport struct {
	t      testing.TB
	base   http.RoundTripper
	ledger *crashLedger

	addrMu sync.RWMutex
	addr   string
}

func (tr *crashReceiverTransport) setAddr(addr string) {
	tr.addrMu.Lock()
	tr.addr = addr
	tr.addrMu.Unlock()
}

func (tr *crashReceiverTransport) currentAddr() string {
	tr.addrMu.RLock()
	defer tr.addrMu.RUnlock()
	return tr.addr
}

func (tr *crashReceiverTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	addr := tr.currentAddr()
	if addr == "" {
		return nil, errors.New("receiver address unavailable during restart")
	}
	var bodyBytes []byte
	if req.GetBody != nil {
		rc, err := req.GetBody()
		if err == nil {
			bodyBytes, _ = io.ReadAll(rc)
			_ = rc.Close()
		}
	}
	cloned := req.Clone(req.Context())
	cloned.URL.Scheme = "http"
	cloned.URL.Host = addr
	cloned.Host = addr
	if len(bodyBytes) > 0 {
		cloned.Body = io.NopCloser(bytes.NewReader(bodyBytes))
		cloned.ContentLength = int64(len(bodyBytes))
	}
	if cloned.URL.Path == "/webhook/github" {
		cloned.Header.Set("X-GitHub-Hook-ID", GitHubHookID)
		cloned.Header.Set("X-GitHub-Hook-Installation-Target-Type", "integration")
		cloned.Header.Set("X-GitHub-Hook-Installation-Target-ID", GitHubAppID)
	}
	sentAt := time.Now().UTC()
	resp, err := tr.base.RoundTrip(cloned)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		switch cloned.URL.Path {
		case "/webhook/github":
			tr.ledger.recordGitHub(tr.t, cloned.Header.Get("X-GitHub-Delivery"), cloned.Header.Get("X-GitHub-Event"), bodyBytes, sentAt, resp.StatusCode, "replay-1x")
		case "/webhook/slack":
			tr.ledger.recordSlack(tr.t, bodyBytes, sentAt, resp.StatusCode, "replay-1x")
		}
	}
	return resp, nil
}

// crashBackgroundReplay manages the continuous 1x corpus replay running beside
// the receiver and processor SIGKILL rows.
type crashBackgroundReplay struct {
	transport *crashReceiverTransport
	cancel    context.CancelFunc
	done      chan struct{}
	result    envoyload.ReplayResult
	err       error
}

func crashStartBackgroundReplay(
	t testing.TB,
	stack *Stack,
	corpus crashCorpusInfo,
	ledger *crashLedger,
) *crashBackgroundReplay {
	t.Helper()
	transport := &crashReceiverTransport{
		t:      t,
		base:   &http.Transport{Proxy: nil, MaxIdleConnsPerHost: 64, DisableKeepAlives: true},
		ledger: ledger,
	}
	transport.setAddr(stack.Receiver().Address)
	ctx, cancel := context.WithCancel(context.Background())
	bg := &crashBackgroundReplay{
		transport: transport,
		cancel:    cancel,
		done:      make(chan struct{}),
	}
	cfg := envoyload.ReplayConfig{
		BaseURL:      "http://127.0.0.1:1",
		GitHubSecret: stack.Receiver().Env["ENVOY_GITHUB_WEBHOOK_SECRET"],
		SlackSecret:  stack.Receiver().Env["ENVOY_SLACK_SIGNING_SECRET"],
		RatePerSec:   corpus.TotalRatePerS,
		Duration:     30 * time.Minute,
		Seed:         crashReplaySeed,
		Client:       &http.Client{Transport: transport, Timeout: 15 * time.Second},
	}
	go func() {
		defer close(bg.done)
		bg.result, bg.err = envoyload.ReplayCorpus(ctx, corpus.Dir, cfg)
	}()
	t.Cleanup(func() {
		cancel()
		<-bg.done
	})
	return bg
}

func (bg *crashBackgroundReplay) updateReceiver(addr string) {
	bg.transport.setAddr(addr)
}

func (bg *crashBackgroundReplay) stop() (envoyload.ReplayResult, error) {
	bg.cancel()
	<-bg.done
	return bg.result, bg.err
}

// crashResendItem is one delivery selected for exact-ID replay one real hour
// after its first 2xx send.
type crashResendItem struct {
	Route            string           `json:"route"`
	Event            string           `json:"event"`
	DeliveryID       string           `json:"delivery_id"`
	FirstSentAt      time.Time        `json:"first_sent_at"`
	ExpectedEnvelope crashEnvelopeKey `json:"expected_envelope"`
	Body             []byte           `json:"-"`
}

// crashEnsureResendSet selects 100 single-envelope GitHub deliveries and 20
// single-envelope Slack events (topping up any remaining count through the
// built receiver with 200 OK) so that 1 hour later all 120 IDs are resent with
// identical sender IDs and bodies.
func crashEnsureResendSet(
	t testing.TB,
	stack *Stack,
	ledger *crashLedger,
	owner, repoName string,
) (githubSet []crashResendItem, slackSet []crashResendItem) {
	t.Helper()
	entries := ledger.snapshot()
	seenGH := map[string]bool{}
	seenSL := map[string]bool{}
	for _, e := range entries {
		if e.Route == "github" && len(e.ExpectedEnvelopes) == 1 && len(e.ExpectedCIHeads) == 0 && len(e.body) > 0 && !seenGH[e.DeliveryID] && len(githubSet) < 100 {
			seenGH[e.DeliveryID] = true
			githubSet = append(githubSet, crashResendItem{
				Route:            "github",
				Event:            e.Event,
				DeliveryID:       e.DeliveryID,
				FirstSentAt:      e.SentAt,
				ExpectedEnvelope: e.ExpectedEnvelopes[0],
				Body:             e.body,
			})
		}
		if e.Route == "slack" && len(e.ExpectedEnvelopes) == 1 && len(e.body) > 0 && !seenSL[e.DeliveryID] && len(slackSet) < 20 {
			seenSL[e.DeliveryID] = true
			slackSet = append(slackSet, crashResendItem{
				Route:            "slack",
				Event:            "event_callback",
				DeliveryID:       e.DeliveryID,
				FirstSentAt:      e.SentAt,
				ExpectedEnvelope: e.ExpectedEnvelopes[0],
				Body:             e.body,
			})
		}
	}

	for len(githubSet) < 100 {
		idx := len(githubSet)
		id := fmt.Sprintf("crash-resend-gh-%03d-%s", idx, randomHex(t, 8))
		body := crashBuildSingleEnvelopeIssuesBody(t, stack, owner, repoName, 7000+idx, id)
		var payload map[string]any
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Fatal(err)
		}
		items := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: "issues", Delivery: id, Body: payload, EventID: crashStampedID, TraceID: crashStampedID}, "@legion")
		if len(items) != 1 || items[0].Validate() != nil {
			t.Fatalf("resend GitHub issues body mapped to %d envelopes (validity of the first: %v)", len(items), crashFirstValidity(items))
		}
		sentAt := time.Now().UTC()
		status := stack.SendGitHub(t, id, "issues", body)
		if status != http.StatusOK {
			t.Fatalf("first send of resend GitHub %s answered %d, want 200", id, status)
		}
		ledger.recordGitHub(t, id, "issues", body, sentAt, status, "resend-seed")
		githubSet = append(githubSet, crashResendItem{
			Route:            "github",
			Event:            "issues",
			DeliveryID:       id,
			FirstSentAt:      sentAt,
			ExpectedEnvelope: crashEnvelopeKey{Topic: items[0].Topic, DedupeKey: items[0].DedupeKey},
			Body:             body,
		})
	}

	for len(slackSet) < 20 {
		idx := len(slackSet)
		eventID := fmt.Sprintf("EvCrashResend%02d%s", idx, randomHex(t, 6))
		body := crashBuildSlackEventBody(t, stack, eventID, fmt.Sprintf("@legion crash resend seed %d", idx))
		var payload map[string]any
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Fatal(err)
		}
		items := contracts.SlackEnvelopes(contracts.SlackEnvelopeInput{Body: payload, EventID: crashStampedID, TraceID: crashStampedID})
		if len(items) != 1 || items[0].Validate() != nil {
			t.Fatalf("resend Slack event_callback body mapped to %d envelopes (validity of the first: %v)", len(items), crashFirstValidity(items))
		}
		sentAt := time.Now().UTC()
		status := stack.SendSlack(t, body)
		if status != http.StatusOK {
			t.Fatalf("first send of resend Slack %s answered %d, want 200", eventID, status)
		}
		ledger.recordSlack(t, body, sentAt, status, "resend-seed")
		slackSet = append(slackSet, crashResendItem{
			Route:            "slack",
			Event:            "event_callback",
			DeliveryID:       eventID,
			FirstSentAt:      sentAt,
			ExpectedEnvelope: crashEnvelopeKey{Topic: items[0].Topic, DedupeKey: items[0].DedupeKey},
			Body:             body,
		})
	}
	return githubSet, slackSet
}
