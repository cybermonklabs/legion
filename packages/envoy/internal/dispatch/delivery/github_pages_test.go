package delivery

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestACallWaitingOnItsReadsCapHoldsNoSlotOfThePool(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		pool := make(chan struct{}, 2)
		ctx := WithCallSlots(context.Background(), pool, 1)
		release, err := TakeCallSlot(ctx)
		if err != nil {
			t.Fatalf("take the read's first call slot: %v", err)
		}
		taken := make(chan func(), 1)
		go func() {
			next, err := TakeCallSlot(ctx)
			if err != nil {
				next = func() {}
			}
			taken <- next
		}()
		synctest.Wait()
		if held := len(pool); held != 1 {
			t.Errorf("the pool holds %d slots while a second call of a read at its cap of one waits, want the first call's one", held)
		}
		release()
		next := <-taken
		if held := len(pool); held != 1 {
			t.Errorf("the pool holds %d slots once the second call takes the slot the first let go, want 1", held)
		}
		next()
		if held := len(pool); held != 0 {
			t.Errorf("the pool holds %d slots once both calls ended, want none", held)
		}
	})
}

type slotsAtEachWait struct {
	pool, limit chan struct{}
	held        [][2]int
}

func (w *slotsAtEachWait) Sleep(context.Context, time.Duration) error {
	w.held = append(w.held, [2]int{len(w.pool), len(w.limit)})
	return nil
}

func TestAPageWaitingToTryAgainHoldsNoSlot(t *testing.T) {
	t.Parallel()
	pool := make(chan struct{}, 2)
	ctx := WithCallSlots(t.Context(), pool, 2)
	slots, _ := ctx.Value(callSlotsKey{}).(callSlots)
	waits := &slotsAtEachWait{pool: pool, limit: slots.limit}
	asked := 0
	_, status, _, err := askGitHubPage(ctx, waits, func(context.Context) ([]byte, int, http.Header, error) {
		asked++
		if asked == 1 {
			return nil, http.StatusBadGateway, nil, nil
		}
		return []byte(`[]`), http.StatusOK, nil, nil
	})
	if err != nil || status != http.StatusOK || asked != 2 {
		t.Fatalf("a page GitHub answers 502 and then 200 answers %d, %v after %d asks, want 200 after 2", status, err, asked)
	}
	if !slices.Equal(waits.held, [][2]int{{0, 0}}) {
		t.Errorf("the page held %v slots of the pool and of its read's cap at each wait to try again, want none of either", waits.held)
	}
	if len(pool) != 0 || len(slots.limit) != 0 {
		t.Errorf("the page holds %d slots of the pool and %d of its read's cap once it answered, want none", len(pool), len(slots.limit))
	}
}

type stoppingWaits struct {
	stop func()
}

func (w stoppingWaits) Sleep(ctx context.Context, _ time.Duration) error {
	w.stop()
	<-ctx.Done()
	return ctx.Err()
}

func TestADeadlineThatEndsAWaitToTryAgainCutsThePageRead(t *testing.T) {
	t.Parallel()
	errDeadline := errors.New("test GitHub deadline")
	stop, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	ctx := WithGitHubDeadline(t.Context(), stop)
	_, status, _, err := askGitHubPage(ctx, stoppingWaits{stop: func() { cancel(errDeadline) }}, func(context.Context) ([]byte, int, http.Header, error) {
		return nil, http.StatusBadGateway, nil, nil
	})
	if !CutByGitHubDeadline(ctx, err) || !errors.Is(err, errDeadline) {
		t.Errorf("a page whose wait to try again after HTTP %d the deadline ended answers %v, want a cut by the deadline", status, err)
	}
}

type endedWaits struct{}

func (endedWaits) Sleep(ctx context.Context, _ time.Duration) error {
	return ctx.Err()
}

func TestA502AnsweredAsTheDeadlinePassesCutsThePageRead(t *testing.T) {
	t.Parallel()
	errDeadline := errors.New("test GitHub deadline")
	stop, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	ctx := WithGitHubDeadline(t.Context(), stop)
	_, status, _, err := askGitHubPage(ctx, endedWaits{}, func(asked context.Context) ([]byte, int, http.Header, error) {
		cancel(errDeadline)
		<-asked.Done()
		return nil, http.StatusBadGateway, nil, nil
	})
	if !CutByGitHubDeadline(ctx, err) || !errors.Is(err, errDeadline) {
		t.Errorf("a page GitHub answered HTTP %d as the deadline passed answers %v, want a cut by the deadline", status, err)
	}
}
