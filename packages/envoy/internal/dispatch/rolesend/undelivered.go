package rolesend

import (
	"cmp"
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// SendBegan is what Dispatch knows of when a send began, as the comment about it says it.
type SendBegan string

const (
	// NeverTried is a post that ended before its first try.
	NeverTried SendBegan = "It was never tried"
	// FirstTryUnknown is a post that an older build tried without a record of when.
	FirstTryUnknown SendBegan = "The time of its first try is not known"
)

// FirstTriedAt is a post whose first try left at.
func FirstTriedAt(at time.Time) SendBegan {
	return SendBegan("It was first tried at " + model.CommentTime(at))
}

// FirstKeptAt is an event whose first copy was kept for the role at.
func FirstKeptAt(at time.Time) SendBegan {
	return SendBegan("It was first kept at " + model.CommentTime(at))
}

// WrittenAt is an event that ended without a keep. Dispatch does not know when it first tried one.
func WrittenAt(at time.Time) SendBegan {
	return SendBegan("It was written at " + model.CommentTime(at))
}

const (
	// MayHaveArrivedAdvice is what a comment advises about a send that may have arrived.
	MayHaveArrivedAdvice = "An agent that held this role may have received it and acted on it. " + lookFirst

	lookFirst = "Check whether the work is done before you ask for it again."
	sendAgain = "To deliver it, find the session that should hold this role, and send it the work again."
	inTheLog  = "The details are in the server's log."
)

// UndeliveredSend is a send to a role that ended with no session known to have taken it, as the
// comment that Dispatch writes about it tells it. Whoever reads the comment's issue or document reads
// the comment, so What, Role and Reason are each empty where they would tell of another project.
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
	// Reason is why, in Markdown, as a clause with no full stop. Where it is empty the comment points to
	// the server's log.
	Reason string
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
	if s.What == "" {
		return outcome + inTheLog
	}
	comment := outcome + fmt.Sprintf("%s, and Dispatch stopped at %s", s.Began, model.CommentTime(s.Stopped))
	if s.Reason != "" {
		comment += ": " + s.Reason + "."
	} else {
		comment += ". " + inTheLog
	}
	switch {
	case s.Arrival != NotDelivered && s.Role != "":
		comment += " " + MayHaveArrivedAdvice
	case s.Arrival != NotDelivered:
		comment += " An agent may have received it and acted on it. " + lookFirst
	case s.Role != "":
		comment += " " + sendAgain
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
