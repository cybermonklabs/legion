package api

import (
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAStartRaiseThatNeverSucceedsHoldsNoShutdown(t *testing.T) {
	t.Parallel()
	f := newVisibilityFieldsFixture(t)
	f.project(t, "AA")
	f.project(t, "PRIV")
	setVisibilityRevision(t, f.database, "AA", math.MaxInt64)
	options := visibilityFieldsOptions(t, f.issuer, metrics.New())
	options.store = f.database
	options.floorUnwaited = true
	handler, _, served, stop := newStoppableTestServer(t, options)

	target := "/api/v2/projects/PRIV/access/persons/" + accessFull
	keyed := newDispatchRequest(t, http.MethodPut, target, nil, accessOwner)
	keyed.Header.Set("Idempotency-Key", "a-start-raise-that-never-succeeds")
	writes := []struct {
		name     string
		answered <-chan *httptest.ResponseRecorder
	}{
		{"the write with an Idempotency-Key", startResultRequest(handler, keyed)},
		{"the write with none", startResultRequest(handler, newDispatchRequest(t, http.MethodPut, target, nil, accessOwner))},
	}
	testwait.Span(t, time.Second, "AA's revision at the bigint ceiling makes each pass of the server's start raise fail on AA, "+
		"so both writes wait on the raise inside the server's own process, whose wait the test reads no state of")
	for _, write := range writes {
		select {
		case response := <-write.answered:
			t.Fatalf("%s answered %d %.400s before the server's stop, want it to wait on the start raise, which never succeeds",
				write.name, response.Code, response.Body.String())
		default:
		}
	}

	stopped := make(chan struct{})
	go func() {
		stop()
		close(stopped)
	}()
	if _, ok := testwait.Within(stopped, 30*time.Second); !ok {
		t.Fatalf("the server's stop has not returned 30 seconds after it began, want a start raise that ends unfinished to release every write waiting on it")
	}
	refused := httptest.NewRecorder()
	served.writeHandlerError(refused, newDispatchRequest(t, http.MethodPut, target, nil, accessOwner), access.ErrStartRaiseEnded)
	wantCode, _ := refusalOf(t, refused)
	for _, write := range writes {
		response, ok := testwait.Within(write.answered, 30*time.Second)
		if !ok {
			t.Errorf("%s has not answered 30 seconds after the server's stop, want the end of the start raise to release it", write.name)
			continue
		}
		if code, _ := refusalOf(t, response); response.Code != refused.Code || code != wantCode {
			t.Errorf("%s answered %d %.400s after the server's stop, want %d %s, the refusal of a start raise that ended unfinished",
				write.name, response.Code, response.Body.String(), refused.Code, wantCode)
		}
	}
}
