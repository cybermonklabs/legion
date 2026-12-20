package receiver_test

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/receiver"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/webhookseries"
)

// webhookBodyBytes is the count and the sum of envoy_webhook_body_bytes of route in registry.
func webhookBodyBytes(registry *metrics.Registry, route string) (count, sum string) {
	for line := range strings.Lines(string(registry.Text(webhookseries.BodyBytesMetric))) {
		series, value, _ := strings.Cut(strings.TrimSpace(line), " ")
		switch series {
		case webhookseries.BodyBytesMetric + `_count{route="` + route + `"}`:
			count = value
		case webhookseries.BodyBytesMetric + `_sum{route="` + route + `"}`:
			sum = value
		}
	}
	return count, sum
}

// signedDelivery is the signed request of body on route: a GitHub delivery of event from the
// first example App with hook as its X-GitHub-Hook-ID where it is set, or a Slack request.
func signedDelivery(t *testing.T, route delivery.Route, event, hook, body string) *http.Request {
	t.Helper()
	if route == delivery.Slack {
		return intaketest.SlackRequest(t, "/webhook/slack", []byte(body), time.Now())
	}
	var headers map[string]string
	if hook != "" {
		headers = map[string]string{"X-GitHub-Hook-ID": hook}
	}
	return intaketest.GitHubRequest(t, "/webhook/github", event, "d-"+strconv.Itoa(len(body)), []byte(body), headers)
}

// Each delivery whose signature verifies counts once in envoy_webhook_deliveries_total with the
// listener's labels: a GitHub delivery by X-GitHub-Event and X-GitHub-Hook-ID within their forms
// and the action of its body through the action list, a Slack one by its kind with the action and
// the hook none; and with the result of its answer: stored or duplicate for its 2xx, ignored for a
// Slack url_verification it answers with its challenge, and refused for every other answer. Its
// body's size is observed in envoy_webhook_body_bytes of its route.
func TestEachVerifiedDeliveryCountsWithTheListenersLabelsAndItsAnswersResult(t *testing.T) {
	t.Parallel()
	never := func(ctx context.Context, _ *nats.Msg) (bool, error) {
		<-ctx.Done()
		return false, ctx.Err()
	}
	hookA := intaketest.FirstAppHookID
	for _, row := range []struct {
		name              string
		route             delivery.Route
		event, hook, body string
		publish           func(context.Context, *nats.Msg) (bool, error)
		status            int
		labels            [4]string // event, action, hook, result
	}{
		{"stored", delivery.GitHub, "issues", "", `{"action":"opened","issue":{"number":1}}`, nil,
			200, [4]string{"issues", "opened", hookA, "stored"}},
		{"duplicate", delivery.GitHub, "issues", "", `{"action":"closed"}`, func(context.Context, *nats.Msg) (bool, error) { return true, nil },
			200, [4]string{"issues", "closed", hookA, "duplicate"}},
		{"no action", delivery.GitHub, "push", "530187644", `{"ref":"refs/heads/main"}`, nil,
			200, [4]string{"push", "none", "530187644", "stored"}},
		{"an action outside the event's list", delivery.GitHub, "issues", "", `{"action":"frobbed"}`, nil,
			200, [4]string{"issues", "other", hookA, "stored"}},
		{"an event outside its form", delivery.GitHub, "Pull-Request", "", `{"action":"opened"}`, nil,
			200, [4]string{"other", "other", hookA, "stored"}},
		{"a hook outside its form", delivery.GitHub, "issues", "integration:1", `{"action":"opened"}`, nil,
			200, [4]string{"issues", "opened", "other", "stored"}},
		{"a body that is no JSON", delivery.GitHub, "issues", "", `action=opened`, nil,
			200, [4]string{"issues", "none", hookA, "stored"}},
		{"a body stored as an object", delivery.GitHub, "issues", "", `{"action":"labeled","pad":"` + strings.Repeat("x", delivery.InlineLimit) + `"}`, nil,
			200, [4]string{"issues", "labeled", hookA, "stored"}},
		{"a full store", delivery.GitHub, "issues", "", `{"action":"opened"}`, func(context.Context, *nats.Msg) (bool, error) { return false, receiver.ErrStoreFull },
			503, [4]string{"issues", "opened", hookA, "refused"}},
		{"a store that does not answer", delivery.GitHub, "issues", "", `{"action":"reopened"}`, never,
			503, [4]string{"issues", "reopened", hookA, "refused"}},
		{"a Slack mention", delivery.Slack, "", "", `{"type":"event_callback","event_id":"Ev1","event":{"type":"app_mention"}}`, nil,
			200, [4]string{"mention", "none", "none", "stored"}},
		{"a Slack message", delivery.Slack, "", "", `{"type":"event_callback","event_id":"Ev2","event":{"type":"message"}}`, nil,
			200, [4]string{"message", "none", "none", "stored"}},
		{"a Slack url_verification", delivery.Slack, "", "", `{"type":"url_verification","challenge":"c"}`, nil,
			200, [4]string{"message", "none", "none", "ignored"}},
		{"a Slack body that is no JSON", delivery.Slack, "", "", `{"type":`, nil,
			400, [4]string{"message", "none", "none", "refused"}},
		{"a Slack body that is null", delivery.Slack, "", "", `null`, nil,
			400, [4]string{"message", "none", "none", "refused"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRouteRig(t, func(config *receiver.Config) { config.GitHubBound = 500 * time.Millisecond })
			rig.store.publish = row.publish
			if answer := rig.serve(signedDelivery(t, row.route, row.event, row.hook, row.body)); answer.Code != row.status {
				t.Fatalf("the delivery answered %d %s; want %d", answer.Code, answer.Body.String(), row.status)
			}
			labels := map[string]string{"route": string(row.route), "event": row.labels[0], "action": row.labels[1], "hook": row.labels[2], "result": row.labels[3]}
			testwait.Until(t, "the delivery's count", func() (int64, bool) {
				n := intaketest.Count(rig.registry, webhookseries.DeliveriesMetric, labels)
				return n, n == 1
			})
			if total := intaketest.Count(rig.registry, webhookseries.DeliveriesMetric, nil); total != 1 {
				t.Errorf("the deliveries series counts %d deliveries; want the one of %v:\n%s", total, labels, rig.registry.Text(webhookseries.DeliveriesMetric))
			}
			if count, sum := webhookBodyBytes(rig.registry, string(row.route)); count != "1" || sum != strconv.Itoa(len(row.body)) {
				t.Errorf("envoy_webhook_body_bytes of %s counts %q with the sum %q; want 1 of %d bytes", row.route, count, sum, len(row.body))
			}
		})
	}
}

// A delivery whose signature does not verify counts in none of the webhook series: neither its
// event, its hook nor its body's size, on either route.
func TestADeliveryWhoseSignatureFailsCountsInNoWebhookSeries(t *testing.T) {
	t.Parallel()
	for route, sign := range badlySigned {
		t.Run(string(route), func(t *testing.T) {
			t.Parallel()
			rig := newRouteRig(t, nil)
			if answer := rig.serve(sign(t, "/webhook/"+string(route), []byte(`{"action":"opened"}`), false)); answer.Code != http.StatusUnauthorized {
				t.Fatalf("the badly signed delivery answered %d; want 401", answer.Code)
			}
			body := `{"action":"opened"}`
			if route == delivery.Slack {
				body = `{"type":"event_callback","event_id":"Ev3","event":{"type":"message"}}`
			}
			if answer := rig.serve(signedDelivery(t, route, "issues", "", body)); answer.Code != http.StatusOK {
				t.Fatalf("the signed delivery after it answered %d; want 200", answer.Code)
			}
			testwait.Until(t, "the signed delivery's count", func() (int64, bool) {
				n := intaketest.Count(rig.registry, webhookseries.DeliveriesMetric, map[string]string{"result": "stored"})
				return n, n == 1
			})
			if total := intaketest.Count(rig.registry, webhookseries.DeliveriesMetric, nil); total != 1 {
				t.Errorf("the deliveries series counts %d deliveries; want the signed one alone:\n%s", total, rig.registry.Text(webhookseries.DeliveriesMetric))
			}
			if count, _ := webhookBodyBytes(rig.registry, string(route)); count != "1" {
				t.Errorf("envoy_webhook_body_bytes of %s counts %q; want the signed delivery's 1", route, count)
			}
		})
	}
}
