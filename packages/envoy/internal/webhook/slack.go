package webhook

import (
	"context"
	"encoding/json"
	"log"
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
					deliveryFailed(w, "slack publish", err, failedOn{stringValue(payload["event_id"]), typeName(inner["type"]), item.Topic})
					return
				}
			}
			if unfollowed, ok := slackUnfollowed(ctx, waits.slackFollowed, payload, items); ok {
				if err := publisher.PublishEachWithin(ctx, unfollowed, nil); err != nil {
					deliveryFailed(w, "slack publish", err, failedOn{stringValue(payload["event_id"]), typeName(inner["type"]), unfollowed.Topic})
					return
				}
			}
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}
}

func slackUnfollowed(ctx context.Context, followed func(context.Context, ...string) (bool, error), payload map[string]any, items []contracts.Envelope) (contracts.Envelope, bool) {
	if followed == nil {
		return contracts.Envelope{}, false
	}
	unfollowed, direct := contracts.SlackUnfollowed(payload, items)
	if !direct || unfollowed.Validate() != nil {
		return contracts.Envelope{}, false
	}
	topics := make([]string, 0, len(items))
	for _, item := range items {
		topics = append(topics, item.Topic)
	}
	found, err := followed(ctx, topics...)
	if err != nil {
		log.Printf("slack direct message %s: whether a session follows it is unknown, so it goes on %s too: %v", stringValue(payload["event_id"]), unfollowed.Topic, err)
		return unfollowed, true
	}
	return unfollowed, !found
}
