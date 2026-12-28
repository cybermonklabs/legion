package rolelease

// How a message ends without a receipt: 72 hours passed, or its holder can never take it.
const (
	EndExpired = "expired"
	EndRefused = "recipient_refused"
)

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
}

// NoticeOf is the notice for the sender of a copy that ended for this reason. It is false if there is
// nobody to tell.
func NoticeOf(c CopyRecord, reason string) (Notice, bool) {
	if c.NoticeTo == "" {
		return Notice{}, false
	}
	n := Notice{Reader: c.From.Kind, Subject: c.NoticeTo, ID: "notice.role." + c.NoticeID, EventID: c.NoticeEventID, Reason: reason}
	if n.Reader == CallerOperator {
		n.Reader = CallerSession
	}
	return n, true
}
