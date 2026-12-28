package model

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// SystemComment is a comment that Dispatch itself writes, as one of its own system actors, on the
// issue IssueKey names or the project document ArtifactID names. Exactly one of the two is set.
type SystemComment struct {
	IssueKey   *string
	ArtifactID *string
	Body       string
}

// CommitComment commits the transaction that a SystemComment was queued in: it writes the comment,
// runs last as the transaction's last statement, commits, and then publishes the comment's event.
// An error of any step before the commit rolls the transaction back. The writes can wait for the
// row of the comment's issue or document, so a lock that must not be held through that wait is
// taken in last. None of the writes is sent before it, so one that is never called needs no release.
type CommitComment func(ctx context.Context, last func(context.Context, pgx.Tx) error) error

// ErrCommentDocumentDeleted answers a SystemComment on a project document that is deleted. The
// transaction it was asked in can go on without the comment.
var ErrCommentDocumentDeleted = errors.New("the document is deleted")

// Arrival is how much Dispatch knows of a send that ended, and so what the comment about it may claim.
type Arrival string

const (
	NotDelivered   Arrival = "not delivered"
	MayHaveArrived Arrival = "may have arrived"
	// NoReadRecorded is a send that Envoy stored, and that no session confirmed in time.
	NoReadRecorded Arrival = "no read recorded"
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
	return SendBegan("It was first tried at " + CommentTime(at))
}

// FirstKeptAt is an event whose first copy was kept for the role at.
func FirstKeptAt(at time.Time) SendBegan { return SendBegan("It was first kept at " + CommentTime(at)) }

// WrittenAt is an event that ended without a keep. Dispatch does not know when it first tried one.
func WrittenAt(at time.Time) SendBegan { return SendBegan("It was written at " + CommentTime(at)) }

// MayHaveArrivedAdvice is what a comment advises about a send that may have arrived.
const MayHaveArrivedAdvice = "An agent that held this role may have received it and acted on it. " +
	"Check whether the work is done before you ask for it again."

// UndeliveredSend is a send to a role that ended with no session known to have taken it, as the
// comment that Dispatch writes about it tells it. What names what was sent, in Markdown: an event by
// its type and what it is about, a post by its reference. Stopped is when Dispatch stopped. Reason is
// why, in Markdown, as a clause with no full stop.
type UndeliveredSend struct {
	What    string
	Role    string
	Arrival Arrival
	Began   SendBegan
	Stopped time.Time
	Reason  string
}

// Comment is the body of the comment about s.
func (s UndeliveredSend) Comment() string {
	outcome := fmt.Sprintf("Dispatch did not deliver %s to the role `%s`", s.What, s.Role)
	advice := "To deliver it, find the session that should hold this role, and send it the work again."
	switch s.Arrival {
	case MayHaveArrived:
		outcome = fmt.Sprintf("Dispatch does not know whether %s reached the role `%s`", s.What, s.Role)
	case NoReadRecorded:
		outcome = fmt.Sprintf("No read of %s by the role `%s` was recorded", s.What, s.Role)
	}
	if s.Arrival != NotDelivered {
		advice = MayHaveArrivedAdvice
	}
	return fmt.Sprintf("%s. %s, and Dispatch stopped at %s: %s. %s", outcome, s.Began, CommentTime(s.Stopped), s.Reason, advice)
}

// CommentTime is how a comment of Dispatch's own writes a moment.
func CommentTime(at time.Time) string {
	return at.UTC().Format("2006-01-02 15:04 UTC")
}
