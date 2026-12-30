//go:build testhooks

package docs

import (
	"context"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type heldService struct{}

func stoppedService(t *testing.T) *Service {
	t.Helper()
	database := storetest.Open(t)
	service := New(Deps{Store: database, Events: events.NewBroker(), Identity: headerIdentity(database), Origins: testOrigins, Settle: time.Hour})
	if err := service.Shutdown(context.Background()); err != nil {
		t.Fatalf("shut the service down: %v", err)
	}
	return service
}

func TestControlAWatchEntryHoldsItsService(t *testing.T) {
	service := stoppedService(t)
	ctx := context.WithValue(context.Background(), heldService{}, service)
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	conn := tx.Conn().PgConn()
	if _, err := tx.Exec(ctx, "select 1"); err != nil {
		t.Fatalf("select: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll back: %v", err)
	}
	store.PlantWatchEntryForTest(conn)
}

func TestControlAStoppedTimerHoldsItsService(t *testing.T) {
	service := stoppedService(t)
	procs := runtime.GOMAXPROCS(0)
	timers := make([]*time.Timer, procs)
	var armed, left sync.WaitGroup
	armed.Add(procs)
	for i := range timers {
		left.Go(func() {
			timers[i] = time.AfterFunc(time.Hour, func() { runtime.KeepAlive(service) })
			armed.Done()
			for start := time.Now(); time.Since(start) < 50*time.Millisecond; {
			}
			armed.Wait()
		})
	}
	left.Wait()
	time.Sleep(200 * time.Millisecond)
	for _, timer := range timers {
		timer.Stop()
	}
}
