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

type historyRetryWait struct{}

func (historyRetryWait) Sleep(ctx context.Context, _ time.Duration) error {
	<-ctx.Done()
	return ctx.Err()
}
