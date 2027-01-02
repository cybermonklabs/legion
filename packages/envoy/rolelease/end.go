package rolelease

import "github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"

// How a message ends: its holder confirmed it, 72 hours passed without a receipt, or its holder can
// never take it. Only the last two are told to its sender.
const (
	EndConfirmed = "confirmed"
	EndExpired   = "expired"
	EndRefused   = "recipient_refused"
)

// Notice is what the sender of a message is told of its end. A repeat has the same ids.
type Notice struct {
	Reader  CallerKind
	Subject string
	ID      string
	EventID string
	Reason  string
}

// NoticeOf is the notice for the sender of a copy that ended for this reason. It is false if there is
// nobody to tell.
func NoticeOf(c CopyRecord, reason string) (Notice, bool) {
	if c.NoticeTo == "" {
		return Notice{}, false
	}
	n := Notice{Reader: c.From.Kind, Subject: c.NoticeTo, ID: string(native.LaneMessageIDNoticeRole) + "." + c.NoticeID, EventID: c.NoticeEventID, Reason: reason}
	if n.Reader == CallerOperator {
		n.Reader = CallerSession
	}
	return n, true
}
