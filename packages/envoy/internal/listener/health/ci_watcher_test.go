package health

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"
	"unsafe"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testwait"
)

func routeAnswer(t *testing.T, handler http.HandlerFunc, req *http.Request) <-chan *httptest.ResponseRecorder {
	t.Helper()
	ctx := testwait.Context(t)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req.WithContext(ctx))
		if !testwait.PastGiveUp(ctx) {
			answered <- recorder
		}
	}()
	return answered
}

type heldScanKV struct {
	jetstream.KeyValue
	release <-chan struct{}
}

func (kv heldScanKV) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	watcher, err := kv.KeyValue.Watch(ctx, keys, opts...)
	if err != nil {
		return nil, err
	}
	held := &heldScanWatcher{KeyWatcher: watcher, updates: make(chan jetstream.KeyValueEntry)}
	go func() {
		defer close(held.updates)
		scanning := true
		for entry := range watcher.Updates() {
			if entry == nil && scanning {
				scanning = false
				<-kv.release
			}
			held.updates <- entry
		}
	}()
	return held, nil
}

type heldScanWatcher struct {
	jetstream.KeyWatcher
	updates chan jetstream.KeyValueEntry
}

func (w *heldScanWatcher) Updates() <-chan jetstream.KeyValueEntry { return w.updates }

func replaceCIWatcher(t *testing.T, ci *cistore.Store, wrap func(jetstream.KeyValue) jetstream.KeyValue, options ...kvwatch.Option) *kvwatch.Watcher {
	t.Helper()
	slotField := reflect.ValueOf(ci).Elem().FieldByName("watcher")
	slot := reflect.NewAt(slotField.Type(), unsafe.Pointer(slotField.UnsafeAddr())).Elem()
	old := slot.Interface().(*kvwatch.Watcher)
	cacheField := reflect.ValueOf(old).Elem().FieldByName("cache")
	cache := reflect.NewAt(cacheField.Type(), unsafe.Pointer(cacheField.UnsafeAddr())).Elem().Interface().(kvwatch.Cache)
	old.End(testwait.Context(t))
	replacement := kvwatch.New("cistore", bus.NewKeyValue(old.KV().Legacy(), wrap(old.KV().WatchHandle()), old.KV().Streams()), cache, options...)
	slot.Set(reflect.ValueOf(replacement))
	replacement.Start()
	return replacement
}

const staleBound = 2 * time.Minute
