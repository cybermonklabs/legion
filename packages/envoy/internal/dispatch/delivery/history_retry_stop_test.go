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

type endedHistoryPageWait struct{}

func (endedHistoryPageWait) Sleep(ctx context.Context, _ time.Duration) error {
	return ctx.Err()
}

type historyRetryWait struct{}

func (historyRetryWait) Sleep(ctx context.Context, _ time.Duration) error {
	<-ctx.Done()
	return ctx.Err()
}
