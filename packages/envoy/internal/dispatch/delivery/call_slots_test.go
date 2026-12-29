package delivery

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestEachTryOfAPageTakesACallSlot(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		pool := make(chan struct{}, 1)
		ctx := WithCallSlots(t.Context(), pool, 1)
		release := make(chan struct{})
		letGo := sync.OnceFunc(func() { close(release) })
		defer letGo()
		first := make(chan error, 1)
		go func() {
			_, _, _, err := askGitHubPage(ctx, noPageWaits{}, func(context.Context) ([]byte, int, http.Header, error) {
				<-release
				return nil, http.StatusOK, nil, nil
			})
			first <- err
		}()
		synctest.Wait()
		waiting, cancel := context.WithCancel(ctx)
		second := make(chan error, 1)
		var asked atomic.Bool
		go func() {
			_, _, _, err := askGitHubPage(waiting, noPageWaits{}, func(context.Context) ([]byte, int, http.Header, error) {
				asked.Store(true)
				return nil, http.StatusOK, nil, nil
			})
			second <- err
		}()
		synctest.Wait()
		if asked.Load() {
			t.Error("a second page reached GitHub while the first held the only call")
		}
		cancel()
		if err := <-second; !errors.Is(err, context.Canceled) {
			t.Errorf("the canceled slot wait answered %v, want context.Canceled", err)
		}
		letGo()
		if err := <-first; err != nil {
			t.Fatal(err)
		}
		if len(pool) != 0 {
			t.Errorf("the completed calls left %d slots occupied", len(pool))
		}
	})
}

type releasedPageWait struct {
	t     *testing.T
	pool  chan struct{}
	tries *int
}

func (w releasedPageWait) Sleep(context.Context, time.Duration) error {
	if len(w.pool) != 0 {
		w.t.Errorf("retry wait after try %d holds %d pool slots, want none", *w.tries, len(w.pool))
	}
	return nil
}

func TestAPageReleasesBothSlotsBetweenRetries(t *testing.T) {
	t.Parallel()
	pool := make(chan struct{}, 1)
	ctx := WithCallSlots(t.Context(), pool, 1)
	tries := 0
	_, status, _, err := askGitHubPage(ctx, releasedPageWait{t, pool, &tries}, func(context.Context) ([]byte, int, http.Header, error) {
		tries++
		if len(pool) != 1 {
			t.Errorf("try %d holds %d pool slots, want one", tries, len(pool))
		}
		if tries < 3 {
			return nil, http.StatusBadGateway, nil, nil
		}
		return nil, http.StatusOK, nil, nil
	})
	if err != nil || status != http.StatusOK || tries != 3 || len(pool) != 0 {
		t.Fatalf("page answered status=%d error=%v after %d tries with %d held calls", status, err, tries, len(pool))
	}
}

func TestACancelledWaitGivesBackWhatItTook(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                    string
		pool, limit, own, other int
	}{
		{"the pool", 1, 1, 0, 1},
		{"the read cap", 2, 1, 1, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := make(chan struct{}, row.pool)
				read := WithCallSlots(t.Context(), pool, row.limit)
				other := WithCallSlots(t.Context(), pool, row.pool)
				var releases []func()
				for _, held := range []struct {
					ctx   context.Context
					count int
				}{{read, row.own}, {other, row.other}} {
					for range held.count {
						release, err := TakeCallSlot(held.ctx)
						if err != nil {
							t.Fatal(err)
						}
						releases = append(releases, release)
					}
				}
				waiting, cancel := context.WithCancel(read)
				answered := make(chan error, 1)
				go func() {
					release, err := TakeCallSlot(waiting)
					if err == nil {
						release()
					}
					answered <- err
				}()
				synctest.Wait()
				if got, want := len(pool), row.own+row.other; got != want {
					t.Errorf("a waiter used %d process slots while waiting for %s, want %d", got, row.name, want)
				}
				cancel()
				if err := <-answered; !errors.Is(err, context.Canceled) {
					t.Fatalf("wait: %v", err)
				}
				for _, release := range releases {
					release()
				}
				if held := len(read.Value(callSlotsKey{}).(callSlots).limit); held != 0 {
					t.Fatalf("canceled wait leaked %d per-read calls", held)
				}
				release, err := TakeCallSlot(read)
				if err != nil {
					t.Fatal(err)
				}
				release()
				if len(pool) != 0 {
					t.Errorf("canceled wait leaked %d pool calls", len(pool))
				}
			})
		})
	}
	t.Run("a canceled take of a free capacity", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		for range 64 {
			capacity := make(chan struct{}, 1)
			if err := takeCall(ctx, capacity); !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled take: %v", err)
			}
			if len(capacity) != 0 {
				t.Fatal("a canceled take kept its capacity")
			}
		}
	})
}
