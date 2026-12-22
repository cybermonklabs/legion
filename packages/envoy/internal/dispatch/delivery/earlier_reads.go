package delivery

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

// earlier_reads.go names the read an answer rests on where that read is not the one answering: a
// claim its holder failed (CommitPullReads.FailedBy), a repository's default branch or a branch's
// refusal held from an earlier read (Branches), and a stored attribution an incomplete write left
// (attribution_incomplete_by, _cause and _at on pull_request_heads). A read names itself by the id
// its context carries (WithReadID, ReadIDOf), which the failed claims, the holds of a failed or
// refused read and the incomplete-read stamps it leaves keep, so a not-known answer that rests on
// one names that read, in another request, another process or the intake. A read-only read's
// carried hold of a pair it was refused names none, and neither does a read whose context carries
// no id. Which lines carry that id, as log_id or read_id, is
// docs/site/src/content/docs/dispatch/server/access-log.md's.

// EarlierRead is a read an answer believes, made before the read that answers: the id it carried
// (By, ReadIDOf, "" where it carried none), when it was made (At), and why it failed (Cause, cut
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
// log_id (its request's, or for the merge bot's gate read, which has no request, the one it makes:
// api's resultsLog), a recorded result's read-through's log_id, or a delivery reconcile pass's or a
// merge window refresh's or pass's own. The failed claims, the holds of a failed or refused read
// and the incomplete-read stamps the read leaves name it (ReadIDOf); a read-only read's carried
// hold of a pair it was refused names none (BranchCarry). An empty id leaves ctx as it is.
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

// readIDAttrs is read_id, the attribute that names the read ctx carries (ReadIDOf) on a line of
// it, and none where ctx carries no id. attributeWithHistory adds it to its lines of a failed or
// rate-limited history read.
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
