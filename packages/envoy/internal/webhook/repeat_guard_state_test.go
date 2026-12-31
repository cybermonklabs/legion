package webhook

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type repeatObserver func(context.Context, string, map[string]any) error

func (f repeatObserver) Observe(ctx context.Context, event string, body map[string]any) error {
	return f(ctx, event, body)
}

func TestWebhookRepeatConcurrentAttemptCannotConfirmActiveWork(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	rig := newCILaneRigOn(t, url, nil)
	open := newRepeatTestBucket(t, rig.client)
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan int, 1)
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	var observed atomic.Int32
	observer := repeatObserver(func(ctx context.Context, _ string, _ map[string]any) error {
		if observed.Add(1) == 1 {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	})
	makeHandler := func() http.Handler {
		return GitHubHandler("s", "@legion", "", rig.client, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
			WithGitHubRepeatGuard(NewRepeatGuard(open)), WithMergeState(observer))
	}
	first, second := makeHandler(), makeHandler()
	body, delivery := githubFixtureBody(t, "push.json"), uuid.NewString()
	request := func() *http.Request { return repeatGitHubRequest("push", delivery, "s", body) }
	go func() {
		answer := httptest.NewRecorder()
		first.ServeHTTP(answer, request())
		done <- answer.Code
	}()
	testwait.Receive(t, "the first attempt to reach its last write", entered)
	expectWebhookStatus(t, second, request(), http.StatusServiceUnavailable)
	close(release)
	if got := testwait.Receive(t, "the first attempt to answer", done); got != http.StatusOK {
		t.Fatalf("first attempt answered %d, want 200", got)
	}
	expectWebhookStatus(t, second, request(), http.StatusOK)
	if got := observed.Load(); got != 1 {
		t.Fatalf("final write called %d times, want one", got)
	}
}

func TestWebhookRepeatRetriesFailedFinalWriteAndSettlesThroughCancellation(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	rig := newCILaneRigOn(t, url, nil)
	guard := NewRepeatGuard(newRepeatTestBucket(t, rig.client))
	attempt := 0
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	observer := repeatObserver(func(context.Context, string, map[string]any) error {
		attempt++
		if attempt == 1 {
			return errors.New("final write unavailable")
		}
		cancel()
		return nil
	})
	handler := GitHubHandler("s", "@legion", "", rig.client, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
		WithGitHubRepeatGuard(guard), WithMergeState(observer))
	body, delivery := githubFixtureBody(t, "push.json"), uuid.NewString()
	request := func() *http.Request { return repeatGitHubRequest("push", delivery, "s", body) }
	expectWebhookStatus(t, handler, request().WithContext(ctx), http.StatusServiceUnavailable)
	answer := &repeatSuccessWriter{ResponseRecorder: httptest.NewRecorder(), onSuccess: func() {
		claim, err := guard.acquire(t.Context(), repeatKey("github", delivery), ciPublishIDs{})
		if err != nil || claim != nil {
			t.Errorf("the delivery was not marked handled before the 200: claim=%v err=%v", claim, err)
		}
	}}
	handler.ServeHTTP(answer, request().WithContext(ctx))
	if answer.Code != http.StatusOK {
		t.Fatalf("canceled request answered %d %q, want 200", answer.Code, answer.Body.String())
	}
	expectWebhookStatus(t, handler, request(), http.StatusOK)
	if attempt != 2 || len(rig.notificationSubjects(t)) != 1 {
		t.Fatalf("final write attempted %d times, notifications %v, want two attempts and one notification", attempt, rig.notificationSubjects(t))
	}
}

type repeatSuccessWriter struct {
	*httptest.ResponseRecorder
	onSuccess func()
}

func (w *repeatSuccessWriter) WriteHeader(status int) {
	if status >= 200 && status < 300 {
		w.onSuccess()
	}
	w.ResponseRecorder.WriteHeader(status)
}

func TestWebhookRepeatReclaimsExpiredLeaseAndFencesFormerOwner(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	rig := newCILaneRigOn(t, url, nil)
	open := newRepeatTestBucket(t, rig.client)
	old, later := NewRepeatGuard(open), NewRepeatGuard(open)
	key := repeatKey("github", sharedDelivery)
	first, err := old.acquire(t.Context(), key, privateCIIDs("old-secret", sharedDelivery))
	if err != nil || first == nil {
		t.Fatalf("first claim = %v, %v", first, err)
	}
	if active, err := later.acquire(t.Context(), key, ciPublishIDs{}); active != nil || !errors.Is(err, errRepeatActive) {
		t.Fatalf("active claim = %v, %v, want busy", active, err)
	}
	later.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	second, err := later.acquire(t.Context(), key, privateCIIDs("new-secret", sharedDelivery))
	if err != nil || second == nil {
		t.Fatalf("expired claim = %v, %v, want a new lease", second, err)
	}
	if second.ciIDs != first.ciIDs {
		t.Fatal("a successor changed the CI publication IDs of the expired claim")
	}
	if err := first.markHandled(t.Context()); !bus.IsCASConflict(err) {
		t.Fatalf("former owner marked another attempt's claim: %v", err)
	}
	if err := second.markHandled(t.Context()); err != nil {
		t.Fatalf("current owner could not mark handled: %v", err)
	}
	if handled, err := NewRepeatGuard(open).acquire(t.Context(), key, ciPublishIDs{}); handled != nil || err != nil {
		t.Fatalf("handled claim = %v, %v, want a repeat", handled, err)
	}
}

func TestWebhookRepeatValidatesBeforeClaimAndSeparatesProvidersAndAppStatus(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	rig := newCILaneRigOn(t, url, nil)
	open := newRepeatTestBucket(t, rig.client)
	opens := 0
	guard := NewRepeatGuard(func(ctx context.Context) (bus.KeyValue, error) {
		opens++
		return open(ctx)
	})
	bodies := bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil)
	recorder := &mockRecorder{}
	publisher := &repeatCIEffects{Client: rig.client}
	github := GitHubHandler("s", "@legion", "", publisher, recorder, bodies,
		WithGitHubRepeatGuard(guard), WithStatusApp(ciCopyStatusApp))
	slackClock := clocktest.New(time.Now())
	slack := SlackHandler("s", publisher, bodies, WithSlackRepeatGuard(guard), WithSlackClock(slackClock))
	delivery := uuid.NewString()
	body := githubFixtureBody(t, "status-example.json")
	expectWebhookStatus(t, github, repeatGitHubRequest("status", delivery, "old-secret", body), http.StatusUnauthorized)
	expectWebhookStatus(t, github, repeatGitHubRequest("status", delivery, "s", []byte(`{`)), http.StatusBadRequest)
	if opens != 0 {
		t.Fatalf("invalid GitHub requests opened the bucket %d times", opens)
	}
	expectWebhookStatus(t, github, repeatGitHubRequest("status", delivery, "s", body), http.StatusOK)
	for range 2 {
		req := repeatGitHubRequest("status", delivery, "s", body)
		req.Header.Set("X-GitHub-Hook-Installation-Target-Type", "integration")
		req.Header.Set("X-GitHub-Hook-Installation-Target-ID", ciCopyStatusApp)
		expectWebhookStatus(t, github, req, http.StatusOK)
	}
	if count := len(recorder.statusCalls); count != 1 {
		t.Fatalf("CI status recorded %d times, want one from the targeted App", count)
	}
	body = []byte(`{"type":"event_callback","event_id":"` + delivery + `","team_id":"T01234567","event":{"type":"message","channel":"C01234567","user":"U01234567","text":"hello world"}}`)
	before := opens
	for _, secret := range []string{"wrong", "s", "s"} {
		req := httptest.NewRequest(http.MethodPost, "/webhook/slack", bytes.NewReader(body))
		ts := strconv.FormatInt(slackClock.Now().Unix(), 10)
		req.Header.Set("X-Slack-Request-Timestamp", ts)
		req.Header.Set("X-Slack-Signature", slackSign(secret, ts, body))
		if secret == "wrong" {
			expectWebhookStatus(t, slack, req, http.StatusUnauthorized)
			if opens != before {
				t.Fatalf("invalid Slack signature opened the bucket")
			}
		} else {
			expectWebhookStatus(t, slack, req, http.StatusOK)
			slackClock.Advance(time.Hour)
		}
	}
	if subjects := rig.notificationSubjects(t); len(subjects) != 1 || publisher.ordinary != 1 {
		t.Fatalf("notifications %v and %d sends, want the Slack message once", subjects, publisher.ordinary)
	}
}

func TestWebhookRepeatKeepsReadinessFromTheTargetedCheckRun(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	rig := newCILaneRigOn(t, url, nil)
	epoch := addCopyStream(t, rig.js, 12*time.Hour)
	publisher, recorder := &repeatCIEffects{Client: rig.client}, &mockRecorder{}
	handler := GitHubHandler("s", "@legion", "", publisher, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
		WithGitHubRepeatGuard(NewRepeatGuard(newRepeatTestBucket(t, rig.client))), WithStatusApp(ciCopyStatusApp),
		WithCICopies(true, func() int64 { return epoch }, copyEpochRead(&epoch)))
	body, delivery := githubFixtureBody(t, "recorded/check_run-created.json"), uuid.NewString()
	expectWebhookStatus(t, handler, repeatGitHubRequest("check_run", delivery, "s", body), http.StatusOK)
	if publisher.ordinary != 0 || publisher.copies != 1 || len(recorder.calls) != 1 {
		t.Fatalf("first hook: CI copies=%d records=%d notifications=%d, want 1, 1, 0", publisher.copies, len(recorder.calls), publisher.ordinary)
	}
	for range 2 {
		req := repeatGitHubRequest("check_run", delivery, "s", body)
		req.Header.Set("X-GitHub-Hook-Installation-Target-Type", "integration")
		req.Header.Set("X-GitHub-Hook-Installation-Target-ID", ciCopyStatusApp)
		expectWebhookStatus(t, handler, req, http.StatusOK)
	}
	want := contracts.GithubSubject("scrubbed-login-2", "Hello-World", contracts.GithubReadinessKind)
	if subjects := rig.notificationSubjects(t); len(subjects) != 1 || subjects[0] != want {
		t.Fatalf("notifications %v, want %s once", subjects, want)
	}
	if publisher.ordinary != 1 || publisher.copies != 1 || len(recorder.calls) != 1 {
		t.Fatalf("across hooks: CI copies=%d records=%d notifications=%d, want 1, 1, 1", publisher.copies, len(recorder.calls), publisher.ordinary)
	}
}
