package outbox

import (
	"cmp"
	"log/slog"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
)

func routedEnvelope(send *chainSend) contracts.Envelope {
	routed := send.envelope()
	if send.standIn != nil {
		routed = *send.standIn
	}
	routed.Topic = cmp.Or(send.dest.topic, send.dest.subject)
	if send.intentKey != "" {
		routed.DedupeKey = send.intentKey
	}
	if send.dest.followsThread {
		routed.Payload = followerFrame(routed.Payload)
	}
	protected := send.event.protected
	if session, toSession := subjectnames.AgentSession(send.dest.subject); toSession {
		if model.WithdrawnAnswerOf(send.event.event) != nil {
			// Direct, late and role copies of a take-back share one storage identity per session.
			routed.DedupeKey = contracts.RoleForwardDedupeKey(routed, session)
		}
		protected = protected.For(session)
		if send.event.replacesLimited && protected.Login == nil {
			routed.Payload = model.WithoutPreviousAnswer(routed.Payload)
		}
	} else if send.dest.role == "" {
		protected = protected.OnTopic(send.dest.wakes)
	}
	routed.Payload = protected.AddTo(routed.Payload)
	return routed
}

func (d Deps) replaceRefused(send *chainSend, err error) {
	d.countPublishFailure("refused")
	slog.Error("dispatch outbox: destination refused", "event_id", send.event.event.ID, "topic", send.dest.subject, "error", err)
	standIn := standInEnvelope(send.envelope())
	send.standIn = &standIn
}

func standInEnvelope(item contracts.Envelope) contracts.Envelope {
	item.Payload = model.StandInFrame(item.Payload)
	return item
}

// followerFrame is an event's frame as the copy sent to a follower of its comment's thread carries
// it: the frame, a JSON object with at least one member (envelope, standInEnvelope), and
// follows_thread, from which the recipient's card says why it got the comment.
func followerFrame(frame string) string {
	return strings.TrimSuffix(frame, "}") + `,"follows_thread":true}`
}
