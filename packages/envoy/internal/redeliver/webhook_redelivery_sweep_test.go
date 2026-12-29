package redeliver_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/redeliver"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/webhooktest"
)

func TestWebhookRedelivery_TheSweepRecoversFailedDeliveriesThroughTheListener(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	publisher, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("failed to connect bus: %v", err)
	}
	t.Cleanup(publisher.Close)
	handler := webhooktest.GitHubHandler(redeliverySecret, "@legion", "", publisher, refusingRecorder{t})
	var started atomic.Bool
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !started.Load() {
			http.Error(w, `{"error":"service starting"}`, http.StatusServiceUnavailable)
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

	// GitHub's connection ends after half the body: the listener's read of it is cut short, which
	// it answers as a failure GitHub lists and the sweep asks for again, and the redelivery, read
	// whole, is accepted. A listener that answered it 400 would have the sweep close it as refused.
	cutShort := githubtest.Attempt{GUID: "delivery-cut-short", Event: "pull_request_review", Payload: review}
	code := sendCutShort(t, listener.URL, cutShort)
	if code < http.StatusBadRequest || code > 499 {
		t.Fatalf("delivery whose body the listener read cut short answered %d, want a 4xx GitHub lists as failed", code)
	}
	rejected := github.Record(cutShort, "submitted", 7, code, time.Now().Add(-time.Minute))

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
	if _, err := sweeper.Sweep(context.Background()); err != nil {
		t.Fatalf("sweep: %v", err)
	}

	if got, want := slices.Sorted(slices.Values(github.Requests())), slices.Sorted(slices.Values([]int64{refused.ID, late.ID, rejected.ID})); !slices.Equal(got, want) {
		t.Fatalf("redelivery requests %v, want every failed delivery %v", got, want)
	}
	got := slices.Sorted(slices.Values(streamDedupeKeys(t, publisher, "notifications.github.acme.widgets.pr.7.review")))
	if want := []string{"github.delivery-cut-short", "github.delivery-too-late", "github.delivery-while-starting"}; !slices.Equal(got, want) {
		t.Fatalf("stream holds %v on the review topic, want %v", got, want)
	}
	for _, row := range github.Log() {
		if row.Redelivery && row.StatusCode != http.StatusOK {
			t.Fatalf("GitHub recorded redelivery %d of %s as %d, want 200", row.ID, row.GUID, row.StatusCode)
		}
	}

	if _, err := sweeper.Sweep(context.Background()); err != nil {
		t.Fatalf("second sweep: %v", err)
	}
	if !strings.Contains(logs.String(), `msg="webhook delivery recovered" guid=delivery-cut-short`) || !strings.Contains(logs.String(), "requests=1") {
		t.Fatalf("no recovery line for the delivery whose body the listener read cut short, answered %d:\n%s", code, logs.String())
	}
}

// sendCutShort sends attempt to the listener at base as GitHub's webhook does, with a
// Content-Length of the whole payload, then closes its side of the connection after half the
// payload, and answers the status the listener sends back.
func sendCutShort(t *testing.T, base string, attempt githubtest.Attempt) int {
	t.Helper()
	target, err := url.Parse(base)
	if err != nil {
		t.Fatalf("parse the listener's address: %v", err)
	}
	conn, err := net.Dial("tcp", target.Host)
	if err != nil {
		t.Fatalf("dial the listener: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	var request bytes.Buffer
	request.WriteString("POST /webhook/github HTTP/1.1\r\nHost: " + target.Host + "\r\n")
	request.WriteString("Content-Type: application/json\r\nContent-Length: " + strconv.Itoa(len(attempt.Payload)) + "\r\n")
	request.WriteString("X-GitHub-Delivery: " + attempt.GUID + "\r\nX-GitHub-Event: " + attempt.Event + "\r\n")
	request.WriteString("X-Hub-Signature-256: sha256=" + hmacHex(redeliverySecret, string(attempt.Payload)) + "\r\n\r\n")
	request.Write(attempt.Payload[:len(attempt.Payload)/2])
	if _, err := conn.Write(request.Bytes()); err != nil {
		t.Fatalf("send half the delivery: %v", err)
	}
	if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatalf("close the sending side: %v", err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatalf("set the read deadline: %v", err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("read the listener's answer to the delivery cut short: %v", err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

const redeliverySecret = "redelivery-secret"

func opened[KV any](state KV) func(context.Context) (KV, error) {
	return func(context.Context) (KV, error) { return state, nil }
}

type refusingRecorder struct{ t *testing.T }

func (r refusingRecorder) refuse(kind string) error {
	r.t.Helper()
	r.t.Errorf("unexpected CI record (%s): the fixture is not the event it claims to be", kind)
	return nil
}

func (r refusingRecorder) Record(context.Context, contracts.CIObservation) (cistore.Decision, error) {
	return cistore.DecisionNew, r.refuse("check")
}

func (r refusingRecorder) RecordSuite(context.Context, contracts.CIObservation) (cistore.Decision, error) {
	return cistore.DecisionNew, r.refuse("suite")
}

func (r refusingRecorder) RecordSuiteEvent(context.Context, contracts.SuiteEventObservation) (cistore.Decision, error) {
	return "", r.refuse("suite event")
}

func (r refusingRecorder) RecordSuiteEventHeld(context.Context, contracts.SuiteEventObservation) ([]cistore.HeldRecord, error) {
	return nil, r.refuse("suite event")
}

func (r refusingRecorder) RecordHeld(context.Context, contracts.CIObservation) ([]cistore.HeldRecord, error) {
	return nil, r.refuse("held")
}

func (r refusingRecorder) RecordStatusHeld(context.Context, contracts.StatusObservation) ([]cistore.HeldRecord, error) {
	return nil, r.refuse("status")
}

func hmacHex(secret, message string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(message))
	return hex.EncodeToString(mac.Sum(nil))
}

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
