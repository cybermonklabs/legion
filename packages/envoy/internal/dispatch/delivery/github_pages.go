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

// WithCallSlots is ctx carrying call slots: pool, calls shared with other contexts, and a cap of
// limit calls of its own. Each try of a page on ctx (askGitHubPage) takes one of each for that
// try's length alone (takeCallSlot), so those tries keep at most limit in flight on ctx, and no
// more than pool holds on every context that shares pool. A wait for a slot ends when its context
// does.
func WithCallSlots(ctx context.Context, pool chan struct{}, limit int) context.Context {
	return context.WithValue(ctx, callSlotsKey{}, callSlots{pool: pool, limit: make(chan struct{}, limit)})
}

func hasCallSlots(ctx context.Context) bool {
	_, carries := ctx.Value(callSlotsKey{}).(callSlots)
	return carries
}

type historyWidthKey struct{}

func withHistoryWidth(ctx context.Context, width int) context.Context {
	return context.WithValue(ctx, historyWidthKey{}, max(width, 1))
}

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

func askGitHubPage(ctx context.Context, waits pageClock, ask func(context.Context) ([]byte, int, http.Header, error)) ([]byte, int, http.Header, error) {
	return askRetryableGitHubPage(ctx, waits, func(asked context.Context) ([]byte, int, http.Header, bool, error) {
		body, status, header, err := ask(asked)
		return body, status, header, true, err
	})
}

func askRetryableGitHubPage(ctx context.Context, waits pageClock, ask func(context.Context) ([]byte, int, http.Header, bool, error)) ([]byte, int, http.Header, error) {
	meter := historyMeterOf(ctx)
	for attempt := 1; ; attempt++ {
		release, err := takeCallSlot(ctx)
		if err != nil {
			return nil, 0, nil, err
		}
		asked, held := githubreads.Hold(ctx)
		started := time.Now()
		body, status, header, canRetry, err := ask(asked)
		meter.add(time.Since(started))
		release()
		if canRetry && retryGitHubPage(ctx, attempt, status, err) && waits.Sleep(ctx, githubPageBackoff.Ceiling(attempt)) == nil {
			held.Drop()
			continue
		}
		held.Keep()
		if meter != nil && canRetry && ctx.Err() != nil && retryableGitHubPage(attempt, status, err) {
			err = errors.Join(refusedGitHubPage(status, header, body, err), context.Cause(ctx))
		}
		return body, status, header, err
	}
}

func retryGitHubPage(ctx context.Context, attempt, status int, err error) bool {
	return ctx.Err() == nil && retryableGitHubPage(attempt, status, err)
}

func retryableGitHubPage(attempt, status int, err error) bool {
	if attempt >= githubPageAttempts {
		return false
	}
	if err != nil {
		return nettimeout.InChain(err)
	}
	return status == http.StatusBadGateway || status == http.StatusGatewayTimeout
}

func refusedGitHubPage(status int, header http.Header, body []byte, err error) error {
	if err != nil {
		return err
	}
	return githubapp.CheckResponse(status, header, body)
}

func pageAttemptsNote() string {
	return fmt.Sprintf("after %d attempts", githubPageAttempts)
}
