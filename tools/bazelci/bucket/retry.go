package bucket

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// Retry is R20's tries of one call of the bucket (dispatch://INFRA-7803 plan, "R20's values"):
// each call is tried until it succeeds or the caller's context ends, a try that the bucket does
// not answer within TryTimeout counts as a failed try, and the wait before the next try starts at
// Initial and doubles up to Max. An answer that another try cannot change (no such object, an
// object that exists, a refusal such as 403) ends the call at once. S3's 409 to a conditional
// write is tried again: it answers a delete of the key, such as a lifecycle expiration, that
// finished while the write was in flight, and S3's guide says to write again
// (https://docs.aws.amazon.com/AmazonS3/latest/userguide/conditional-writes.html).
type Retry struct {
	Initial    time.Duration
	Max        time.Duration
	TryTimeout time.Duration
	// Log, when set, is told of each try that failed and will be tried again.
	Log func(format string, args ...any)
}

// UploadRetry is the upload's tries: a backoff of 1 s doubling to 30 s, and 2 minutes for one try.
// R20 asks for a write the bucket does not answer to be tried again, so a try needs a limit of its
// own, or one hung request would hold the whole 15-minute deadline; 2 minutes is a 2 GiB blob (the
// largest the upload takes) at about 20 MB/s, well under a GitHub-hosted runner's bandwidth to S3,
// and leaves the deadline room for several tries.
var UploadRetry = Retry{Initial: time.Second, Max: 30 * time.Second, TryTimeout: 2 * time.Minute}

// WithRetry is b with each call tried as r says.
func WithRetry(b Bucket, r Retry) Bucket { return &retrying{b: b, r: r} }

type retrying struct {
	b Bucket
	r Retry
}

// errTryTimeout is the cause of a try's context that ended at Retry.TryTimeout.
var errTryTimeout = errors.New("the bucket did not answer within the try's time limit")

// localError is a write's failure to read its own bytes: no try of the bucket can change it.
type localError struct{ err error }

func (e localError) Error() string { return e.err.Error() }

func (e localError) Unwrap() error { return e.err }

// final says another try cannot change err's answer.
func final(err error) bool {
	var status *HTTPError
	var local localError
	switch {
	case errors.Is(err, ErrNotExist), errors.Is(err, ErrExists), errors.As(err, &local):
		return true
	case errors.As(err, &status):
		return status.Code < 500 && status.Code != http.StatusTooManyRequests && status.Code != http.StatusRequestTimeout && status.Code != http.StatusConflict
	}
	return false
}

func (r *retrying) do(ctx context.Context, op, name string, call func(context.Context) error) error {
	wait := r.r.Initial
	for try := 1; ; try++ {
		tryCtx, cancel := context.WithTimeoutCause(ctx, r.r.TryTimeout, errTryTimeout)
		err := call(tryCtx)
		if err != nil && errors.Is(context.Cause(tryCtx), errTryTimeout) && ctx.Err() == nil {
			err = fmt.Errorf("%w: %v", errTryTimeout, err)
		}
		cancel()
		if err == nil || final(err) {
			return err
		}
		if ctx.Err() != nil {
			return fmt.Errorf("%s %s: try %d: %w", op, name, try, err)
		}
		if r.r.Log != nil {
			r.r.Log("%s %s: try %d failed, tried again in %s: %v", op, name, try, wait, err)
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("%s %s: try %d: %w, and the deadline came before try %d", op, name, try, err, try+1)
		case <-timer.C:
		}
		wait = min(wait*2, r.r.Max)
	}
}

func (r *retrying) Attrs(ctx context.Context, name string) (Attrs, error) {
	var a Attrs
	err := r.do(ctx, "read the attributes of", name, func(ctx context.Context) error {
		var err error
		a, err = r.b.Attrs(ctx, name)
		return err
	})
	return a, err
}

func (r *retrying) Read(ctx context.Context, name string) ([]byte, error) {
	var b []byte
	err := r.do(ctx, "read", name, func(ctx context.Context) error {
		var err error
		b, err = r.b.Read(ctx, name)
		return err
	})
	return b, err
}

func (r *retrying) List(ctx context.Context, prefix string) ([]Attrs, error) {
	var list []Attrs
	err := r.do(ctx, "list", prefix, func(ctx context.Context) error {
		var err error
		list, err = r.b.List(ctx, prefix)
		return err
	})
	return list, err
}

func (r *retrying) Put(ctx context.Context, name string, body Body, meta Meta) error {
	return r.do(ctx, "write", name, func(ctx context.Context) error { return r.b.Put(ctx, name, body, meta) })
}

func (r *retrying) Create(ctx context.Context, name string, body Body, meta Meta) error {
	return r.do(ctx, "create", name, func(ctx context.Context) error { return r.b.Create(ctx, name, body, meta) })
}

func (r *retrying) CopyOntoItself(ctx context.Context, a Attrs) error {
	return r.do(ctx, "copy onto itself", a.Name, func(ctx context.Context) error { return r.b.CopyOntoItself(ctx, a) })
}
