//go:build !race

package docs

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/xidwindowtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func xidService(t *testing.T) (*Service, *store.Store, *xidwindowtest.XidTracer) {
	t.Helper()
	return xidServiceOn(t, storetest.Open(t))
}

func xidServiceOn(t *testing.T, database *store.Store) (*Service, *store.Store, *xidwindowtest.XidTracer) {
	t.Helper()
	tracer := xidwindowtest.NewXidTracer()
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, tracer, nil)}
	service := New(xidDeps(traced))
	testcleanup.Add(t, func() {
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	return service, traced, tracer
}

func xidDeps(database *store.Store) Deps {
	return Deps{
		Store:    database,
		Events:   events.NewBroker(),
		Identity: headerIdentity(database),
		Origins:  testOrigins,
		Settle:   time.Hour,
	}
}
