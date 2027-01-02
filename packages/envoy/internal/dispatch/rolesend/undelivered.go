package rolesend

import (
	"cmp"
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// SendBegan is what Dispatch knows of when a send began, as the comment about it says it.
type SendBegan string

const (
	// NeverTried is a post that ended before its first try.
	NeverTried SendBegan = "It was never tried"
	// FirstTryUnknown is a send that an older build may have tried without a record of when.
	FirstTryUnknown SendBegan = "The time of its first try is not known"
)

// FirstTriedAt is a send whose first try left at.
func FirstTriedAt(at time.Time) SendBegan {
	return SendBegan("It was first tried at " + model.CommentTime(at))
}

const (
	// MayHaveArrivedAdvice is what a comment advises about a send that may have arrived.
	MayHaveArrivedAdvice = "An agent that held this role may have received it and acted on it. " + lookFirst

	lookFirst  = "Check whether the work is done before you ask for it again."
	sendAgain  = "To deliver it, find the session that should hold this role, and send it the work again."
	tellHolder = "If the role needs to know of it, tell the session that should hold the role."
)

// UndeliveredSend is a send to a role that ended with no session known to have taken it, as the
// comment that Dispatch writes about it tells it. Whoever reads the comment's issue or document reads
// the comment, so What and Role are each empty where they would tell of another project, and Reason where it is
// no sentence of Dispatch's own (Account.Own).
type UndeliveredSend struct {
	// What names what was sent, in Markdown: an event by its type and what it is about, a post by its
	// reference. Where it is empty the comment tells of an event, and of nothing else that it knows.
	What string
	// Role is empty for a role of another project.
	Role    string
	Arrival Arrival
	Began   SendBegan
	// Stopped is when Dispatch stopped.
	Stopped time.Time
	// Reason is why, in Markdown, as a clause with no full stop. Where it is empty the comment's last
	// sentence points to the server's log.
	Reason string
	// EventID is the event that the line in the server's log names, and zero for a post.
	EventID int64
}

// Comment is the body of the comment about s.
func (s UndeliveredSend) Comment() string {
	what, role := cmp.Or(s.What, "an event"), "a role of another project"
	if s.Role != "" {
		role = "the role `" + s.Role + "`"
	}
	outcome := fmt.Sprintf("Dispatch did not deliver %s to %s. ", what, role)
	switch s.Arrival {
	case MayHaveArrived:
		outcome = fmt.Sprintf("Dispatch does not know whether %s reached %s. ", what, role)
	case NoReadRecorded:
		outcome = fmt.Sprintf("No read of %s by %s was recorded. ", what, role)
	}
	inTheLog := "The details are in the server's log."
	if s.EventID != 0 {
		inTheLog = fmt.Sprintf("The details are in the server's log, at event %d.", s.EventID)
	}
	if s.What == "" {
		return outcome + inTheLog
	}
	comment := outcome + fmt.Sprintf("%s, and Dispatch stopped at %s", s.Began, model.CommentTime(s.Stopped))
	if s.Reason != "" {
		comment += ": " + s.Reason
	}
	comment += "."
	switch {
	case s.Arrival != NotDelivered && s.Role != "":
		comment += " " + MayHaveArrivedAdvice
	case s.Arrival != NotDelivered:
		comment += " An agent may have received it and acted on it. " + lookFirst
	case s.Role != "" && s.EventID != 0:
		comment += " " + tellHolder
	case s.Role != "":
		comment += " " + sendAgain
	}
	if s.Reason == "" {
		comment += " " + inTheLog
	}
	return comment
}

// UndeliveredWriter writes the comment about a send that ended undelivered in the transaction that
// ends it. The three calls belong to one write: that transaction is opened inside UnderSchema and
// passed through Fence, so that a block schema install before its commit repeats the whole write.
type UndeliveredWriter interface {
	// Queue queues the comment about end in tx and answers what commits both. Where the comment has
	// no place to go, what it answers commits tx alone and then logs the end. It answers nil where
	// nothing is owed for the end, and the caller commits tx itself.
	Queue(ctx context.Context, tx pgx.Tx, end End) (model.CommitComment, error)
	UnderSchema(ctx context.Context, write func(context.Context) error) error
	Fence(ctx context.Context, tx pgx.Tx) pgx.Tx
}
