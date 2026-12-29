package delivery

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"testing/synctest"
	"time"
)

func TestAHistoryDeadlineEndingARetryWaitCutsTheRead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		cause := errors.New("the history timer ended the retry wait")
		stop, expire := context.WithCancelCause(t.Context())
		ctx, done := boundHistoryRead(WithHistoryDeadline(t.Context(), stop, nil), "acme/widgets", 7, "head")
		answered := make(chan error, 1)
		go func() {
			_, _, _, err := askGitHubPage(ctx, historyRetryWait{}, func(context.Context) ([]byte, int, http.Header, error) {
				return nil, http.StatusBadGateway, nil, nil
			})
			answered <- done(err)
		}()
		synctest.Wait()
		expire(cause)
		if err := <-answered; !errors.Is(err, cause) || !historyWasStopped(err) {
			t.Fatalf("the ended history retry wait answered %v, want a cut with its deadline cause", err)
		}
	})
}

func TestARetryableHistoryStatusAtTheDeadlineCutsOnlyAnOwedRetry(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		status, expire int
		cut            bool
	}{
		{"502 on the first try", http.StatusBadGateway, 1, true},
		{"504 on the second try", http.StatusGatewayTimeout, 2, true},
		{"502 on the final try", http.StatusBadGateway, 3, false},
		{"504 on the final try", http.StatusGatewayTimeout, 3, false},
		{"500 is not retried", http.StatusInternalServerError, 1, false},
		{"403 remains a refusal", http.StatusForbidden, 1, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				cause := errors.New("the history timer passed as GitHub answered")
				stop, expire := context.WithCancelCause(t.Context())
				defer expire(nil)
				ctx, done := boundHistoryRead(WithHistoryDeadline(t.Context(), stop, nil), "acme/widgets", 7, "head")
				tries := 0
				_, status, _, err := askGitHubPage(ctx, endedHistoryPageWait{}, func(asked context.Context) ([]byte, int, http.Header, error) {
					tries++
					if tries == row.expire {
						expire(cause)
						<-asked.Done()
					}
					return nil, row.status, nil, nil
				})
				err = done(err)
				if historyWasStopped(err) != row.cut || errors.Is(err, cause) != row.cut {
					t.Errorf("history answered HTTP %d with %v after %d tries; want cut %t with the timer's cause", status, err, tries, row.cut)
				}
				if status != row.status || tries != row.expire {
					t.Errorf("history answered HTTP %d after %d tries, want HTTP %d after %d tries", status, tries, row.status, row.expire)
				}
			})
		})
	}
}

func TestAHistoryDeadlineBetweenRetryChecksStillCutsTheRead(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusBadGateway, http.StatusGatewayTimeout} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			cause := errors.New("the history timer passed after the live-context observation")
			stop, expire := context.WithCancelCause(t.Context())
			defer expire(nil)
			bounded, done := boundHistoryRead(WithHistoryDeadline(t.Context(), stop, nil), "acme/widgets", 7, "head")
			ctx := &historyRetryBoundaryContext{Context: bounded, expire: func() {
				expire(cause)
				<-bounded.Done()
			}}
			tries := 0
			body, gotStatus, _, err := askGitHubPage(ctx, endedHistoryPageWait{}, func(context.Context) ([]byte, int, http.Header, error) {
				tries++
				return []byte("a retryable GitHub response"), status, nil, nil
			})
			err = done(err)
			if !historyWasStopped(err) || !errors.Is(err, cause) {
				t.Errorf("history answered HTTP %d with %v, want a cut with its deadline cause", gotStatus, err)
			}
			if gotStatus != status || tries != 1 || len(body) != 0 {
				t.Errorf("history answered HTTP %d after %d tries with body %q, want HTTP %d after one try with no body", gotStatus, tries, body, status)
			}
		})
	}
}

type historyRetryBoundaryContext struct {
	context.Context
	expire func()
}

func (c *historyRetryBoundaryContext) Err() error {
	err := c.Context.Err()
	if c.expire != nil {
		expire := c.expire
		c.expire = nil
		expire()
	}
	return err
}

type endedHistoryPageWait struct{}

func (endedHistoryPageWait) Sleep(ctx context.Context, _ time.Duration) error {
	return ctx.Err()
}

type historyRetryWait struct{}

func (historyRetryWait) Sleep(ctx context.Context, _ time.Duration) error {
	<-ctx.Done()
	return ctx.Err()
}
