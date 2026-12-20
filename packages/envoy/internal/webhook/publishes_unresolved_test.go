package webhook

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// requireWebhookUnresolved requires that logs holds exactly one unresolved WARN of the webhook
// producer, whatever its subject, and that it names subject, msgID and the cause no_readback, so a
// spurious WARN on another subject fails the step too.
func requireWebhookUnresolved(t *testing.T, logs *logtest.Recorder, subject, msgID string) {
	t.Helper()
	var warned []string
	for _, record := range logs.Records() {
		if record.Message != "envoy logical publish ownership unresolved" {
			continue
		}
		fields := make(map[string]string)
		record.Attrs(func(attr slog.Attr) bool { fields[attr.Key] = attr.Value.String(); return true })
		if fields["producer"] != bus.ProducerWebhook {
			continue
		}
		warned = append(warned, fmt.Sprintf("%s subject=%s message_id=%s cause=%s", record.Level, fields["subject"], fields["message_id"], fields["cause"]))
	}
	want := fmt.Sprintf("%s subject=%s message_id=%s cause=no_readback", slog.LevelWarn, subject, msgID)
	if len(warned) != 1 || warned[0] != want {
		t.Fatalf("webhook unresolved WARNs are %q, want exactly one: %q", warned, want)
	}
}

type unresolvedWebhook struct {
	name, subject, msgID string
	handler              func(*bus.Client, *bus.Publishes) http.Handler
	request              func() *http.Request
}

func unresolvedWebhookRoutes(t *testing.T) []unresolvedWebhook {
	t.Helper()
	githubBody := withInstallation(t, githubFixture(t, "push"), 1001)
	const githubSubject = "notifications.github.example-org.example-repo.push.branch.main"
	const slackSubject = "notifications.slack.T01234567.C01234567.mention"
	return []unresolvedWebhook{
		{name: "github", subject: githubSubject, msgID: bus.ForwardMsgID("github.logical-lost-ack", githubSubject),
			handler: func(client *bus.Client, counts *bus.Publishes) http.Handler {
				return GitHubHandler("s", "@legion", "", client, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithPublishes(counts))
			},
			request: func() *http.Request {
				r := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(githubBody))
				r.Header.Set("X-GitHub-Delivery", "logical-lost-ack")
				r.Header.Set("X-GitHub-Event", "push")
				r.Header.Set("X-Hub-Signature-256", githubSign("s", githubBody))
				return r
			}},
		{name: "slack", subject: slackSubject, msgID: bus.ForwardMsgID("slack.ev-9", slackSubject),
			handler: func(client *bus.Client, counts *bus.Publishes) http.Handler {
				return SlackHandler("s", client, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithPublishes(counts), WithSlackAnswerBudget(time.Hour))
			},
			request: func() *http.Request {
				body := []byte(slackMention)
				timestamp := strconv.FormatInt(time.Now().Unix(), 10)
				r := httptest.NewRequest(http.MethodPost, "/webhook/slack", bytes.NewReader(body))
				r.Header.Set("X-Slack-Request-Timestamp", timestamp)
				r.Header.Set("X-Slack-Signature", slackSign("s", timestamp, body))
				return r
			}},
	}
}

func TestWebhookNativeDuplicateLeavesLostAcknowledgementUnresolved(t *testing.T) {
	// Not parallel: captures the default logger.
	for _, route := range unresolvedWebhookRoutes(t) {
		for _, seeded := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/seeded=%t", route.name, seeded), func(t *testing.T) {
				var logs logtest.Recorder
				logtest.SetDefault(t, &logs)
				uri := testnats.URL(t)
				relay := testnats.StartReplyHoldRelay(t, uri, route.subject)
				client, err := connectOwningStream(t, []string{relay.URL()}, bus.WithReplicas(1))
				if err != nil {
					t.Fatal(err)
				}
				direct, err := connectOwningStream(t, []string{uri}, bus.WithReplicas(1))
				if err != nil {
					t.Fatal(err)
				}
				met := metrics.New()
				handler := route.handler(client, bus.NewPublishes(met))
				start := func() <-chan int {
					answer := make(chan int, 1)
					go func() {
						rr := httptest.NewRecorder()
						handler.ServeHTTP(rr, route.request())
						answer <- rr.Code
					}()
					return answer
				}
				waitHeld := func() {
					t.Helper()
					testwait.Until(t, "the native webhook acknowledgement held at the relay", func() (bool, bool) { held := relay.Held(); return held, held })
				}
				baseline := 0
				if seeded {
					answer := start()
					waitHeld()
					if err := relay.Release(); err != nil {
						t.Fatal(err)
					}
					if code := testwait.Receive(t, "the earlier counted handling", answer); code != http.StatusOK {
						t.Fatalf("seed answered %d", code)
					}
					baseline = 1
					requirePublishCounts(t, met, 1, 1, 0)
				}
				reads, err := direct.Connection().SubscribeSync("$JS.API.STREAM.MSG.GET." + bus.Stream)
				if err != nil {
					t.Fatal(err)
				}
				defer reads.Unsubscribe()
				if err := direct.Connection().Flush(); err != nil {
					t.Fatal(err)
				}
				answer := start()
				waitHeld()
				relay.Drop()
				if err := client.Connection().ForceReconnect(); err != nil {
					t.Fatal(err)
				}
				waitHeld()
				if err := relay.Release(); err != nil {
					t.Fatal(err)
				}
				if code := testwait.Receive(t, "the native Duplicate handling", answer); code != http.StatusOK {
					t.Fatalf("delivery answered %d", code)
				}
				requirePublishCounts(t, met, baseline+1, baseline, 1)
				requireWebhookUnresolved(t, &logs, route.subject, route.msgID)
				if err := direct.Connection().Flush(); err != nil {
					t.Fatal(err)
				}
				if pending, _, err := reads.Pending(); err != nil || pending != 0 {
					t.Fatalf("webhook readback requests = %d (%v), want 0", pending, err)
				}
				stored, err := direct.NextStoredMessage(testwait.Context(t), route.subject, 1)
				if err != nil || stored.MsgID != route.msgID {
					t.Fatalf("native stored message id = %q (%v), want %q", stored.MsgID, err, route.msgID)
				}
			})
		}
	}
}

func TestWebhookUnansweredAtFinishWarnsWithoutInferringStorage(t *testing.T) {
	// Not parallel: captures the default logger.
	for _, route := range unresolvedWebhookRoutes(t) {
		t.Run(route.name, func(t *testing.T) {
			var logs logtest.Recorder
			logtest.SetDefault(t, &logs)
			relay := testnats.StartReplyHoldRelay(t, testnats.URL(t), route.subject)
			client, err := connectOwningStream(t, []string{relay.URL()}, bus.WithReplicas(1))
			if err != nil {
				t.Fatal(err)
			}
			met := metrics.New()
			handler := route.handler(client, bus.NewPublishes(met))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan struct{})
			go func() {
				defer close(done)
				handler.ServeHTTP(httptest.NewRecorder(), route.request().WithContext(ctx))
			}()
			testwait.Until(t, "the reply held until handling ends", func() (bool, bool) { held := relay.Held(); return held, held })
			relay.Drop()
			cancel()
			testwait.Receive(t, "the unanswered webhook handling", done)
			requirePublishCounts(t, met, 1, 0, 0)
			requireWebhookUnresolved(t, &logs, route.subject, route.msgID)
		})
	}
}
