package rolelease

import (
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/listenerwire/native"
)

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
// nobody to tell, and for each reason but EndExpired and EndRefused: who reads of an end takes the message for lost.
func NoticeOf(c CopyRecord, reason string) (Notice, bool) { return c.Sent("", "").Notice(reason) }

// NoticeOfDrop is the notice for the sender of a message that a listener dropped. A listener writes its reason only for
// a message that it gives up, so it is told whatever it says. It is false if there is nobody to tell.
func NoticeOfDrop(c CopyRecord, reason string) (Notice, bool) { return c.Sent("", "").notice(reason) }

// Sent is what an outcome keeps of a message, so that its sender can be told of the end without the copy. DedupeKey is
// the one of its text, which the notice names. SourceEventID is empty but for a message of Dispatch.
type Sent struct {
	DedupeKey     string
	SourceEventID string
	From          Sender
	NoticeTo      string
	NoticeID      string
	NoticeEventID string
}

// Sent is what the outcome of the copy's message keeps. Its text names the key and the event.
func (c CopyRecord) Sent(dedupeKey, sourceEventID string) Sent {
	if c.From.Kind != CallerDispatch {
		sourceEventID = ""
	}
	return Sent{
		DedupeKey: dedupeKey, SourceEventID: sourceEventID,
		From: c.From, NoticeTo: c.NoticeTo, NoticeID: c.NoticeID, NoticeEventID: c.NoticeEventID,
	}
}

func (s Sent) check() error {
	if s.DedupeKey == "" {
		return errors.New("its message has no dedupe key")
	}
	if s.SourceEventID != "" && s.From.Kind != CallerDispatch {
		return fmt.Errorf("a message of a %s names the event %q of Dispatch", s.From.Kind, s.SourceEventID)
	}
	return checkNotice(s.From, s.NoticeTo, s.NoticeID, s.NoticeEventID)
}

// Notice is NoticeOf for the copy of the message.
func (s Sent) Notice(reason string) (Notice, bool) {
	if reason != EndExpired && reason != EndRefused {
		return Notice{}, false
	}
	return s.notice(reason)
}

func (s Sent) notice(reason string) (Notice, bool) {
	if s.NoticeTo == "" {
		return Notice{}, false
	}
	n := Notice{Reader: s.From.Kind, Subject: s.NoticeTo, ID: string(native.LaneMessageIDNoticeRole) + "." + s.NoticeID, EventID: s.NoticeEventID, Reason: reason}
	if n.Reader == CallerOperator {
		n.Reader = CallerSession
	}
	return n, true
}
