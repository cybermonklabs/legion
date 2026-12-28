package delivery

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// RefusalKind is what GitHub's refusal of a fact's read proves, by the reason a results read names
// it with: RefusedRepositoryUnreadable for a 403 or a repository with no installation,
// RefusedPullRequestOrBranchNotFound for a pull request's 404 or a branch GitHub does not have, and
// RefusedCommitNotFound for a commit GitHub does not have (a compare's 404 or 422 "No commit
// found", or a commit's pull requests' 404). RefusalKinds lists each, and the refusal column of
// each home of an unread fact holds no other (its <table>_refusal_check).
type RefusalKind string

const (
	RefusedRepositoryUnreadable        RefusalKind = model.ReasonRepositoryUnreadable
	RefusedPullRequestOrBranchNotFound RefusalKind = model.ReasonPullRequestOrBranchNotFound
	RefusedCommitNotFound              RefusalKind = model.ReasonCommitNotFound
)

// RefusalKinds is every RefusalKind.
var RefusalKinds = []RefusalKind{RefusedRepositoryUnreadable, RefusedPullRequestOrBranchNotFound, RefusedCommitNotFound}

// EarlierRead is a read an answer believes, made before the read that answers: the id it carried
// (By, ReadIDOf, "" where it carried none), when it was made (At), and why it failed (Cause, cut
// to githubreads.CauseLimit bytes). A fact a writer could not answer also carries why (Reason):
// UnreadReadFailed or ReadRefused, whose Cause is the GitHub error, or UnreadReadBound, which has
// none. Reason is "" for every other read. A refusal also carries what GitHub's answer proves
// (Refusal); Refusal is "" beside every other Reason.
type EarlierRead struct {
	By      string
	At      time.Time
	Cause   string
	Reason  UnreadReason
	Refusal RefusalKind
}

func (r EarlierRead) moment() *time.Time {
	if r.At.IsZero() {
		return nil
	}
	return &r.At
}

func earlierReadOf(by, cause *string, at *time.Time) EarlierRead {
	var read EarlierRead
	if by != nil {
		read.By = *by
	}
	if cause != nil {
		read.Cause = *cause
	}
	if at != nil {
		read.At = *at
	}
	return read
}

// EarlierReadError is the cause of an answer that rests on an earlier read's failure: Err says
// what the answer believed, and Read names the read. Its text is Err's, and it unwraps to Err.
type EarlierReadError struct {
	Err  error
	Read EarlierRead
}

func (e *EarlierReadError) Error() string { return e.Err.Error() }

func (e *EarlierReadError) Unwrap() error { return e.Err }

type readIDKey struct{}

// WithReadID is ctx carrying id, the id of the read whose work ctx carries. An empty id leaves ctx
// as it is.
func WithReadID(ctx context.Context, id string) context.Context {
	if id == "" {
		return ctx
	}
	return context.WithValue(ctx, readIDKey{}, id)
}

// ReadIDOf is the id of the read ctx carries (WithReadID), and else the GitHub delivery an intake
// handles (deliveryIDOf), "" for neither.
func ReadIDOf(ctx context.Context) string {
	if id, _ := ctx.Value(readIDKey{}).(string); id != "" {
		return id
	}
	return deliveryIDOf(ctx)
}

func readIDAttrs(ctx context.Context) []any {
	if id := ReadIDOf(ctx); id != "" {
		return []any{"read_id", id}
	}
	return nil
}

func causeText(err error) string {
	if err == nil {
		return ""
	}
	return githubreads.Cause(err.Error())
}
