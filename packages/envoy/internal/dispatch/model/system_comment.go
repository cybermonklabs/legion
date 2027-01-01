package model

import (
	"context"
	"errors"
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
// runs last as the transaction's last statement, commits, and then publishes the comment's event. It
// answers with the time at which the commit returned, for the publish of the transaction's other events.
// One for a send whose comment has no place to go writes and publishes none.
// An error of any step before the commit rolls the transaction back. The writes can wait for the
// row of the comment's issue or document, so a lock that must not be held through that wait is
// taken in last. None of the writes is sent before it, so one that is never called needs no release.
type CommitComment func(ctx context.Context, last func(context.Context, pgx.Tx) error) (committed time.Time, err error)

// ErrCommentDocumentDeleted answers a SystemComment on a project document that is deleted. The
// transaction it was asked in can go on without the comment.
var ErrCommentDocumentDeleted = errors.New("the document is deleted")

// CommentTime is how a comment of Dispatch's own writes a moment.
func CommentTime(at time.Time) string {
	return at.UTC().Format("2006-01-02 15:04 UTC")
}
