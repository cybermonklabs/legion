package delivery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/nettimeout"
)

const githubPageAttempts = 3

const githubPageRetryWait = time.Second

var githubPageBackoff = retry.Backoff{Base: githubPageRetryWait, Cap: 2 * githubPageRetryWait}

type pageClock interface {
	Sleep(ctx context.Context, d time.Duration) error
}

func readGitHubPage(ctx context.Context, waits pageClock, client *githubapp.Client, token, path string) ([]byte, int, http.Header, error) {
	return askGitHubPage(ctx, waits, func(asked context.Context) ([]byte, int, http.Header, error) {
		return client.Read(asked, token, path)
	})
}

func askGitHubGraphQLPage(ctx context.Context, waits pageClock, ask func(context.Context) ([]byte, int, http.Header, githubapp.GraphQLTimes, error)) ([]byte, int, http.Header, error) {
	return askRetryableGitHubPage(ctx, waits, func(asked context.Context) ([]byte, int, http.Header, bool, error) {
		body, status, header, times, err := ask(asked)
		return body, status, header, times.Sent, err
	})
}
func pageRetry(waits pageClock) githubapp.PageRetry {
	return func(ctx context.Context, ask func(context.Context) ([]byte, int, http.Header, error)) ([]byte, int, http.Header, error) {
		return askGitHubPage(ctx, waits, ask)
	}
}

func appendPage[Item any](items, page []Item) []Item {
	if items == nil && len(page) != 0 {
		return page
	}
	return append(items, page...)
}

type callSlotsKey struct{}

type callSlots struct {
	pool, limit chan struct{}
}

// WithCallSlots attaches a shared process call pool and per-read concurrency cap to ctx.
// Slots are held only during a physical call, never across retry waits.
func WithCallSlots(ctx context.Context, pool chan struct{}, limit int) context.Context {
	return context.WithValue(ctx, callSlotsKey{}, callSlots{pool: pool, limit: make(chan struct{}, limit)})
}

// TakeCallSlot acquires one per-read slot and one shared pool slot from ctx when present.
func TakeCallSlot(ctx context.Context) (func(), error) {
	slots, carries := ctx.Value(callSlotsKey{}).(callSlots)
	if !carries {
		return func() {}, nil
	}
	if err := takeCall(ctx, slots.limit); err != nil {
		return nil, err
	}
	if err := takeCall(ctx, slots.pool); err != nil {
		<-slots.limit
		return nil, err
	}
	return func() {
		<-slots.pool
		<-slots.limit
	}, nil
}

func takeCall(ctx context.Context, calls chan struct{}) error {
	select {
	case calls <- struct{}{}:
		if ctx.Err() != nil {
			<-calls
			return &slotWaitError{err: context.Cause(ctx)}
		}
		return nil
	case <-ctx.Done():
		return &slotWaitError{err: context.Cause(ctx)}
	}
}

type slotWaitError struct {
	err error
}

func (e *slotWaitError) Error() string { return e.err.Error() }

func (e *slotWaitError) Unwrap() error { return e.err }

func askGitHub[Answer any](ctx context.Context, ask func(context.Context) (Answer, error)) (Answer, error) {
	call, done := GitHubCall(ctx)
	release, err := TakeCallSlot(call)
	if err != nil {
		var none Answer
		return none, done(err)
	}
	defer release()
	answer, err := ask(call)
	return answer, done(err)
}

type gitHubDeadlineKey struct{}

// WithGitHubDeadline attaches stop as a GitHub-only deadline without cancelling database work on ctx.
func WithGitHubDeadline(ctx, stop context.Context) context.Context {
	return context.WithValue(ctx, gitHubDeadlineKey{}, stop)
}

// GitHubCall bounds a GitHub call by the deadline attached via WithGitHubDeadline.
// Callers must invoke done once; it preserves non-deadline GitHub refusals even if stop fires after.
func GitHubCall(ctx context.Context) (call context.Context, done func(err error) error) {
	stop, _ := ctx.Value(gitHubDeadlineKey{}).(context.Context)
	if stop == nil {
		return ctx, func(err error) error { return err }
	}
	bounded, cancel := context.WithCancelCause(ctx)
	if stop.Err() != nil {
		cancel(context.Cause(stop))
	}
	unhook := context.AfterFunc(stop, func() { cancel(context.Cause(stop)) })
	return bounded, func(err error) error {
		unhook()
		ended := context.Cause(bounded)
		cancel(context.Canceled)
		return stoppedAt(ctx, stop, ended, err)
	}
}

func stoppedAt(ctx, stop context.Context, ended, err error) error {
	if err == nil || stop.Err() == nil || ctx.Err() != nil {
		return err
	}
	cause := context.Cause(stop)
	if errors.Is(err, cause) || !errors.Is(ended, cause) {
		return err
	}
	if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return &gitHubStoppedError{err: err, cause: cause}
}

type gitHubStoppedError struct {
	err, cause error
}

func (e *gitHubStoppedError) Error() string { return e.err.Error() + ": " + e.cause.Error() }

func (e *gitHubStoppedError) Unwrap() []error { return []error{e.cause, e.err} }

// CutByGitHubDeadline reports whether err was caused by the GitHub deadline on ctx.
func CutByGitHubDeadline(ctx context.Context, err error) bool {
	stop, _ := ctx.Value(gitHubDeadlineKey{}).(context.Context)
	return err != nil && stop != nil && stop.Err() != nil && errors.Is(err, context.Cause(stop))
}

func mintToken(ctx context.Context, client *githubapp.Client, owner, repo string) (string, error) {
	call, done := GitHubCall(ctx)
	token, err := client.RepositoryToken(call, owner, repo)
	return token, done(err)
}

func askGitHubPage(ctx context.Context, waits pageClock, ask func(context.Context) ([]byte, int, http.Header, error)) ([]byte, int, http.Header, error) {
	return askRetryableGitHubPage(ctx, waits, func(asked context.Context) ([]byte, int, http.Header, bool, error) {
		body, status, header, err := ask(asked)
		return body, status, header, true, err
	})
}

func askRetryableGitHubPage(ctx context.Context, waits pageClock, ask func(context.Context) ([]byte, int, http.Header, bool, error)) ([]byte, int, http.Header, error) {
	call, done := GitHubCall(ctx)
	for attempt := 1; ; attempt++ {
		release, err := TakeCallSlot(call)
		if err != nil {
			return nil, 0, nil, done(err)
		}
		asked, held := githubreads.Hold(call)
		body, status, header, canRetry, err := ask(asked)
		release()
		if canRetry && retryGitHubPage(call, attempt, status, err) {
			waited := waits.Sleep(call, githubPageBackoff.Ceiling(attempt))
			if waited == nil {
				held.Drop()
				continue
			}
			err = retryWaitEnded(status, err, waited)
		}
		held.Keep()
		return body, status, header, done(err)
	}
}

func retryWaitEnded(status int, err, waited error) error {
	if err != nil {
		return fmt.Errorf("the wait to try again after %w ended: %w", err, waited)
	}
	return fmt.Errorf("the wait to try again after HTTP %d ended: %w", status, waited)
}

func retryGitHubPage(ctx context.Context, attempt, status int, err error) bool {
	if attempt >= githubPageAttempts {
		return false
	}
	if err != nil {
		return ctx.Err() == nil && nettimeout.InChain(err)
	}
	return status == http.StatusBadGateway || status == http.StatusGatewayTimeout
}

func pageAttemptsNote() string {
	return fmt.Sprintf("after %d attempts", githubPageAttempts)
}
