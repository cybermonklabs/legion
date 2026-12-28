package model

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// SystemComment is a comment that Dispatch itself writes, as one of its own system actors, on the
// issue IssueKey names or the project document ArtifactID names
// (api.Background.QueueSystemComment). Exactly one of the two is set.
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
)

// MayHaveArrivedAdvice is what a comment advises about a send that may have arrived.
const MayHaveArrivedAdvice = "An agent that held this role may have received it and acted on it. " +
	"Check whether the work is done before you ask for it again."

// UndeliveredSend is a send to a role that ended with no session known to have taken it, as the
// comment that Dispatch writes about it tells it.
type UndeliveredSend struct {
	// What names what was sent, in Markdown: an event by its type and what it is about.
	What string
	// Role is empty where the comment may not name it, because its name gives a project other than the comment's.
	Role    string
	Arrival Arrival
	// FirstKept is when the first copy was kept for the role, and Stopped when Dispatch stopped.
	FirstKept time.Time
	Stopped   time.Time
	// Reason is why Dispatch stopped, in Markdown, as a clause with no full stop.
	Reason string
}

// Comment is the body of the comment about s.
func (s UndeliveredSend) Comment() string {
	role := "a role of another project"
	if s.Role != "" {
		role = fmt.Sprintf("the role `%s`", s.Role)
	}
	outcome := fmt.Sprintf("Dispatch did not deliver %s to %s", s.What, role)
	advice := "To deliver it, find the session that should hold this role, and send it the work again."
	if s.Arrival == MayHaveArrived {
		outcome = fmt.Sprintf("Dispatch does not know whether %s reached %s", s.What, role)
		advice = MayHaveArrivedAdvice
	}
	return fmt.Sprintf("%s. It was first kept at %s, and Dispatch stopped at %s: %s. %s",
		outcome, CommentTime(s.FirstKept), CommentTime(s.Stopped), s.Reason, advice)
}

// CommentTime is how a comment of Dispatch's own writes a moment.
func CommentTime(at time.Time) string {
	return at.UTC().Format("2006-01-02 15:04 UTC")
}
