//go:build natslive

package service_test

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"google.golang.org/api/option"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marksobject"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heldObject is a Cloud Storage stand-in whose first attributes read of gs://marks-on/stack never
// answers, until its request ends, and whose later reads answer the object found; it notes when the
// first read arrived and when its request ended.
type heldObject struct {
	mu           sync.Mutex
	reads        int
	first, cutAt time.Time
	server       *httptest.Server
}

func newHeldObject(t *testing.T) *heldObject {
	t.Helper()
	h := &heldObject{}
	h.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.reads++
		first := h.reads == 1
		if first {
			h.first = time.Now()
		}
		h.mu.Unlock()
		if first {
			<-r.Context().Done()
			h.mu.Lock()
			h.cutAt = time.Now()
			h.mu.Unlock()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"kind":"storage#object","bucket":"marks-on","name":"stack","generation":"1"}`))
	}))
	t.Cleanup(h.server.Close)
	return h
}

func (h *heldObject) state() (reads int, first, cutAt time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.reads, h.first, h.cutAt
}

// A replica's read of the marks-on object that the storage never answers is cut at
// marksobject.ReadTimeout, and a later read finds the object, so envoy_fanout_marks_on_object reads 1
// while the replica runs on.
func TestAMarksOnReadThatNeverAnswersIsCut(t *testing.T) {
	t.Parallel()
	const setting = "gs://marks-on/stack"
	w := startHoldWorld(t, 1, fanouttest.Options{Marks: true})
	held := newHeldObject(t)
	object, err := marksobject.New(setting, option.WithEndpoint(held.server.URL+"/storage/v1/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatalf("the marks-on object reader: %v", err)
	}
	t.Cleanup(func() { _ = object.Close() })
	opts := markSeriesOptions(w, "replica-a", setting)
	opts.Marks.Object = object
	r := w.run(t, 0, opts, nil)

	for deadline := time.Now().Add(4 * marksobject.ReadTimeout); ; time.Sleep(50 * time.Millisecond) {
		reads, first, cutAt := held.state()
		if !cutAt.IsZero() {
			if took := cutAt.Sub(first); took > marksobject.ReadTimeout+3*time.Second {
				t.Errorf("the read the storage never answered was cut %s after it began, want at ReadTimeout %s", took, marksobject.ReadTimeout)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the read the storage never answered (%d reads) is still open %s after it began, want it cut at ReadTimeout %s", reads, time.Since(first), marksobject.ReadTimeout)
		}
	}
	testwait.Until(t, service.MarksOnObjectSeries+" to read 1 once a later read finds the object", func() (string, bool) {
		_, samples := metricsOf(t, r.Service)
		return samples[service.MarksOnObjectSeries], samples[service.MarksOnObjectSeries] == "1"
	})
}
