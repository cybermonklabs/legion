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

func askGitHubPage(ctx context.Context, waits pageClock, ask func(context.Context) ([]byte, int, http.Header, error)) ([]byte, int, http.Header, error) {
	return askRetryableGitHubPage(ctx, waits, func(asked context.Context) ([]byte, int, http.Header, bool, error) {
		body, status, header, err := ask(asked)
		return body, status, header, true, err
	})
}

// errCallBudgetSpent is the answer of a page whose next request the call budget of its read
// (callMeter) cannot hold: the request is not sent, and the read stops for the next pass.
var errCallBudgetSpent = errors.New("the pass's GitHub call budget holds no more requests")

type callMeterKey struct{}

// withCallMeter is ctx charging meter with every request its reads send to GitHub, each try of a
// page a request (askRetryableGitHubPage). An installation's lookup and its token's mint are the
// App's own requests and charge nothing.
func withCallMeter(ctx context.Context, meter *callMeter) context.Context {
	return context.WithValue(ctx, callMeterKey{}, meter)
}

// chargeGitHubCall charges ctx's meter, where it carries one, with one request before it is sent,
// and answers errCallBudgetSpent where the meter's budget cannot hold it.
func chargeGitHubCall(ctx context.Context) error {
	if meter, ok := ctx.Value(callMeterKey{}).(*callMeter); ok && meter != nil && !meter.charge() {
		return errCallBudgetSpent
	}
	return nil
}

func askRetryableGitHubPage(ctx context.Context, waits pageClock, ask func(context.Context) ([]byte, int, http.Header, bool, error)) ([]byte, int, http.Header, error) {
	for attempt := 1; ; attempt++ {
		if err := chargeGitHubCall(ctx); err != nil {
			return nil, 0, nil, err
		}
		asked, held := githubreads.Hold(ctx)
		body, status, header, canRetry, err := ask(asked)
		if canRetry && retryGitHubPage(ctx, attempt, status, err) && waits.Sleep(ctx, githubPageBackoff.Ceiling(attempt)) == nil {
			held.Drop()
			continue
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
