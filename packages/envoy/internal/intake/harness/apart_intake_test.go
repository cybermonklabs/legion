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
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/held"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/stores"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/loadtest/envoyload"
)

func apartWebhookRate(profile envoyload.ResolvedProfile) float64 {
	var rate float64
	for _, events := range profile.Axes.WebhookDeliveriesPerS.Value {
		for _, v := range events {
			rate += v
		}
	}
	return rate
}

type apartExpectedEnvelope struct {
	Topic     string `json:"topic"`
	DedupeKey string `json:"dedupe_key"`
}

type apartCapturedDelivery struct {
	Route         delivery.Route          `json:"route"`
	Event         string                  `json:"event"`
	DeliveryID    string                  `json:"delivery_id"`
	SenderID      string                  `json:"sender_id"`
	Token         string                  `json:"token"`
	MessageID     string                  `json:"message_id"`
	IdentityErr   string                  `json:"identity_err,omitempty"`
	CIObservation bool                    `json:"ci_observation"`
	Expected      []apartExpectedEnvelope `json:"expected,omitempty"`
	SentAt        time.Time               `json:"sent_at"`
	AnsweredAt    time.Time               `json:"answered_at"`
	LatencyMs     float64                 `json:"latency_ms"`
	Status        int                     `json:"status"`
	Err           string                  `json:"err,omitempty"`
}

type apartReplayRecorder struct {
	mu         sync.Mutex
	deliveries []apartCapturedDelivery
}

func (rec *apartReplayRecorder) add(item apartCapturedDelivery) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	rec.deliveries = append(rec.deliveries, item)
}

func (rec *apartReplayRecorder) snapshot() []apartCapturedDelivery {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return slices.Clone(rec.deliveries)
}

type apartReplayTransport struct {
	base     http.RoundTripper
	target   func() string
	recorder *apartReplayRecorder
}

func (tr *apartReplayTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	var raw []byte
	if req.Body != nil {
		var err error
		raw, err = io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return nil, err
		}
		req.Body = io.NopCloser(bytes.NewReader(raw))
	}
	out := req.Clone(req.Context())
	out.Body = io.NopCloser(bytes.NewReader(raw))
	out.ContentLength = int64(len(raw))
	if tr.target != nil {
		if current := tr.target(); current != "" {
			if parsed, err := url.Parse(current); err == nil && parsed.Scheme != "" && parsed.Host != "" {
				out.URL.Scheme = parsed.Scheme
				out.URL.Host = parsed.Host
				out.Host = parsed.Host
			}
		}
	}
	if out.URL.Path == "/webhook/github" {
		// Match the launcher's configured App hook headers (broker.go).
		// GitHub's HMAC signs the body alone, preserving ReplayCorpus's signature.
		out.Header.Set("X-GitHub-Hook-ID", GitHubHookID)
		out.Header.Set("X-GitHub-Hook-Installation-Target-Type", "integration")
		out.Header.Set("X-GitHub-Hook-Installation-Target-ID", GitHubAppID)
	}
	sentAt := time.Now().UTC()
	resp, err := tr.base.RoundTrip(out)
	answeredAt := time.Now().UTC()
	if tr.recorder != nil {
		captured := apartCaptureDelivery(out, raw, sentAt, answeredAt, resp, err)
		tr.recorder.add(captured)
	}
	return resp, err
}

func apartCaptureDelivery(req *http.Request, raw []byte, sentAt, answeredAt time.Time, resp *http.Response, roundTripErr error) apartCapturedDelivery {
	item := apartCapturedDelivery{
		SentAt:     sentAt,
		AnsweredAt: answeredAt,
		LatencyMs:  float64(answeredAt.Sub(sentAt)) / float64(time.Millisecond),
	}
	if resp != nil {
		item.Status = resp.StatusCode
	}
	if roundTripErr != nil {
		item.Err = roundTripErr.Error()
	}
	digestBytes := sha256.Sum256(raw)
	digest := hex.EncodeToString(digestBytes[:])
	var payload map[string]any
	decodeErr := json.Unmarshal(raw, &payload)
	switch req.URL.Path {
	case "/webhook/github":
		item.Route = delivery.GitHub
		item.Event = req.Header.Get("X-GitHub-Event")
		item.DeliveryID = req.Header.Get("X-GitHub-Delivery")
		item.SenderID = item.DeliveryID
		if decodeErr == nil && payload != nil {
			if obs := contracts.GithubCIObservations(item.Event, payload, GitHubAppID); len(obs) > 0 {
				item.CIObservation = true
			} else {
				for _, env := range contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{
					Event:    item.Event,
					Delivery: item.SenderID,
					Body:     payload,
					EventID:  "probe",
					TraceID:  "probe",
				}, "") {
					if env.Validate() == nil {
						item.Expected = append(item.Expected, apartExpectedEnvelope{Topic: env.Topic, DedupeKey: env.DedupeKey})
					}
				}
			}
		}
	case "/webhook/slack":
		item.Route = delivery.Slack
		if decodeErr == nil && payload != nil {
			item.Event, _ = payload["type"].(string)
			item.SenderID, _ = payload["event_id"].(string)
			item.DeliveryID = item.SenderID
			if item.Event == "event_callback" && item.SenderID != "" {
				for _, env := range contracts.SlackEnvelopes(contracts.SlackEnvelopeInput{
					Body:    payload,
					EventID: "probe",
					TraceID: "probe",
				}) {
					if env.Validate() == nil {
						item.Expected = append(item.Expected, apartExpectedEnvelope{Topic: env.Topic, DedupeKey: env.DedupeKey})
					}
				}
			}
		}
	}
	if item.Route != "" {
		identity, err := delivery.NewIdentity(item.Route, item.SenderID, digest)
		if err != nil {
			item.IdentityErr = err.Error()
		} else {
			item.Token = identity.Token()
			item.MessageID = held.Key(identity)
		}
	}
	return item
}

func apartReplayConfig(r *apartRun, base string, duration time.Duration, target func() string, recorder *apartReplayRecorder) envoyload.ReplayConfig {
	return apartReplayConfigWithSeed(r, base, duration, apartSeed, target, recorder)
}

func apartReplayConfigWithSeed(r *apartRun, base string, duration time.Duration, seed int64, target func() string, recorder *apartReplayRecorder) envoyload.ReplayConfig {
	transport := &apartReplayTransport{
		base: &http.Transport{
			Proxy:               nil,
			MaxIdleConns:        128,
			MaxIdleConnsPerHost: 64,
			IdleConnTimeout:     30 * time.Second,
		},
		target:   target,
		recorder: recorder,
	}
	return envoyload.ReplayConfig{
		BaseURL:      base,
		GitHubSecret: r.stack.Receiver().Env["ENVOY_GITHUB_WEBHOOK_SECRET"],
		SlackSecret:  r.stack.Receiver().Env["ENVOY_SLACK_SIGNING_SECRET"],
		RatePerSec:   apartWebhookRate(r.profile),
		Duration:     duration,
		Seed:         seed,
		Client:       &http.Client{Transport: transport, Timeout: 15 * time.Second},
	}
}

type apartIntakeObserver struct {
	mu                  sync.Mutex
	seenEnvelopes       map[apartExpectedEnvelope]bool
	storedSubjects      map[string][]string
	storedAt            map[string]time.Time
	lastNotificationSeq uint64
	notifyAdvanced      chan struct{}
	lastCISeq           uint64
	ciAdvanced          chan struct{}
	ciEventsCount       int
}

func apartObserveIntake(t *testing.T, ctx context.Context, r *apartRun) *apartIntakeObserver {
	t.Helper()
	obs := &apartIntakeObserver{
		seenEnvelopes:  map[apartExpectedEnvelope]bool{},
		storedSubjects: map[string][]string{},
		storedAt:       map[string]time.Time{},
		notifyAdvanced: make(chan struct{}),
		ciAdvanced:     make(chan struct{}),
	}
	conn := apartConnect(t, r, "apart-driver")
	modern, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	notifyConsumer, err := modern.OrderedConsumer(ctx, bus.Stream, jetstream.OrderedConsumerConfig{DeliverPolicy: jetstream.DeliverAllPolicy})
	if err != nil {
		t.Fatalf("observe %s: %v", bus.Stream, err)
	}
	notifySub, err := notifyConsumer.Consume(func(m jetstream.Msg) {
		meta, err := m.Metadata()
		if err != nil {
			return
		}
		var env contracts.Envelope
		subject := m.Subject()
		var key apartExpectedEnvelope
		hasKey := false
		if strings.HasPrefix(subject, "notifications.github.") || strings.HasPrefix(subject, "notifications.slack.") {
			if json.Unmarshal(m.Data(), &env) == nil && env.DedupeKey != "" {
				key = apartExpectedEnvelope{Topic: subject, DedupeKey: env.DedupeKey}
				hasKey = true
			}
		}
		obs.mu.Lock()
		if hasKey {
			obs.seenEnvelopes[key] = true
		}
		if meta.Sequence.Stream > obs.lastNotificationSeq {
			obs.lastNotificationSeq = meta.Sequence.Stream
			close(obs.notifyAdvanced)
			obs.notifyAdvanced = make(chan struct{})
		}
		obs.mu.Unlock()
	})
	if err != nil {
		t.Fatalf("consume %s: %v", bus.Stream, err)
	}
	t.Cleanup(notifySub.Stop)

	ciConsumer, err := modern.OrderedConsumer(ctx, bus.CIEventsStream, jetstream.OrderedConsumerConfig{DeliverPolicy: jetstream.DeliverAllPolicy})
	if err != nil {
		t.Fatalf("observe %s: %v", bus.CIEventsStream, err)
	}
	ciSub, err := ciConsumer.Consume(func(m jetstream.Msg) {
		meta, err := m.Metadata()
		if err != nil {
			return
		}
		obs.mu.Lock()
		obs.ciEventsCount++
		if meta.Sequence.Stream > obs.lastCISeq {
			obs.lastCISeq = meta.Sequence.Stream
			close(obs.ciAdvanced)
			obs.ciAdvanced = make(chan struct{})
		}
		obs.mu.Unlock()
	})
	if err != nil {
		t.Fatalf("consume %s: %v", bus.CIEventsStream, err)
	}
	t.Cleanup(ciSub.Stop)

	for _, route := range delivery.Routes() {
		sub, err := conn.Subscribe(delivery.Filter(route), func(msg *nats.Msg) {
			msgID := msg.Header.Get(nats.MsgIdHdr)
			if msgID == "" {
				return
			}
			now := time.Now().UTC()
			obs.mu.Lock()
			if !slices.Contains(obs.storedSubjects[msgID], msg.Subject) {
				obs.storedSubjects[msgID] = append(obs.storedSubjects[msgID], msg.Subject)
			}
			obs.storedAt[msgID] = now
			obs.mu.Unlock()
		})
		if err != nil {
			t.Fatalf("subscribe intake deliveries %s: %v", route, err)
		}
		t.Cleanup(func() { _ = sub.Unsubscribe() })
	}
	if err := conn.FlushTimeout(5 * time.Second); err != nil {
		t.Fatalf("flush intake observer subscriptions: %v", err)
	}
	return obs
}

func (obs *apartIntakeObserver) drainNotifications(ctx context.Context, targetSeq uint64) error {
	for {
		obs.mu.Lock()
		last, advanced := obs.lastNotificationSeq, obs.notifyAdvanced
		obs.mu.Unlock()
		if last >= targetSeq {
			return nil
		}
		select {
		case <-advanced:
		case <-ctx.Done():
			return fmt.Errorf("notifications observer reached seq %d, want %d: %w", last, targetSeq, ctx.Err())
		}
	}
}

func (obs *apartIntakeObserver) drainCIEvents(ctx context.Context, targetSeq uint64) error {
	for {
		obs.mu.Lock()
		last, advanced := obs.lastCISeq, obs.ciAdvanced
		obs.mu.Unlock()
		if last >= targetSeq {
			return nil
		}
		select {
		case <-advanced:
		case <-ctx.Done():
			return fmt.Errorf("ci-events observer reached seq %d, want %d: %w", last, targetSeq, ctx.Err())
		}
	}
}

func (obs *apartIntakeObserver) hasEnvelope(key apartExpectedEnvelope) bool {
	obs.mu.Lock()
	defer obs.mu.Unlock()
	return obs.seenEnvelopes[key]
}

func (obs *apartIntakeObserver) subjectsFor(msgID string) []string {
	obs.mu.Lock()
	defer obs.mu.Unlock()
	return slices.Clone(obs.storedSubjects[msgID])
}

func (obs *apartIntakeObserver) recentStoredBefore(at time.Time, window time.Duration) map[string]time.Time {
	obs.mu.Lock()
	defer obs.mu.Unlock()
	out := map[string]time.Time{}
	cutoff := at.Add(-window)
	for msgID, seenAt := range obs.storedAt {
		if !seenAt.Before(cutoff) && !seenAt.After(at) {
			out[msgID] = seenAt
		}
	}
	return out
}

func (obs *apartIntakeObserver) counts() (envelopes, ciEvents int) {
	obs.mu.Lock()
	defer obs.mu.Unlock()
	return len(obs.seenEnvelopes), obs.ciEventsCount
}

type apartProcessedCounts struct {
	ByOutcome map[string]int64            `json:"by_outcome"`
	ByRoute   map[string]map[string]int64 `json:"by_route"`
}

func apartScrapeProcessed(t *testing.T, metricsAddr string) apartProcessedCounts {
	t.Helper()
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Get("http://" + metricsAddr + "/metrics")
	if err != nil {
		t.Fatalf("scrape processor /metrics: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("scrape processor /metrics: HTTP %d", resp.StatusCode)
	}
	counts := apartProcessedCounts{
		ByOutcome: map[string]int64{},
		ByRoute:   map[string]map[string]int64{},
	}
	scanner := bufio.NewScanner(resp.Body)
	prefix := processor.ProcessedMetric + "{"
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		end := strings.IndexByte(line, '}')
		if end < 0 {
			continue
		}
		labelsRaw := line[len(prefix):end]
		valStr := strings.TrimSpace(line[end+1:])
		valFloat, err := strconv.ParseFloat(valStr, 64)
		if err != nil {
			continue
		}
		val := int64(math.Round(valFloat))
		var route, outcome string
		for _, pair := range strings.Split(labelsRaw, ",") {
			k, v, ok := strings.Cut(strings.TrimSpace(pair), "=")
			if !ok {
				continue
			}
			v = strings.Trim(v, `"`)
			switch k {
			case "route":
				route = v
			case "outcome":
				outcome = v
			}
		}
		if outcome == "" {
			continue
		}
		counts.ByOutcome[outcome] += val
		if route != "" {
			if counts.ByRoute[route] == nil {
				counts.ByRoute[route] = map[string]int64{}
			}
			counts.ByRoute[route][outcome] += val
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("read processor /metrics: %v", err)
	}
	return counts
}

func apartDeltaOutcome(after, before apartProcessedCounts, outcome string) int64 {
	return after.ByOutcome[outcome] - before.ByOutcome[outcome]
}

type apartIntakeStateSnapshot struct {
	At                     time.Time            `json:"at"`
	DeliveriesStreamMsgs   uint64               `json:"deliveries_stream_msgs"`
	GitHubPending          uint64               `json:"github_pending"`
	GitHubAckPending       int                  `json:"github_ack_pending"`
	SlackPending           uint64               `json:"slack_pending"`
	SlackAckPending        int                  `json:"slack_ack_pending"`
	CIPendingStreamMsgs    uint64               `json:"ci_pending_stream_msgs"`
	CIPendingPending       uint64               `json:"ci_pending_pending"`
	CIPendingAckPending    int                  `json:"ci_pending_ack_pending"`
	HeldKeys               int                  `json:"held_keys"`
	ObservedEnvelopes      int                  `json:"observed_envelopes"`
	ObservedCIEvents       int                  `json:"observed_ci_events"`
	ProcessorProcessedData apartProcessedCounts `json:"processor_processed"`
}

func apartHeldKeys(t *testing.T, r *apartRun) map[string]bool {
	t.Helper()
	_, js := r.stack.Provisioning(t)
	kv, err := js.KeyValue(bus.IntakeHeldBucket)
	if err != nil {
		t.Fatalf("open %s: %v", bus.IntakeHeldBucket, err)
	}
	keys, err := kv.Keys()
	if errors.Is(err, nats.ErrNoKeysFound) {
		return map[string]bool{}
	}
	if err != nil {
		t.Fatalf("list %s keys: %v", bus.IntakeHeldBucket, err)
	}
	out := make(map[string]bool, len(keys))
	for _, key := range keys {
		if key == bus.IntakeHeldFenceKey {
			continue
		}
		out[key] = true
	}
	return out
}

func apartIntakeSnapshot(t *testing.T, r *apartRun, obs *apartIntakeObserver, metrics apartProcessedCounts) apartIntakeStateSnapshot {
	t.Helper()
	_, js := r.stack.Provisioning(t)
	snap := apartIntakeStateSnapshot{
		At:                     time.Now().UTC(),
		ProcessorProcessedData: metrics,
	}
	if info, err := js.StreamInfo(bus.IntakeDeliveriesStream); err == nil {
		snap.DeliveriesStreamMsgs = info.State.Msgs
	}
	if ci, err := js.ConsumerInfo(bus.IntakeDeliveriesStream, delivery.Durable(delivery.GitHub)); err == nil {
		snap.GitHubPending, snap.GitHubAckPending = ci.NumPending, ci.NumAckPending
	}
	if ci, err := js.ConsumerInfo(bus.IntakeDeliveriesStream, delivery.Durable(delivery.Slack)); err == nil {
		snap.SlackPending, snap.SlackAckPending = ci.NumPending, ci.NumAckPending
	}
	if info, err := js.StreamInfo(bus.IntakeCIPendingStream); err == nil {
		snap.CIPendingStreamMsgs = info.State.Msgs
	}
	if ci, err := js.ConsumerInfo(bus.IntakeCIPendingStream, bus.IntakeCIPendingDurable); err == nil {
		snap.CIPendingPending, snap.CIPendingAckPending = ci.NumPending, ci.NumAckPending
	}
	snap.HeldKeys = len(apartHeldKeys(t, r))
	snap.ObservedEnvelopes, snap.ObservedCIEvents = obs.counts()
	return snap
}

func apartAwaitIntakeDrained(t *testing.T, r *apartRun) bool {
	t.Helper()
	_, js := r.stack.Provisioning(t)
	return testwait.Holds(apartDrainBound, 250*time.Millisecond, func() bool {
		dInfo, err := js.StreamInfo(bus.IntakeDeliveriesStream)
		if err != nil || dInfo.State.Msgs != 0 {
			return false
		}
		for _, route := range delivery.Routes() {
			ci, err := js.ConsumerInfo(bus.IntakeDeliveriesStream, delivery.Durable(route))
			if err != nil || ci.NumPending != 0 || ci.NumAckPending != 0 {
				return false
			}
		}
		pInfo, err := js.StreamInfo(bus.IntakeCIPendingStream)
		if err != nil || pInfo.State.Msgs != 0 {
			return false
		}
		pci, err := js.ConsumerInfo(bus.IntakeCIPendingStream, bus.IntakeCIPendingDurable)
		if err != nil || pci.NumPending != 0 || pci.NumAckPending != 0 {
			return false
		}
		return true
	})
}

type apartUnprocessedDetail struct {
	MessageID        string                  `json:"message_id"`
	Route            delivery.Route          `json:"route"`
	Event            string                  `json:"event"`
	Status           int                     `json:"status"`
	Reason           string                  `json:"reason"`
	MissingEnvelopes []apartExpectedEnvelope `json:"missing_envelopes,omitempty"`
}

type apartListenerTransitionRecord struct {
	Name                  string                   `json:"name"`
	StartedAt             time.Time                `json:"started_at"`
	ReadyAt               time.Time                `json:"ready_at"`
	WindowStart           time.Time                `json:"window_start"`
	WindowEnd             time.Time                `json:"window_end"`
	PreviousPID           int                      `json:"previous_pid"`
	CurrentPID            int                      `json:"current_pid"`
	ExitCode              int                      `json:"exit_code"`
	ShutdownComplete      bool                     `json:"shutdown_complete"`
	Migration             apartMigration           `json:"migration"`
	Before                apartIntakeStateSnapshot `json:"before"`
	AtReady               apartIntakeStateSnapshot `json:"at_ready"`
	Settled               apartIntakeStateSnapshot `json:"settled"`
	DeliveriesAttempted   int                      `json:"deliveries_attempted"`
	Deliveries2xx         int                      `json:"deliveries_2xx"`
	DeliveriesNon2xx      int                      `json:"deliveries_non_2xx"`
	ByStatus              map[string]int           `json:"by_status"`
	Processed2xx          int                      `json:"processed_2xx"`
	Unprocessed2xx        int                      `json:"unprocessed_2xx"`
	Held2xx               int                      `json:"held_2xx"`
	MissingEnvelopes      int                      `json:"missing_envelopes"`
	StillInDeliveryStream int                      `json:"still_in_delivery_stream"`
	ReceiverAnswerLatency envoyload.LatencySummary `json:"receiver_answer_latency"`
	SampleUnprocessed     []apartUnprocessedDetail `json:"sample_unprocessed,omitempty"`
}

func apartListenerTransitions(t *testing.T, ctx context.Context, r *apartRun, work *apartProfileWork, obs *apartIntakeObserver) {
	t.Helper()
	drainedBefore := apartAwaitIntakeDrained(t, r)
	r.verdict.Assert(t, "intake-drained-before-listener-transitions", drainedBefore, map[string]bool{"drained": drainedBefore})

	beforeMetrics := apartScrapeProcessed(t, r.stack.Processor().MetricsAddress)
	recorder := &apartReplayRecorder{}
	replayStart := time.Now().UTC()
	recentPrior := obs.recentStoredBefore(replayStart, stores.DuplicateWindow)
	replayDone := make(chan struct{})
	var replayResult envoyload.ReplayResult
	var replayErr error
	go func() {
		defer close(replayDone)
		base := "http://" + r.stack.Receiver().Address
		replayResult, replayErr = envoyload.ReplayCorpus(ctx, r.corpusDir, apartReplayConfigWithSeed(r, base, apartListenerReplay, apartSeed+1, nil, recorder))
	}()
	var transitions []apartListenerTransitionRecord
	offsets := []struct {
		name    string
		at      time.Duration
		rollout bool
	}{
		{name: "listener-restart", at: 2 * time.Minute, rollout: false},
		{name: "listener-rollout", at: 4 * time.Minute, rollout: true},
	}
	for _, step := range offsets {
		if err := apartUntil(ctx, replayStart.Add(step.at)); err != nil {
			t.Fatal(err)
		}
		rec := apartListenerTransitionRecord{
			Name:      step.name,
			StartedAt: time.Now().UTC(),
			Before:    apartIntakeSnapshot(t, r, obs, apartScrapeProcessed(t, r.stack.Processor().MetricsAddress)),
		}
		old := work.listener()
		rec.PreviousPID = old.Cmd.Process.Pid
		if !step.rollout {
			old.Terminate(t)
			old.WaitExit(t, "session listener restart")
			rec.ExitCode, _ = old.ExitCode()
			next := r.startListener(t)
			rec.Migration = work.move(t, next)
			rec.CurrentPID = next.Cmd.Process.Pid
		} else {
			next := r.startListener(t)
			rec.Migration = work.move(t, next)
			old.Terminate(t)
			old.WaitExit(t, "session listener rollout")
			rec.ExitCode, _ = old.ExitCode()
			rec.CurrentPID = next.Cmd.Process.Pid
		}
		rec.ShutdownComplete = strings.Contains(old.Output.String(), apartListenerShutdownLine)
		rec.ReadyAt = time.Now().UTC()
		rec.AtReady = apartIntakeSnapshot(t, r, obs, apartScrapeProcessed(t, r.stack.Processor().MetricsAddress))
		rec.WindowStart = rec.StartedAt.Add(-30 * time.Second)
		rec.WindowEnd = rec.ReadyAt.Add(30 * time.Second)
		transitions = append(transitions, rec)
		// envoy-listener exits 1 once its ordered shutdown completes (cmd/listener
		// shutdownListener), so its stop is that exit with the completion line.
		r.verdict.Assert(t, step.name+"-changed-process", rec.PreviousPID != rec.CurrentPID && rec.ExitCode == 1 && rec.ShutdownComplete, map[string]any{
			"previous_pid":      rec.PreviousPID,
			"current_pid":       rec.CurrentPID,
			"exit_code":         rec.ExitCode,
			"shutdown_complete": rec.ShutdownComplete,
			"started_at":        rec.StartedAt,
			"ready_at":          rec.ReadyAt,
		})
		// The profile's own check of its operations ran before these moves, so each move is
		// checked here: every live session moved and every stopped churn started again in time.
		r.verdict.Assert(t, step.name+"-sessions-moved", rec.Migration.MoveFailed == 0 && rec.Migration.Restored == rec.Migration.Restores && !rec.Migration.BoundReached, rec.Migration)
	}

	<-replayDone
	r.verdict.Assert(t, "listener-transitions-replay-complete", replayErr == nil, map[string]any{
		"error":                 fmt.Sprint(replayErr),
		"sent":                  replayResult.Sent,
		"by_status":             replayResult.ByStatus,
		"achieved_rate_per_sec": replayResult.AchievedRatePerSec,
	})

	drainedAfter := apartAwaitIntakeDrained(t, r)
	_, js := r.stack.Provisioning(t)
	if info, err := js.StreamInfo(bus.Stream); err == nil {
		drainCtx, cancel := context.WithTimeout(context.Background(), apartSettle)
		_ = obs.drainNotifications(drainCtx, info.State.LastSeq)
		cancel()
	}
	if info, err := js.StreamInfo(bus.CIEventsStream); err == nil {
		drainCtx, cancel := context.WithTimeout(context.Background(), apartSettle)
		_ = obs.drainCIEvents(drainCtx, info.State.LastSeq)
		cancel()
	}

	afterMetrics := apartScrapeProcessed(t, r.stack.Processor().MetricsAddress)
	heldKeys := apartHeldKeys(t, r)
	settledSnap := apartIntakeSnapshot(t, r, obs, afterMetrics)
	captured := recorder.snapshot()

	processedDelta := apartDeltaOutcome(afterMetrics, beforeMetrics, processor.Processed)
	malformedDelta := apartDeltaOutcome(afterMetrics, beforeMetrics, processor.Malformed)
	heldDelta := apartDeltaOutcome(afterMetrics, beforeMetrics, processor.Held)
	bodyAbsentDelta := apartDeltaOutcome(afterMetrics, beforeMetrics, processor.BodyAbsent)

	evaluate := func(items []apartCapturedDelivery) (attempted, ok2xx, non2xx, processed, unprocessed, heldCount, missingEnv, stillStored int, byStatus map[string]int, latencies []float64, samples []apartUnprocessedDetail) {
		byStatus = map[string]int{}
		for _, item := range items {
			attempted++
			statusKey := strconv.Itoa(item.Status)
			if item.Status == 0 {
				statusKey = "transport_error"
			}
			byStatus[statusKey]++
			latencies = append(latencies, item.LatencyMs)
			if item.Status < 200 || item.Status >= 300 {
				non2xx++
				continue
			}
			ok2xx++
			var reasons []string
			var missing []apartExpectedEnvelope
			if item.IdentityErr != "" {
				reasons = append(reasons, "invalid_identity:"+item.IdentityErr)
			}
			if item.MessageID != "" && heldKeys[item.MessageID] {
				heldCount++
				reasons = append(reasons, "held_in_bucket")
			}
			if settledSnap.DeliveriesStreamMsgs > 0 && item.MessageID != "" {
				for _, subj := range obs.subjectsFor(item.MessageID) {
					if _, err := js.GetLastMsg(bus.IntakeDeliveriesStream, subj); err == nil {
						stillStored++
						reasons = append(reasons, "still_in_delivery_stream")
						break
					}
				}
			}
			for _, exp := range item.Expected {
				if !obs.hasEnvelope(exp) {
					missingEnv++
					missing = append(missing, exp)
				}
			}
			if len(missing) > 0 {
				reasons = append(reasons, "missing_notification_envelope")
			}
			if len(reasons) > 0 {
				unprocessed++
				if len(samples) < 20 {
					samples = append(samples, apartUnprocessedDetail{
						MessageID:        item.MessageID,
						Route:            item.Route,
						Event:            item.Event,
						Status:           item.Status,
						Reason:           strings.Join(reasons, ","),
						MissingEnvelopes: missing,
					})
				}
			} else {
				processed++
			}
		}
		return
	}

	for i := range transitions {
		rec := &transitions[i]
		rec.Settled = settledSnap
		var inWindow []apartCapturedDelivery
		for _, item := range captured {
			if (!item.SentAt.Before(rec.WindowStart) && item.SentAt.Before(rec.WindowEnd)) ||
				(!item.AnsweredAt.Before(rec.WindowStart) && item.AnsweredAt.Before(rec.WindowEnd)) {
				inWindow = append(inWindow, item)
			}
		}
		var latencies []float64
		rec.DeliveriesAttempted, rec.Deliveries2xx, rec.DeliveriesNon2xx, rec.Processed2xx, rec.Unprocessed2xx, rec.Held2xx, rec.MissingEnvelopes, rec.StillInDeliveryStream, rec.ByStatus, latencies, rec.SampleUnprocessed = evaluate(inWindow)
		rec.ReceiverAnswerLatency = apartLatencySummary(latencies)
		apartWrite(t, r.out, "apart-"+rec.Name+".json", rec)
		passed := drainedAfter &&
			rec.Deliveries2xx > 0 &&
			rec.Unprocessed2xx == 0 &&
			rec.Held2xx == 0 &&
			rec.MissingEnvelopes == 0 &&
			rec.StillInDeliveryStream == 0 &&
			settledSnap.DeliveriesStreamMsgs == 0 &&
			settledSnap.CIPendingStreamMsgs == 0 &&
			malformedDelta == 0 &&
			heldDelta == 0 &&
			bodyAbsentDelta == 0
		r.verdict.Assert(t, rec.Name+"-receiver-2xx-processed", passed, map[string]any{
			"deliveries_attempted":     rec.DeliveriesAttempted,
			"deliveries_2xx":           rec.Deliveries2xx,
			"deliveries_non_2xx":       rec.DeliveriesNon2xx,
			"by_status":                rec.ByStatus,
			"processed_2xx":            rec.Processed2xx,
			"unprocessed_2xx":          rec.Unprocessed2xx,
			"held_2xx":                 rec.Held2xx,
			"missing_envelopes":        rec.MissingEnvelopes,
			"still_in_delivery_stream": rec.StillInDeliveryStream,
			"drained":                  drainedAfter,
			"malformed_delta":          malformedDelta,
			"held_delta":               heldDelta,
			"body_absent_delta":        bodyAbsentDelta,
			"receiver_answer_latency":  rec.ReceiverAnswerLatency,
		})
	}

	// Verify every 2xx delivery across the entire Part 2 replay as well, and
	// cross-check the processor's processed counter delta against distinct
	// non-duplicate 2xx receipts (accounting for NATS's 2-minute duplicate window).
	allAttempted, all2xx, allNon2xx, allProcessed, allUnprocessed, allHeld, allMissingEnv, allStillStored, allByStatus, _, allSamples := evaluate(captured)
	ordered := slices.Clone(captured)
	slices.SortFunc(ordered, func(a, b apartCapturedDelivery) int {
		if a.SentAt.Before(b.SentAt) {
			return -1
		}
		if a.SentAt.After(b.SentAt) {
			return 1
		}
		return 0
	})
	lastSeenAt := recentPrior
	var distinctNonDup2xx int64
	for _, item := range ordered {
		if item.Status < 200 || item.Status >= 300 || item.MessageID == "" {
			continue
		}
		if prev, seen := lastSeenAt[item.MessageID]; !seen || item.SentAt.Sub(prev) > stores.DuplicateWindow {
			distinctNonDup2xx++
			lastSeenAt[item.MessageID] = item.SentAt
		}
	}
	allPassed := drainedAfter &&
		all2xx > 0 &&
		allUnprocessed == 0 &&
		allHeld == 0 &&
		allMissingEnv == 0 &&
		allStillStored == 0 &&
		settledSnap.DeliveriesStreamMsgs == 0 &&
		settledSnap.CIPendingStreamMsgs == 0 &&
		settledSnap.HeldKeys == 0 &&
		malformedDelta == 0 &&
		heldDelta == 0 &&
		bodyAbsentDelta == 0 &&
		processedDelta >= distinctNonDup2xx
	r.verdict.Assert(t, "listener-transitions-all-2xx-processed", allPassed, map[string]any{
		"deliveries_attempted":   allAttempted,
		"deliveries_2xx":         all2xx,
		"deliveries_non_2xx":     allNon2xx,
		"by_status":              allByStatus,
		"processed_2xx":          allProcessed,
		"unprocessed_2xx":        allUnprocessed,
		"held_2xx":               allHeld,
		"missing_envelopes":      allMissingEnv,
		"still_in_delivery":      allStillStored,
		"distinct_non_dup_2xx":   distinctNonDup2xx,
		"processed_metric_delta": processedDelta,
		"malformed_delta":        malformedDelta,
		"held_delta":             heldDelta,
		"body_absent_delta":      bodyAbsentDelta,
		"deliveries_stream_msgs": settledSnap.DeliveriesStreamMsgs,
		"ci_pending_stream_msgs": settledSnap.CIPendingStreamMsgs,
		"held_keys":              settledSnap.HeldKeys,
		"drained":                drainedAfter,
		"sample_unprocessed":     allSamples,
	})
}

func apartLatencySummary(ms []float64) envoyload.LatencySummary {
	if len(ms) == 0 {
		return envoyload.LatencySummary{}
	}
	sorted := slices.Clone(ms)
	slices.Sort(sorted)
	rank := func(p int) *float64 {
		idx := max(0, int(math.Ceil(float64(p)/100*float64(len(sorted))))-1)
		v := sorted[idx]
		return &v
	}
	maxVal := sorted[len(sorted)-1]
	return envoyload.LatencySummary{
		Count: len(sorted),
		P50MS: rank(50),
		P99MS: rank(99),
		MaxMS: &maxVal,
	}
}
