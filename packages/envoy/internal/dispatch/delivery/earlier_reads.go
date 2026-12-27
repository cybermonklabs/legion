package delivery

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

// EarlierRead names an earlier read whose failure a later read rests on: the id of the read that
// failed (By, empty where it had none), when it was made (At) and its error (Cause), cut to
// githubreads.CauseLimit bytes. It lives in the memory of the process that made the read alone.
type EarlierRead struct {
	By    string
	At    time.Time
	Cause string
}

// EarlierReadOf is the EarlierRead of a read of ctx (ReadIDOf), made at at, that failed with err.
func EarlierReadOf(ctx context.Context, at time.Time, err error) EarlierRead {
	return EarlierRead{By: ReadIDOf(ctx), At: at, Cause: causeText(err)}
}

// Failing is r naming err, one failure of that read, as its Cause.
func (r EarlierRead) Failing(err error) EarlierRead {
	r.Cause = causeText(err)
	return r
}

func causeText(err error) string {
	if err == nil {
		return ""
	}
	return githubreads.Cause(err.Error())
}

// EarlierReadError is Err, the reason a read could not learn a fact, resting on Read, the earlier
// read whose failure it took rather than ask GitHub again.
type EarlierReadError struct {
	Err  error
	Read EarlierRead
}

func (e *EarlierReadError) Error() string {
	return fmt.Sprintf("%v (an earlier read at %s: %s)", e.Err, e.Read.At.UTC().Format(time.RFC3339), e.Read.Cause)
}

func (e *EarlierReadError) Unwrap() error { return e.Err }

type readIDKey struct{}

// WithReadID is ctx naming id as the read its work is part of, which a failed claim it leaves
// records (CommitPullReads.Fail) and a later read's diagnostic names.
func WithReadID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, readIDKey{}, id)
}

// ReadIDOf is the id WithReadID gave ctx, or "".
func ReadIDOf(ctx context.Context) string {
	id, _ := ctx.Value(readIDKey{}).(string)
	return id
}
