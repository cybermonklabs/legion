package rolelease

import (
	"fmt"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// How a message ends without a receipt: 72 hours passed, or its holder can never take it.
const (
	EndExpired = "expired"
	EndRefused = "recipient_refused"
)

// End is how a message ended. Why is the holder's own reason for a refusal.
type End struct {
	Reason string
	Why    native.DeadLetterReason
}

// Notice is what the sender of a message is told of its end. A repeat has the same ids.
type Notice struct {
	// Reader says which form the notice has: CallerSession, CallerDispatch or CallerDaemon.
	Reader  CallerKind
	Subject string
	// ID is its message id in the store and its dedupe key.
	ID      string
	EventID string
	// Reason is EndExpired or EndRefused.
	Reason string
	Text   string
}

// NoticeOf is the notice for the sender of a copy of role. It is false if there is nobody to tell.
func NoticeOf(role Role, c CopyRecord, e End) (Notice, bool) {
	if c.NoticeTo == "" {
		return Notice{}, false
	}
	n := Notice{
		Reader: c.From.Kind, Subject: c.NoticeTo, ID: "notice.role." + c.NoticeID, EventID: c.NoticeEventID, Reason: e.Reason,
		Text: fmt.Sprintf("Your message to role %s waited %d hours and ended: no read was recorded.", role.Key(), int(CopyAge.Hours())),
	}
	if n.Reader == CallerOperator {
		n.Reader = CallerSession
	}
	if e.Reason == EndRefused {
		why := e.Why.Kind
		if e.Why.Case != "" {
			why += " (" + e.Why.Case + ")"
		}
		n.Text = fmt.Sprintf("The session that holds role %s refused your message for good: %s.", role.Key(), why)
	}
	return n, true
}
