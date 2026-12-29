package delivery

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
)

func TestHistoryDeadlineLeavesOtherCallsAndDatabaseContextAlive(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fake := clocktest.New(time.Now())
		cause := errors.New("the history timer passed")
		stop, cancel := fake.WithTimeoutCause(t.Context(), 40*time.Second, cause)
		defer cancel()
		ctx := WithHistoryDeadline(t.Context(), stop, nil)
		history, done := boundHistoryRead(ctx, "acme/widgets", 7, "head")
		fake.Advance(39 * time.Second)
		if history.Err() != nil {
			t.Fatalf("history stopped before forty seconds: %v", history.Err())
		}
		fake.Advance(time.Second)
		synctest.Wait()
		if err := done(history.Err()); !errors.Is(err, cause) {
			t.Fatalf("history answered %v, want the history timer's cause", err)
		}
		if ctx.Err() != nil {
			t.Fatalf("history timer canceled the database context: %v", ctx.Err())
		}
		_, status, _, err := askGitHubPage(ctx, noPageWaits{}, func(asked context.Context) ([]byte, int, http.Header, error) {
			return nil, http.StatusOK, nil, asked.Err()
		})
		if err != nil || status != http.StatusOK {
			t.Fatalf("non-history page after the history deadline: status=%d error=%v", status, err)
		}
	})
}
