package listenerwire

// HostRuleCommentOnce is the rule that a session names in SubscribeRequest.HostRules when its host
// decides from a frame's own delivery part which frames of a comment its agent is shown. The
// listener hands such a session each frame as the stream holds it.
const HostRuleCommentOnce = "comment-once"

// DeliveryReportRoute is Dispatch's route that takes a listener's DeliveryReport, by POST.
const DeliveryReportRoute = "/api/v2/delivery-reports"

// The reasons of a DeliveryReport. ReportBtwShownAsComment is the one under which the listener
// handed the frame on; under each other reason it withheld the frame, and its withheld counters
// carry the reason as their label.
const (
	ReportNotInProject           = "not_in_project"
	ReportProjectNotHeld         = "project_not_held"
	ReportAmbiguousKey           = "ambiguous_key"
	ReportPrototypeKey           = "prototype_key"
	ReportDispatchProjectUnread  = "dispatch_project_unread"
	ReportAnswerUnknown          = "answer_unknown"
	ReportPrivateProjectNotNamed = "private_project_not_named"
	ReportFrameUnread            = "frame_unread"
	ReportBtwShownAsComment      = "btw_shown_as_comment"
)

// DeliveryReport tells Dispatch what a listener did with the stored frame of one delivery attempt.
// It names no machine: Dispatch takes the listener's machine from the credential alone.
type DeliveryReport struct {
	// SessionID is the session the frame was for at this listener, which need not be the target's.
	SessionID string `json:"session_id"`
	// Post, Target, Attempt and Mode are the attempt as the stored frame names it.
	Post    DispatchPost `json:"post"`
	Target  string       `json:"target"`
	Attempt int          `json:"attempt"`
	Mode    string       `json:"mode"`
	// EventID is the event id of the frame as the stream holds it, never the one handed on.
	EventID string `json:"event_id"`
	Reason  string `json:"reason"`
}

// DeliveryReportResponse answers a report that Dispatch took. Recorded is how many attempts it
// changed: none for a repeat of a report, or for an attempt that has an answer.
type DeliveryReportResponse struct {
	Recorded int `json:"recorded"`
}

// IsWithheldReason reports whether reason is one under which a listener withheld the frame. It is
// false for ReportBtwShownAsComment, and for a reason that no listener reports.
func IsWithheldReason(reason string) bool {
	switch reason {
	case ReportNotInProject, ReportProjectNotHeld, ReportAmbiguousKey, ReportPrototypeKey, ReportDispatchProjectUnread,
		ReportAnswerUnknown, ReportPrivateProjectNotNamed, ReportFrameUnread:
		return true
	}
	return false
}
