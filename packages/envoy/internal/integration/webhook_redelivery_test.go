package integration

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bodybudget"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cistore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/webhook"
	natsgo "github.com/nats-io/nats.go"
)

const redeliverySecret = "redelivery-secret"

func TestWebhookRedelivery_AGitHubRedeliveryLandsOnceAndAnotherDeliveryLands(t *testing.T) {
	t.Parallel()
	env := setupTestEnv(t)
	handler := webhook.GitHubHandler(redeliverySecret, "@legion", "", env.client, refusingRecorder{t}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	body := `{
		"action": "submitted",
		"repository": {"name": "widgets", "owner": {"login": "acme"}, "full_name": "acme/widgets"},
		"pull_request": {"number": 7, "head": {"sha": "abcdef1234567890abcdef1234567890abcdef12"}},
		"review": {"state": "approved", "body": "ship it", "commit_id": "abcdef1234567890abcdef1234567890abcdef12", "user": {"login": "reviewer"}},
		"sender": {"login": "reviewer", "type": "User"}
	}`

	postGitHub(t, handler, "pull_request_review", "delivery-a", body)
	postGitHub(t, handler, "pull_request_review", "delivery-a", body)
	postGitHub(t, handler, "pull_request_review", "delivery-b", body)

	got := streamDedupeKeys(t, env, "notifications.github.acme.widgets.pr.7.review")
	if want := []string{"github.delivery-a", "github.delivery-b"}; !slices.Equal(got, want) {
		t.Fatalf("stream holds %v on the review topic, want %v", got, want)
	}
}

func TestWebhookRedelivery_AGitHubFanOutLandsOncePerTopic(t *testing.T) {
	t.Parallel()
	env := setupTestEnv(t)
	handler := webhook.GitHubHandler(redeliverySecret, "@legion", "", env.client, refusingRecorder{t}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	body := `{
		"action": "created",
		"repository": {"name": "widgets", "owner": {"login": "acme"}, "full_name": "acme/widgets"},
		"issue": {"number": 7, "title": "Widget", "pull_request": {"url": "https://api.github.com/repos/acme/widgets/pulls/7"}},
		"comment": {"body": "@legion please look", "user": {"login": "author"}},
		"sender": {"login": "author", "type": "User"}
	}`

	postGitHub(t, handler, "issue_comment", "delivery-c", body)
	postGitHub(t, handler, "issue_comment", "delivery-c", body)

	for _, topic := range []string{
		"notifications.github.acme.widgets.pr.7.mention",
		"notifications.github.acme.widgets.mention",
		"notifications.github.acme.widgets.pr.7.comment",
	} {
		if got, want := streamDedupeKeys(t, env, topic), []string{"github.delivery-c"}; !slices.Equal(got, want) {
			t.Errorf("stream holds %v on %s, want %v", got, topic, want)
		}
	}
}

func TestWebhookRedelivery_ASlackRetryLandsOnceAndAnotherEventLands(t *testing.T) {
	t.Parallel()
	env := setupTestEnv(t)
	handler := webhook.SlackHandler(redeliverySecret, env.client, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	event := func(eventID string) string {
		return fmt.Sprintf(`{"type":"event_callback","team_id":"T1","event_id":%q,"event":{"type":"message","channel":"C1","user":"U1","text":"hello","ts":"1700000000.000100"}}`, eventID)
	}

	postSlack(t, handler, event("Ev1"))
	postSlack(t, handler, event("Ev1"))
	postSlack(t, handler, event("Ev2"))

	got := streamDedupeKeys(t, env, "notifications.slack.T1.C1.message")
	if want := []string{"slack.Ev1", "slack.Ev2"}; !slices.Equal(got, want) {
		t.Fatalf("stream holds %v on the channel topic, want %v", got, want)
	}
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

func postGitHub(t *testing.T, handler http.Handler, event, delivery, body string) {
	t.Helper()
	postGitHubExpecting(t, handler, event, delivery, body, http.StatusOK)
}

func postGitHubExpecting(t *testing.T, handler http.Handler, event, delivery, body string, want int) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/webhook/github", strings.NewReader(body))
	req.Header.Set("X-GitHub-Delivery", delivery)
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-Hub-Signature-256", "sha256="+hmacHex(redeliverySecret, body))
	serve(t, handler, req, want)
}

func postSlack(t *testing.T, handler http.Handler, body string) {
	t.Helper()
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	req := httptest.NewRequest(http.MethodPost, "/webhook/slack", strings.NewReader(body))
	req.Header.Set("X-Slack-Request-Timestamp", timestamp)
	req.Header.Set("X-Slack-Signature", "v0="+hmacHex(redeliverySecret, "v0:"+timestamp+":"+body))
	serveOK(t, handler, req)
}

func serveOK(t *testing.T, handler http.Handler, req *http.Request) {
	t.Helper()
	serve(t, handler, req, http.StatusOK)
}

func serve(t *testing.T, handler http.Handler, req *http.Request, want int) {
	t.Helper()
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != want {
		t.Fatalf("%s answered %d %q, want %d", req.URL.Path, rec.Code, rec.Body.String(), want)
	}
}

func hmacHex(secret, message string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(message))
	return hex.EncodeToString(mac.Sum(nil))
}

func streamEnvelopes(t *testing.T, env *testEnv, subject string) []contracts.Envelope {
	t.Helper()
	info, err := env.client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		t.Fatalf("stream info for %s: %v", subject, err)
	}
	held := int(info.State.Subjects[subject])
	items := make([]contracts.Envelope, 0, held)
	if held == 0 {
		return items
	}
	sub, err := env.client.JS().SubscribeSync(subject, natsgo.BindStream(bus.Stream), natsgo.OrderedConsumer(), natsgo.DeliverAll())
	if err != nil {
		t.Fatalf("read %s: %v", subject, err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	ctx := testwait.Context(t)
	for range held {
		msg, err := sub.NextMsgWithContext(ctx)
		if err != nil {
			t.Fatalf("read message %d of %d on %s: %v", len(items)+1, held, subject, err)
		}
		var item contracts.Envelope
		if err := json.Unmarshal(msg.Data, &item); err != nil {
			t.Fatalf("decode message on %s: %v", subject, err)
		}
		items = append(items, item)
	}
	return items
}

func streamDedupeKeys(t *testing.T, env *testEnv, subject string) []string {
	t.Helper()
	items := streamEnvelopes(t, env, subject)
	keys := make([]string, 0, len(items))
	for _, item := range items {
		keys = append(keys, item.DedupeKey)
	}
	return keys
}

func TestWebhookRedelivery_AFanOutThatFailedPartWayIsCompletedByTheRedelivery(t *testing.T) {
	t.Parallel()
	env := setupTestEnv(t)
	body := `{
		"action": "created",
		"repository": {"name": "widgets", "owner": {"login": "acme"}, "full_name": "acme/widgets"},
		"issue": {"number": 9, "title": "Widget", "pull_request": {"url": "https://api.github.com/repos/acme/widgets/pulls/9"}},
		"comment": {"body": "@legion please look", "user": {"login": "author"}},
		"sender": {"login": "author", "type": "User"}
	}`
	topics := []string{
		"notifications.github.acme.widgets.pr.9.mention",
		"notifications.github.acme.widgets.mention",
		"notifications.github.acme.widgets.pr.9.comment",
	}

	failing := &failAfter{inner: env.client, after: 1}
	partial := webhook.GitHubHandler(redeliverySecret, "@legion", "", failing, refusingRecorder{t}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	postGitHubExpecting(t, partial, "issue_comment", "delivery-partial", body, http.StatusServiceUnavailable)
	if failing.published != 1 {
		t.Fatalf("the first attempt published %d envelopes, want the one before the failure", failing.published)
	}
	if got, want := streamDedupeKeys(t, env, topics[0]), []string{"github.delivery-partial"}; !slices.Equal(got, want) {
		t.Fatalf("stream holds %v on %s after the partial attempt, want %v", got, topics[0], want)
	}
	for _, topic := range topics[1:] {
		if got := streamDedupeKeys(t, env, topic); len(got) != 0 {
			t.Fatalf("stream holds %v on %s after the partial attempt, want nothing", got, topic)
		}
	}

	whole := webhook.GitHubHandler(redeliverySecret, "@legion", "", env.client, refusingRecorder{t}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	postGitHub(t, whole, "issue_comment", "delivery-partial", body)

	for _, topic := range topics {
		if got, want := streamDedupeKeys(t, env, topic), []string{"github.delivery-partial"}; !slices.Equal(got, want) {
			t.Errorf("stream holds %v on %s after the redelivery, want %v", got, topic, want)
		}
	}
}

type failAfter struct {
	inner     webhook.Publisher
	after     int
	published int
}

func (p *failAfter) PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) error {
	if p.published >= p.after {
		return fmt.Errorf("publish refused after %d envelopes", p.after)
	}
	if err := p.inner.PublishEachWithin(ctx, item, published); err != nil {
		return err
	}
	p.published++
	return nil
}

func (p *failAfter) MaxPayload(ctx context.Context) (int64, bool) {
	return p.inner.MaxPayload(ctx)
}
