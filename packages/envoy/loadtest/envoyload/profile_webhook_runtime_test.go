package envoyload

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

type profileSlackRequest struct {
	body              []byte
	header            http.Header
	started, answered time.Time
	status            int
}

type profileSlackRuntimeRig struct {
	*profileWebhookRig
	work     *loadWorkload
	store    memoryStore
	client   *listenerclient.Client
	mu       sync.Mutex
	requests []profileSlackRequest
	before   func(*http.Request, []byte)
}

func newProfileSlackRuntimeRig(t *testing.T) *profileSlackRuntimeRig {
	t.Helper()
	rig := &profileSlackRuntimeRig{profileWebhookRig: newProfileWebhookRig(t)}
	rig.work, rig.store = timingTestWorkload(t)
	rig.work.oc.Run = &EffectiveRun{}
	rig.work.webhookSecret, rig.work.legacy = "profile-secret", rig.js
	var err error
	rig.work.js, err = jetstream.New(rig.bus.Connection())
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.work.tracker.ObserveStream(rig.ctx, rig.work.js, bus.Stream); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		one := profileSlackRequest{body: raw, header: r.Header.Clone(), started: time.Now().UTC()}
		if rig.before != nil {
			rig.before(r, raw)
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		answer := httptest.NewRecorder()
		rig.slack.ServeHTTP(answer, r)
		one.answered, one.status = time.Now().UTC(), answer.Code
		rig.mu.Lock()
		rig.requests = append(rig.requests, one)
		rig.mu.Unlock()
		for name, values := range answer.Header() {
			w.Header()[name] = values
		}
		w.WriteHeader(answer.Code)
		_, _ = w.Write(answer.Body.Bytes())
	}))
	t.Cleanup(server.Close)
	rig.client = &listenerclient.Client{URL: server.URL}
	rig.work.opts.HTTP = &http.Client{Timeout: 5 * time.Second, Transport: workloadTransport{base: http.DefaultTransport, work: rig.work}}
	return rig
}

func profileSlackSchedule(t *testing.T) Schedule {
	t.Helper()
	profile := resolveTestProfile(t, committedTestProfiles(t), "1", map[string]float64{"webhook_deliveries_per_s": 2})
	full, err := buildRampedSchedule(profile, 841, 0, 20*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	schedule := Schedule{Seed: 841, Duration: 2 * time.Second, resolved: &resolvedSchedule{profile: &peakConstruction{}}}
	for _, hook := range full.Webhooks {
		if hook.Route != "slack" {
			continue
		}
		hook.At = time.Duration(float64(hook.At) / float64(full.Duration) * float64(time.Second))
		schedule.Webhooks = append(schedule.Webhooks, hook)
	}
	return schedule
}

func (r *profileSlackRuntimeRig) run(ctx context.Context, schedule Schedule) error {
	return r.runBeside(ctx, &EventContext{}, schedule, nil)
}

func (r *profileSlackRuntimeRig) runBeside(ctx context.Context, events *EventContext, schedule Schedule, kept *ScheduleKept) error {
	schedule = withAnswerRoom(schedule)
	actions := loadActions(events, schedule, ScheduleRunOptions{Webhook: func(ctx context.Context, hook ProfileWebhook) error {
		return r.work.webhook(ctx, r.client, hook)
	}})
	slices.SortStableFunc(actions, func(a, b loadAction) int { return cmp.Compare(a.at, b.at) })
	return events.runLanes(ctx, schedule.Duration, actions, nil, ScheduleRunOptions{Kept: kept})
}

func TestProfileWebhookRuntimeSlackScheduleRetainsOriginalBodies(t *testing.T) {
	t.Parallel()
	rig := newProfileSlackRuntimeRig(t)
	schedule := profileSlackSchedule(t)
	if len(schedule.Webhooks) != 15 {
		t.Fatalf("Slack attempts = %d, want 15", len(schedule.Webhooks))
	}
	started := time.Now().UTC()
	if err := rig.run(rig.ctx, schedule); err != nil {
		t.Fatal(err)
	}
	ended := time.Now().UTC()
	items := rig.storedAfter(t, 0)
	if len(items) != 7 {
		t.Fatalf("15 Slack attempts stored %d notifications, want 7", len(items))
	}
	if got := rig.work.tracker.MeasureSteadyWindow(started, ended).WebhookDeliveriesPerS["slack"]["event_callback"] * ended.Sub(started).Seconds(); got < 14.999 || got > 15.001 {
		t.Fatalf("observed Slack deliveries = %g, want all 15 attempts", got)
	}
	byID := map[string]profileSlackRequest{}
	retries := 0
	for _, request := range rig.requests {
		var body struct {
			EventID string `json:"event_id"`
		}
		if err := json.Unmarshal(request.body, &body); err != nil {
			t.Fatal(err)
		}
		if body.EventID == "" || request.status != http.StatusOK {
			t.Fatalf("invalid accepted Slack callback: %+v", request)
		}
		seconds, err := strconv.ParseInt(request.header.Get("X-Slack-Request-Timestamp"), 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		signedAt := time.Unix(seconds, 0)
		_, signature := SignSlackDelivery("profile-secret", signedAt, request.body)
		if signedAt.Before(started.Truncate(time.Second)) || signedAt.After(request.started) || request.header.Get("X-Slack-Signature") != signature {
			t.Fatalf("Slack callback was not signed within its actual request interval: %+v", request.header)
		}
		if original, found := byID[body.EventID]; found {
			retries++
			if !bytes.Equal(original.body, request.body) || !original.answered.Before(request.started) || request.header.Get("X-Slack-Retry-Num") == "" || request.header.Get("X-Slack-Retry-Reason") != "http_timeout" {
				t.Fatalf("retry lost its original body, completion order or Slack metadata: original=%+v retry=%+v", original, request)
			}
		} else {
			if request.header.Get("X-Slack-Retry-Num") != "" {
				t.Fatal("retry arrived before its original")
			}
			byID[body.EventID] = request
		}
	}
	if len(rig.requests) != 15 || len(byID) != 7 || retries != 8 {
		t.Fatalf("requests=%d originals=%d retries=%d, want 15/7/8", len(rig.requests), len(byID), retries)
	}
	for _, item := range items {
		if _, found := byID[item.SourceEventID]; !found || item.Source != "slack" || item.Topic == "" {
			t.Fatalf("store has no original callback: %+v", item)
		}
	}
	var parts []string
	for _, part := range rig.work.oc.Recorder.eventParts {
		parts = append(parts, part.Object)
	}
	recorded, linked := 0, 0
	for _, line := range timingTestLines(t, rig.store, parts) {
		if line.Kind != "profile_webhook_attempt" {
			continue
		}
		var attempt profileWebhookAttempt
		if err := json.Unmarshal(line.Value, &attempt); err != nil {
			t.Fatal(err)
		}
		original, found := byID[attempt.EventID]
		if !found || attempt.Error != "" || attempt.Status != http.StatusOK || attempt.SentAt == nil || attempt.AnsweredAt == nil || attempt.ScheduledAt == nil || attempt.BodySHA256 != sha256Hex(original.body) || attempt.BodyBytes != len(original.body) {
			t.Fatalf("recorded attempt does not match its accepted request: %s", line.Value)
		}
		recorded++
		if attempt.Original == 0 {
			continue
		}
		linked++
		if attempt.Retry == 0 || attempt.DuplicateWindow != 72*time.Hour || attempt.OriginalAnsweredAt == nil || !attempt.OriginalAnsweredAt.Before(*attempt.SentAt) || attempt.OriginalStored == nil || attempt.OriginalStored.StreamSeq == 0 {
			t.Fatalf("recorded retry lacks its original's completion, store or window: %s", line.Value)
		}
	}
	if recorded != 15 || linked != 8 {
		t.Fatalf("recorded attempts/retries = %d/%d, want 15/8", recorded, linked)
	}
	original := rig.requests[0]
	var body map[string]any
	if err := json.Unmarshal(original.body, &body); err != nil {
		t.Fatal(err)
	}
	body["event_id"] = "distinct-runtime-control"
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(rig.ctx, http.MethodPost, rig.client.URL+"/webhook/slack", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header = rig.work.webhookHeader(ProfileWebhook{Route: "slack"}, "distinct-runtime-control", raw, time.Now().UTC())
	response, err := rig.work.opts.HTTP.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK || len(rig.storedAfter(t, 0)) != 8 {
		t.Fatal("a distinct new event did not add an eighth store")
	}
	info, err := rig.js.StreamInfo(bus.Stream, nats.Context(rig.ctx))
	if err != nil {
		t.Fatal(err)
	}
	if info.Config.Duplicates != 72*time.Hour {
		t.Fatalf("actual duplicate window = %s, want 72h", info.Config.Duplicates)
	}
	if _, _, err := rig.work.writeAnswers(rig.ctx, nil); err != nil {
		t.Fatal(fmt.Errorf("retain HTTP answers: %w", err))
	}
}

func profileSlackPair() (ProfileWebhook, ProfileWebhook) {
	return ProfileWebhook{At: time.Millisecond, Route: "slack", Event: "event_callback", recipe: &peakWebhook{notifying: true, target: 1, serial: 1, retries: 1}},
		ProfileWebhook{At: 2 * time.Millisecond, Route: "slack", Event: "event_callback", recipe: &peakWebhook{target: 1, serial: 2, retryOf: 1}}
}

func TestProfileWebhookRuntimeSlackRefusesInvalidOriginals(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"missing", "failed", "target", "route", "body", "window", "expired", "window read"} {
		t.Run(name, func(t *testing.T) {
			rig := newProfileSlackRuntimeRig(t)
			original, retry := profileSlackPair()
			if name == "window" || name == "expired" {
				info, err := rig.js.StreamInfo(bus.Stream, nats.Context(rig.ctx))
				if err != nil {
					t.Fatal(err)
				}
				info.Config.Duplicates = 100 * time.Millisecond
				if _, err := rig.js.UpdateStream(&info.Config, nats.Context(rig.ctx)); err != nil {
					t.Fatal(err)
				}
			}
			if name != "missing" {
				handler := rig.slack
				if name == "failed" {
					rig.slack = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						http.Error(w, "not stored", http.StatusServiceUnavailable)
					})
				}
				err := rig.work.webhook(rig.ctx, rig.client, original)
				rig.slack = handler
				if (err != nil) != (name == "failed") {
					t.Fatalf("original: %v", err)
				}
			}
			switch name {
			case "target":
				retry.recipe.target++
			case "route":
				retry.Route = "github"
			case "body":
				rig.work.profileWebhooks.originals[1].raw[0] = '['
			case "window":
				retry.At = time.Second
			case "expired":
				if err := workloadSleep(rig.ctx, 150*time.Millisecond); err != nil {
					t.Fatal(err)
				}
			case "window read":
				if err := rig.js.DeleteStream(bus.Stream, nats.Context(rig.ctx)); err != nil {
					t.Fatal(err)
				}
			}
			before := len(rig.requests)
			if err := rig.work.webhook(rig.ctx, rig.client, retry); err == nil {
				t.Fatal("invalid retry was accepted")
			}
			if len(rig.requests) != before {
				t.Fatal("invalid retry reached HTTP instead of being refused")
			}
			if name == "failed" && len(rig.storedAfter(t, 0)) != 0 {
				t.Fatal("failed original stored a notification")
			}
			var parts []string
			for _, part := range rig.work.oc.Recorder.eventParts {
				parts = append(parts, part.Object)
			}
			lines := timingTestLines(t, rig.store, parts)
			last := lines[len(lines)-1]
			var attempt profileWebhookAttempt
			if last.Kind != "profile_webhook_attempt" || json.Unmarshal(last.Value, &attempt) != nil || attempt.Original != 1 || attempt.Error == "" || attempt.SentAt != nil {
				t.Fatalf("refused retry lost its original link or failure evidence: %s", last.Value)
			}
		})
	}
}

// A retry whose original the system refused is never sent, and the run goes on: the retry keeps the
// original's status, and an event that explains the original explains it, though the retry is due
// after that event's window has closed. The control is the same pair with no event.
func TestProfileWebhookRuntimeSlackRetryOfARefusedOriginalKeepsItsRefusal(t *testing.T) {
	t.Parallel()
	for _, explained := range []bool{false, true} {
		t.Run(fmt.Sprintf("explained %t", explained), func(t *testing.T) {
			rig := newProfileSlackRuntimeRig(t)
			original, retry := profileSlackPair()
			retry.At = 300 * time.Millisecond
			events, over := &EventContext{}, func(time.Time) {}
			if explained {
				now := time.Now()
				over = events.load.outages.open("kill_nats_server", 0, now, now.Add(time.Hour), serviceAway, nil)
			}
			rig.slack = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				over(time.Now())
				http.Error(w, "not stored", http.StatusServiceUnavailable)
			})
			schedule := Schedule{Seed: 1, Duration: time.Second, Webhooks: []ProfileWebhook{original, retry}, resolved: &resolvedSchedule{profile: &peakConstruction{}}}
			var kept ScheduleKept
			if err := rig.runBeside(rig.ctx, events, schedule, &kept); err != nil {
				t.Fatalf("the run ended with %v, want it to go on past both refusals", err)
			}
			const axis = "webhook_deliveries_per_s/slack/event_callback"
			load := stepLoad(kept, 0, schedule.Duration, nil, nil)
			if got := load.Refused[axis]; load.Steady[axis] != (LoadCounts{Planned: 2, Sent: 1}) || got.Explained["503"]+got.Unexplained["503"] != 2 {
				t.Errorf("the step records %+v and %+v refused, want 2 planned, the original alone sent, none accepted and both refused", load.Steady[axis], got)
			}
			if len(rig.requests) != 1 {
				t.Errorf("the intake took %d requests, want the original alone", len(rig.requests))
			}
			refused, _ := events.load.outages.kept()
			if len(refused) != 2 {
				t.Fatalf("the load errors are %s, want the original's and the retry's", workloadRaw(refused))
			}
			for i, failed := range refused {
				if failed.Action != actionWebhook || failed.Status != "503" || (failed.Event != nil) != explained || (failed.Cause != nil) != (i == 1) {
					t.Errorf("load error %d is %s, want a webhook's 503, explained %t, with a cause for the retry alone", i, workloadRaw(failed), explained)
				}
			}
			if cause := refused[1].Cause; cause != nil && (cause.Action != actionWebhook || cause.StartedAt.Before(refused[0].StartedAt) || cause.EndedAt.After(refused[0].EndedAt)) {
				t.Errorf("the retry's cause is %s, want the original's call, %s", workloadRaw(cause), workloadRaw(refused[0]))
			}
		})
	}
}

func TestProfileWebhookRuntimeSlackWaitsOnlyForItsOriginal(t *testing.T) {
	t.Parallel()
	rig := newProfileSlackRuntimeRig(t)
	original, retry := profileSlackPair()
	unrelated := ProfileWebhook{At: 3 * time.Millisecond, Route: "slack", Event: "event_callback", recipe: &peakWebhook{notifying: true, target: 2, serial: 3}}
	entered, progressed, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	rig.before = func(r *http.Request, raw []byte) {
		var body struct {
			Event struct {
				Channel string `json:"channel"`
			} `json:"event"`
		}
		if json.Unmarshal(raw, &body) != nil {
			return
		}
		if body.Event.Channel == "C1" && r.Header.Get("X-Slack-Retry-Num") == "" {
			close(entered)
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}
		if body.Event.Channel == "C2" {
			close(progressed)
		}
	}
	schedule := Schedule{Seed: 1, Duration: 300 * time.Millisecond, Webhooks: []ProfileWebhook{original, retry, unrelated}, resolved: &resolvedSchedule{profile: &peakConstruction{}}}
	done := make(chan error, 1)
	go func() { done <- rig.run(rig.ctx, schedule) }()
	select {
	case <-entered:
	case <-rig.ctx.Done():
		t.Fatal(rig.ctx.Err())
	}
	select {
	case <-progressed:
	case <-rig.ctx.Done():
		t.Fatal("unrelated traffic waited for the blocked original")
	}
	once.Do(func() { close(release) })
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var first, repeated profileSlackRequest
	for _, request := range rig.requests {
		var body struct {
			Event struct {
				Channel string `json:"channel"`
			} `json:"event"`
		}
		if err := json.Unmarshal(request.body, &body); err != nil {
			t.Fatal(err)
		}
		if body.Event.Channel != "C1" {
			continue
		}
		if request.header.Get("X-Slack-Retry-Num") == "" {
			first = request
		} else {
			repeated = request
		}
	}
	if first.answered.IsZero() || repeated.started.IsZero() || !first.answered.Before(repeated.started) || !bytes.Equal(first.body, repeated.body) {
		t.Fatalf("retry did not wait for its original: original=%+v retry=%+v", first, repeated)
	}
	if len(rig.storedAfter(t, 0)) != 2 {
		t.Fatal("original, unrelated and retry did not conserve two stores")
	}
}

func TestProfileWebhookRetryScheduleConservesStoresAndRejectsBrokenLinks(t *testing.T) {
	t.Parallel()
	profile := resolveTestProfile(t, committedTestProfiles(t), "1", map[string]float64{"webhook_deliveries_per_s": 2})
	schedule, err := buildRampedSchedule(profile, 841, 97*time.Second, 20*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	attempts, originals, retries, stores := 0, 0, 0, 0
	for _, hook := range schedule.Webhooks {
		if hook.Route != "slack" || hook.At < 97*time.Second {
			continue
		}
		attempts++
		if hook.recipe.retryOf == 0 {
			originals++
		} else {
			retries++
		}
	}
	for _, message := range schedule.Messages {
		if message.Family == "slack" && message.At >= 97*time.Second {
			stores++
		}
	}
	if attempts != 15 || originals != 7 || retries != 8 || stores != 7 {
		t.Fatalf("steady attempts/originals/retries/stores = %d/%d/%d/%d, want 15/7/8/7", attempts, originals, retries, stores)
	}
	for _, name := range []string{"dangling", "cycle", "not Slack", "not earlier", "target", "action", "window", "phase", "count"} {
		t.Run(name, func(t *testing.T) {
			original, retry := profileSlackPair()
			s := Schedule{Seed: 1, Duration: 100 * time.Hour, Webhooks: []ProfileWebhook{original, retry}, resolved: &resolvedSchedule{profile: &peakConstruction{}}}
			switch name {
			case "dangling":
				retry.recipe.retryOf = 99
			case "cycle":
				original.recipe.retryOf = 2
			case "not Slack":
				retry.Route = "github"
			case "not earlier":
				retry.At = original.At
			case "target":
				retry.recipe.target++
			case "action":
				retry.recipe.action = "changed"
			case "window":
				retry.At = original.At + 72*time.Hour
			case "phase":
				s.resolved.profile.ramp = 1500 * time.Microsecond
			case "count":
				original.recipe.retries++
			}
			s.Webhooks = []ProfileWebhook{original, retry}
			if err := s.validatePhysical(); err == nil {
				t.Fatal("broken retry linkage passed physical validation")
			}
		})
	}
}
