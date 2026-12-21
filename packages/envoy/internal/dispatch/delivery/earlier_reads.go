package delivery

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

// earlier_reads.go names the read an answer rests on where that read is not the one answering: a
// claim whose holder's ask failed (CommitPullReads.FailedBy), a repository's default branch or a
// branch's refusal held from an earlier read (Branches), and a stored attribution an incomplete
// write left (attribution_incomplete_by, _cause and _at on pull_request_heads). Each read names
// itself by an id its own lines carry (ReadIDOf), so a not-known answer that rests on it names
// the line that says why it failed, in another request, another process or the intake.

// EarlierRead is a read an answer believes, made before the read that answers: the id its own
// lines name (By, "" where it named none), when it was made (At), and why it failed (Cause, cut
// to githubreads.CauseLimit bytes).
type EarlierRead struct {
	By    string
	At    time.Time
	Cause string
}

// moment is At, nil where the read names none.
func (r EarlierRead) moment() *time.Time {
	if r.At.IsZero() {
		return nil
	}
	return &r.At
}

// earlierReadOf is the stamp a row holds, by its nullable columns (attribution_incomplete_by,
// _cause and _at), as an EarlierRead, zero where the row holds none.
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
// what the answer believed, and Read names the read. Its text is Err's, and errors.As finds it
// through every wrapping, so a caller names Read beside the error it reports.
type EarlierReadError struct {
	Err  error
	Read EarlierRead
}

func (e *EarlierReadError) Error() string { return e.Err.Error() }

func (e *EarlierReadError) Unwrap() error { return e.Err }

type readIDKey struct{}

// WithReadID is ctx carrying id, the id of the read whose work ctx carries: a results read's
// log_id, or a reconcile pass's own. The writes and holds that read leaves name it (ReadIDOf).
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

// readIDAttrs is the attribute a failed read's own line names its read by (ReadIDOf), read_id, and
// none where ctx carries no id.
func readIDAttrs(ctx context.Context) []any {
	if id := ReadIDOf(ctx); id != "" {
		return []any{"read_id", id}
	}
	return nil
}

// causeText is err's text as an earlier read keeps it: storable and cut to githubreads.CauseLimit
// bytes, "" for nil.
func causeText(err error) string {
	if err == nil {
		return ""
	}
	return githubreads.Cause(err.Error())
}
