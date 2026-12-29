package webhook

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/eventline"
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

const SlackAnswerBudget = 2500 * time.Millisecond

const slackMaxBody = 1 << 20

const SlackRoomWait = time.Second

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
		line := &webhookLine{ResponseWriter: w, route: eventline.RouteSlack, bodyBytes: len(body)}
		w = line
		defer line.write()
		var payload map[string]any
		err = json.Unmarshal(body, &payload)
		inner, _ := payload["event"].(map[string]any)
		line.event = eventline.SlackKind(stringValue(inner["type"]))
		if err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		if typeName(payload["type"]) == "url_verification" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"challenge": payload["challenge"]})
			return
		}
		if typeName(payload["type"]) == "event_callback" && waits.slackEventGate != nil {
			if err := waits.slackEventGate(); err != nil {
				w.Header().Set("Retry-After", "1")
				http.Error(w, "service unavailable", http.StatusServiceUnavailable)
				return
			}
		}
		if typeName(payload["type"]) == "event_callback" && stringValue(payload["event_id"]) != "" {
			items := contracts.SlackEnvelopes(contracts.SlackEnvelopeInput{Body: payload, EventID: id.New(), TraceID: id.New()})
			for _, item := range items {
				if err := item.Validate(); err != nil {
					continue
				}
				if err := publisher.PublishEachWithin(ctx, item, func(_ string, duplicate, resent bool) { line.published(duplicate, resent) }); err != nil {
					deliveryFailed(w, "slack publish", err, failedOn{stringValue(payload["event_id"]), typeName(inner["type"]), item.Topic})
					return
				}
			}
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}
}
