package webhook

import (
	"encoding/json"
	"log"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/verify"
	"github.com/sjawhar/envoy/internal/webhookseries"
)

func typeName(value any) string {
	text, _ := value.(string)
	return text
}

func stringValue(value any) string {
	text, _ := value.(string)
	return text
}

// SlackAnswerBudget bounds a Slack event's publishes by default, from the handler's start.
// Slack retries an event it has no answer to within 3 s. This budget leaves half a second to
// return a 503 when the bus does not answer, rather than waiting for the bus's own 5 s bound.
const SlackAnswerBudget = 2500 * time.Millisecond

// slackMaxBody is the largest Slack event body the handler reads: 1 MiB. Slack documents no cap on
// the size of an event. It cuts a message's text at 40,000 characters
// (docs.slack.dev/reference/methods/chat.postMessage, "Truncating content"). A message event
// carries that text and its blocks, which repeat it. At six bytes a character, the length of a
// \uXXXX escape, the two come to 480,000 bytes, under half the limit.
const slackMaxBody = 1 << 20

// SlackRoomWait is the default wait for room in the listener's body budget (bodybudget.BodyBudget).
// After it, the handler answers 503, which Slack retries. It leaves 1.5 s of SlackAnswerBudget
// for the publish.
const SlackRoomWait = time.Second

// SlackHandler returns the HTTP handler for Slack webhook events, which reads its bodies against
// bodies, the listener's one body budget. It checks every event's signature with secret before it
// parses a byte of the body, the url_verification handshake included: Slack signs that request as
// it signs every other, and its documentation says to verify it before answering the challenge
// (https://docs.slack.dev/reference/events/url_verification). So an event that does not check is
// a 401, whatever its body holds, and a handler built with an empty secret refuses every event
// (verify.Slack).
//
// The handler counts in the series its options give it (WithSeries), as GitHubHandler does: each
// event whose signature verifies once, by its kind (contracts.SlackKind), with the action and the
// hook none, and each event whose signature does not check as refused.
func SlackHandler(secret string, publisher Publisher, bodies *bodybudget.BodyBudget, opts ...HandlerOption) http.HandlerFunc {
	options := webhookOptions(opts)
	series := options.series
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusOK)
			return
		}
		ctx, cancel := options.slackAnswerClock.WithTimeout(r.Context(), options.slackAnswer)
		defer cancel()
		body, release, err := bodies.ReadBody(ctx, w, r, r.Body, slackMaxBody, options.slackRoom)
		defer release()
		if err != nil {
			return
		}
		if !verify.Slack(secret, body, r.Header.Get("X-Slack-Request-Timestamp"), r.Header.Get("X-Slack-Signature"), options.slackClock.Now()) {
			series.refusal(webhookseries.RouteSlack, reasonInvalidSignature)
			http.Error(w, "invalid signature", http.StatusUnauthorized)
			return
		}
		// An event whose signature verified counts once, as the handler returns, under its kind,
		// read from the body by the function the normalizer reads it with: message for a body that
		// is no JSON.
		result := ""
		var payload map[string]any
		defer func() {
			series.delivery(webhookseries.RouteSlack, contracts.SlackKind(payload), webhookseries.None, webhookseries.None, result, len(body))
		}()
		if err := json.Unmarshal(body, &payload); err != nil {
			result = resultRefused
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		result = resultIgnored
		if typeName(payload["type"]) == "url_verification" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"challenge": payload["challenge"]})
			return
		}
		if typeName(payload["type"]) == "event_callback" && stringValue(payload["event_id"]) != "" {
			items := contracts.SlackEnvelopes(contracts.SlackEnvelopeInput{Body: payload, EventID: id.New(), TraceID: id.New()})
			if len(items) > 0 {
				publication := options.publishes.Begin(bus.ProducerWebhook)
				defer func() {
					if result != resultIgnored {
						publication.Finish()
					}
				}()
				ctx = bus.WithPublishObserver(ctx, publication.Observer())
			}
			for _, item := range items {
				if err := item.Validate(); err != nil {
					continue
				}
				if err := publisher.PublishEachWithin(ctx, item, func(topic string, duplicate, resent bool) {
					log.Printf("slack published event_id=%q topic=%s key=%q result=%s resent=%t",
						stringValue(payload["event_id"]), topic, item.DedupeKey, publishResult(duplicate, resent), resent)
				}); err != nil {
					result = failedResult(err)
					deliveryFailed(w, "slack publish", err)
					return
				}
				result = resultPublished
			}
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}
}
