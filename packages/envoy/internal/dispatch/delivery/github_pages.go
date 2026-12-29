package delivery

import (
	"context"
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

// WithCallSlots limits concurrent page attempts on ctx to limit and shares pool with other reads.
// A page gives both slots back before waiting to retry.
func WithCallSlots(ctx context.Context, pool chan struct{}, limit int) context.Context {
	return githubapp.WithPageCallSlot(context.WithValue(ctx, callSlotsKey{}, callSlots{pool: pool, limit: make(chan struct{}, limit)}), TakeCallSlot)
}

// TakeCallSlot takes the read's slot before the shared pool's, until release is called.
// A canceled wait gives back any slot it acquired.
func TakeCallSlot(ctx context.Context) (release func(), err error) {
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
		release, err := TakeCallSlot(ctx)
		if err != nil {
			return nil, 0, nil, err
		}
		asked, held := githubreads.Hold(ctx)
		var started time.Time
		if meter != nil {
			started = time.Now()
		}
		body, status, header, canRetry, err := func() ([]byte, int, http.Header, bool, error) {
			defer release()
			return ask(asked)
		}()
		if meter != nil {
			meter.add(time.Since(started))
		}
		if meter != nil && canRetry && err == nil && ctx.Err() != nil && attempt < githubPageAttempts &&
			(status == http.StatusBadGateway || status == http.StatusGatewayTimeout) {
			held.Keep()
			return nil, status, header, ctx.Err()
		}
		if canRetry && retryGitHubPage(ctx, attempt, status, err) {
			if waitErr := waits.Sleep(ctx, githubPageBackoff.Ceiling(attempt)); waitErr == nil {
				held.Drop()
				continue
			} else if meter != nil {
				held.Keep()
				return nil, status, header, waitErr
			}
		}
		held.Keep()
		return body, status, header, err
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
