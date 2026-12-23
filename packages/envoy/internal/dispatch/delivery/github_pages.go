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

func queryGitHubPage(ctx context.Context, waits pageClock, client *githubapp.Client, token, query string, variables map[string]any) ([]byte, int, http.Header, error) {
	return askGitHubGraphQLPage(ctx, waits, func(asked context.Context) ([]byte, int, http.Header, githubapp.GraphQLTimes, error) {
		return client.GraphQLTimed(asked, token, query, variables, githubapp.GraphQLBulk)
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

// WithCallSlots is ctx carrying call slots: pool, calls shared with other contexts, and a cap of
// limit calls of its own. Each try of a page (askGitHubPage) and each one-call read (askGitHub) on
// ctx takes one of each for that call's length alone (takeCallSlot), so those calls keep at most
// limit in flight on ctx, and no more than pool holds on every context that shares pool. A wait
// for a slot ends when its context does.
func WithCallSlots(ctx context.Context, pool chan struct{}, limit int) context.Context {
	return context.WithValue(ctx, callSlotsKey{}, callSlots{pool: pool, limit: make(chan struct{}, limit)})
}

func hasCallSlots(ctx context.Context) bool {
	_, carries := ctx.Value(callSlotsKey{}).(callSlots)
	return carries
}

type historyWidthKey struct{}

// withHistoryWidth is ctx carrying width, at least 1: how many of a comparison's pages after page 1
// a history read on ctx asks at once where ctx carries no call slots (comparePagesWide).
func withHistoryWidth(ctx context.Context, width int) context.Context {
	return context.WithValue(ctx, historyWidthKey{}, max(width, 1))
}

// takeCallSlot takes a call of the call slots ctx carries, its cap's first and then the pool's, so
// a call that waits for its computation's cap holds none of the pool, waiting while every one is
// taken, and answers the release of both; a context that carries none takes nothing. A wait whose
// ctx ends takes neither and answers ctx's cause: what it took of the cap is given back.
func takeCallSlot(ctx context.Context) (func(), error) {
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
			return context.Cause(ctx)
		}
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func askGitHub[Answer any](ctx context.Context, ask func(context.Context) (Answer, error)) (Answer, error) {
	call, done := GitHubCall(ctx)
	release, err := takeCallSlot(call)
	if err != nil {
		var none Answer
		return none, done(err)
	}
	defer release()
	answer, err := ask(call)
	return answer, done(err)
}

type gitHubDeadlineKey struct{}

// WithGitHubDeadline is ctx carrying stop as the deadline of its GitHub calls (GitHubCall, which
// says how each ends). stop does not end ctx itself.
func WithGitHubDeadline(ctx, stop context.Context) context.Context {
	return context.WithValue(ctx, gitHubDeadlineKey{}, stop)
}

// GitHubCall is ctx bounded for GitHub calls by the GitHub deadline ctx carries
// (WithGitHubDeadline): it ends once the deadline passes, with the deadline's cause, and at once
// where it has passed already. done ends that bound and answers err, the calls' error, naming the
// deadline's cause where the deadline has passed and ctx has not ended (gitHubStoppedError). On a
// context that carries no deadline it is ctx itself, and done answers err as it is. The caller
// calls done once, on every path.
func GitHubCall(ctx context.Context) (call context.Context, done func(err error) error) {
	stop, _ := ctx.Value(gitHubDeadlineKey{}).(context.Context)
	if stop == nil {
		return ctx, unbounded
	}
	bounded, cancel := context.WithCancelCause(ctx)
	if stop.Err() != nil {
		cancel(context.Cause(stop))
	}
	unhook := context.AfterFunc(stop, func() { cancel(context.Cause(stop)) })
	return bounded, func(err error) error {
		unhook()
		cancel(context.Canceled)
		return stoppedAt(ctx, stop, err)
	}
}

func unbounded(err error) error { return err }

func stoppedAt(ctx, stop context.Context, err error) error {
	if err == nil || stop.Err() == nil || ctx.Err() != nil {
		return err
	}
	cause := context.Cause(stop)
	if errors.Is(err, cause) {
		return err
	}
	return &gitHubStoppedError{err: err, cause: cause}
}

type gitHubStoppedError struct {
	err, cause error
}

func (e *gitHubStoppedError) Error() string { return e.err.Error() + ": " + e.cause.Error() }

func (e *gitHubStoppedError) Unwrap() []error { return []error{e.cause, e.err} }

func askGitHubPage(ctx context.Context, waits pageClock, ask func(context.Context) ([]byte, int, http.Header, error)) ([]byte, int, http.Header, error) {
	return askRetryableGitHubPage(ctx, waits, func(asked context.Context) ([]byte, int, http.Header, bool, error) {
		body, status, header, err := ask(asked)
		return body, status, header, true, err
	})
}

// askRetryableGitHubPage's tries, the waits between them and the waits for a call slot are under
// the GitHub deadline ctx carries (GitHubCall): a page whose last try GitHub answered 502 or 504
// before a retry wait the deadline ended answers that status with no error.
func askRetryableGitHubPage(ctx context.Context, waits pageClock, ask func(context.Context) ([]byte, int, http.Header, bool, error)) ([]byte, int, http.Header, error) {
	meter := historyMeterOf(ctx)
	call, done := GitHubCall(ctx)
	for attempt := 1; ; attempt++ {
		release, err := takeCallSlot(call)
		if err != nil {
			return nil, 0, nil, done(err)
		}
		asked, held := githubreads.Hold(call)
		started := time.Now()
		body, status, header, canRetry, err := ask(asked)
		meter.add(time.Since(started))
		release()
		if canRetry && retryGitHubPage(call, attempt, status, err) && waits.Sleep(call, githubPageBackoff.Ceiling(attempt)) == nil {
			held.Drop()
			continue
		}
		held.Keep()
		return body, status, header, done(err)
	}
}

func retryGitHubPage(ctx context.Context, attempt, status int, err error) bool {
	if attempt >= githubPageAttempts {
		return false
	}
	if ctx.Err() != nil {
		return false
	}
	if err != nil {
		return nettimeout.InChain(err)
	}
	return status == http.StatusBadGateway || status == http.StatusGatewayTimeout
}

func pageAttemptsNote() string {
	return fmt.Sprintf("after %d attempts", githubPageAttempts)
}
