package redeliver_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/webhooktest"
)

// The whole path: GitHub delivers to the listener's GitHub webhook, the delivery fails, the sweep
// asks GitHub to redeliver it, and GitHub re-sends the original request to the listener.
//   - A delivery the listener refused while starting (503) is recovered: the stream then holds it.
//   - A delivery that reached the stream but that GitHub recorded as failed (the reply came too
//     late) is redelivered, and the stream still holds it once.
//   - A delivery the listener refused with 400 (a build that could not read it) is asked for
//     again like any other failure, recovered once the listener reads it, and logged recovered.
func TestWebhookRedelivery_TheSweepRecoversFailedDeliveriesThroughTheListener(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	publisher, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("failed to connect bus: %v", err)
	}
	t.Cleanup(publisher.Close)
	handler := webhooktest.GitHubHandler(redeliverySecret, "@legion", "", publisher, refusingRecorder{t})
	var started, refusing atomic.Bool
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !started.Load() {
			http.Error(w, `{"error":"service starting"}`, http.StatusServiceUnavailable)
			return
		}
		if refusing.Load() {
			http.Error(w, `{"error":"unreadable body"}`, http.StatusBadRequest)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(listener.Close)
	send := func(attempt githubtest.Attempt) int {
		req, err := http.NewRequest(http.MethodPost, listener.URL+"/webhook/github", bytes.NewReader(attempt.Payload))
		if err != nil {
			t.Fatalf("build delivery: %v", err)
		}
		req.Header.Set("X-GitHub-Delivery", attempt.GUID)
		req.Header.Set("X-GitHub-Event", attempt.Event)
		req.Header.Set("X-Hub-Signature-256", "sha256="+hmacHex(redeliverySecret, string(attempt.Payload)))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("deliver %s: %v", attempt.GUID, err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	key, pemText := githubtest.Key(t)
	github := githubtest.NewWebhook(t, &key.PublicKey, "Iv1.integration", send)

	review := []byte(`{
		"action": "submitted",
		"repository": {"name": "widgets", "owner": {"login": "acme"}, "full_name": "acme/widgets"},
		"pull_request": {"number": 7, "head": {"sha": "abcdef1234567890abcdef1234567890abcdef12"}},
		"review": {"state": "approved", "body": "ship it", "commit_id": "abcdef1234567890abcdef1234567890abcdef12", "user": {"login": "reviewer"}},
		"sender": {"login": "reviewer", "type": "User"}
	}`)
	whileStarting := githubtest.Attempt{GUID: "delivery-while-starting", Event: "pull_request_review", Payload: review}
	if code := send(whileStarting); code != http.StatusServiceUnavailable {
		t.Fatalf("delivery while starting answered %d, want 503", code)
	}
	refused := github.Record(whileStarting, "submitted", 7, http.StatusServiceUnavailable, time.Now().Add(-3*time.Minute))

	started.Store(true)
	tooLate := githubtest.Attempt{GUID: "delivery-too-late", Event: "pull_request_review", Payload: review}
	if code := send(tooLate); code != http.StatusOK {
		t.Fatalf("delivery after start answered %d, want 200", code)
	}
	late := github.Record(tooLate, "submitted", 7, http.StatusGatewayTimeout, time.Now().Add(-2*time.Minute))

	refusing.Store(true)
	unreadable := githubtest.Attempt{GUID: "delivery-refused", Event: "pull_request_review", Payload: review}
	if code := send(unreadable); code != http.StatusBadRequest {
		t.Fatalf("delivery to the refusing build answered %d, want 400", code)
	}
	rejected := github.Record(unreadable, "submitted", 7, http.StatusBadRequest, time.Now().Add(-time.Minute))
	refusing.Store(false)

	stateConn := testnats.Connect(t, uri)
	t.Cleanup(stateConn.Close)
	js, err := stateConn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	state, err := redeliver.OpenState(t.Context(), stateConn, js, 1)
	if err != nil {
		t.Fatalf("open redelivery state: %v", err)
	}
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.integration", PEM: pemText}, github.URL())
	if err != nil {
		t.Fatalf("App client: %v", err)
	}
	var logs logtest.Buffer
	sweeper := &redeliver.Sweeper{GitHub: client, Open: opened(state), Logger: slog.New(slog.NewTextHandler(&logs, nil))}
	if _, err := sweeper.Sweep(context.Background(), redeliver.Options{}); err != nil {
		t.Fatalf("sweep: %v", err)
	}

	if got, want := slices.Sorted(slices.Values(github.Requests())), slices.Sorted(slices.Values([]int64{refused.ID, late.ID, rejected.ID})); !slices.Equal(got, want) {
		t.Fatalf("redelivery requests %v, want every failed delivery %v", got, want)
	}
	got := slices.Sorted(slices.Values(streamDedupeKeys(t, publisher, "notifications.github.acme.widgets.pr.7.review")))
	if want := []string{"github.delivery-refused", "github.delivery-too-late", "github.delivery-while-starting"}; !slices.Equal(got, want) {
		t.Fatalf("stream holds %v on the review topic, want %v", got, want)
	}
	for _, row := range github.Log() {
		if row.Redelivery && row.StatusCode != http.StatusOK {
			t.Fatalf("GitHub recorded redelivery %d of %s as %d, want 200", row.ID, row.GUID, row.StatusCode)
		}
	}

	// The next sweep finds GitHub's OK attempts and closes every delivery.
	if _, err := sweeper.Sweep(context.Background(), redeliver.Options{}); err != nil {
		t.Fatalf("second sweep: %v", err)
	}
	if !strings.Contains(logs.String(), `msg="webhook delivery recovered" guid=delivery-refused`) || !strings.Contains(logs.String(), "requests=1") {
		t.Fatalf("no recovery line for the delivery refused 400:\n%s", logs.String())
	}
}

// redeliverySecret is the GitHub App's webhook secret the listener checks each delivery against.
const redeliverySecret = "redelivery-secret"

// opened is a sweeper's Open that answers state, a bucket the test opened itself.
func opened[KV any](state KV) func(context.Context) (KV, error) {
	return func(context.Context) (KV, error) { return state, nil }
}

// refusingRecorder is a webhooktest.CIRecorder that fails the test on any record: the fixture is
// a review, no pull_request or CI event, so a call means it is not the event it claims to be.
type refusingRecorder struct{ t *testing.T }

func (r refusingRecorder) refuse(kind string) error {
	r.t.Helper()
	r.t.Errorf("unexpected CI record (%s): the fixture is not the event it claims to be", kind)
	return nil
}

func (r refusingRecorder) Record(context.Context, contracts.CIObservation) error {
	return r.refuse("check")
}

func (r refusingRecorder) RecordSuite(context.Context, contracts.CIObservation) error {
	return r.refuse("suite")
}

func (r refusingRecorder) RecordHeld(context.Context, contracts.CIObservation) ([]contracts.CIHead, error) {
	return nil, r.refuse("held")
}

func hmacHex(secret, message string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(message))
	return hex.EncodeToString(mac.Sum(nil))
}

// streamDedupeKeys returns the dedupe key of every message the notification stream holds on
// subject, in stream order.
func streamDedupeKeys(t *testing.T, client *bus.Client, subject string) []string {
	t.Helper()
	info, err := client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		t.Fatalf("stream info for %s: %v", subject, err)
	}
	held := int(info.State.Subjects[subject])
	keys := make([]string, 0, held)
	if held == 0 {
		return keys
	}
	sub, err := client.JS().SubscribeSync(subject, natsgo.BindStream(bus.Stream), natsgo.OrderedConsumer(), natsgo.DeliverAll())
	if err != nil {
		t.Fatalf("read %s: %v", subject, err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	ctx := testwait.Context(t)
	for range held {
		msg, err := sub.NextMsgWithContext(ctx)
		if err != nil {
			t.Fatalf("read message %d of %d on %s: %v", len(keys)+1, held, subject, err)
		}
		var item contracts.Envelope
		if err := json.Unmarshal(msg.Data, &item); err != nil {
			t.Fatalf("decode message on %s: %v", subject, err)
		}
		keys = append(keys, item.DedupeKey)
	}
	return keys
}
