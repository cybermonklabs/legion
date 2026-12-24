package webhook

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/verify"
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
func SlackHandler(secret string, publisher Publisher, bodies *bodybudget.BodyBudget, opts ...HandlerOption) http.HandlerFunc {
	waits := webhookWaits(opts)
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusOK)
			return
		}
		ctx, cancel := waits.slackAnswerClock.WithTimeout(r.Context(), waits.slackAnswer)
		defer cancel()
		body, release, err := bodies.ReadBody(ctx, w, r, r.Body, slackMaxBody, waits.slackRoom)
		defer release()
		if err != nil {
			return
		}
		if !verify.Slack(secret, body, r.Header.Get("X-Slack-Request-Timestamp"), r.Header.Get("X-Slack-Signature"), waits.slackClock.Now()) {
			http.Error(w, "invalid signature", http.StatusUnauthorized)
			return
		}
		var payload map[string]any
		if err := json.Unmarshal(body, &payload); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		if typeName(payload["type"]) == "url_verification" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"challenge": payload["challenge"]})
			return
		}
		if typeName(payload["type"]) == "event_callback" && stringValue(payload["event_id"]) != "" {
			inner, _ := payload["event"].(map[string]any)
			items := contracts.SlackEnvelopes(contracts.SlackEnvelopeInput{Body: payload, EventID: id.New(), TraceID: id.New()})
			for _, item := range items {
				if err := item.Validate(); err != nil {
					continue
				}
				if err := publisher.PublishEachWithin(ctx, item, nil); err != nil {
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
					deliveryFailed(w, "slack publish", err, failedOn{stringValue(payload["event_id"]), typeName(inner["type"]), item.Topic})
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
					deliveryFailed(w, "slack publish", err)
=======
					deliveryFailed(w, "slack publish", err, waits.storeFull)
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
					return
				}
			}
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}
}
