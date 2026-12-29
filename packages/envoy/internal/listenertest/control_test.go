package listenertest_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// AwaitWithin returns an existing matching event, but a context ending during the long poll is
// a false result rather than a test failure. An ordinary Await still returns the same event.
func TestAControlWaitCanCollectMissingEvidenceWithoutFailing(t *testing.T) {
	t.Parallel()
	polling := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("after") == "7" {
			polling <- struct{}{}
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"events":[{"seq":7,"kind":"loop-pass","owned":true}]}`)
	}))
	defer server.Close()
	control := listenertest.NewControl(t, strings.TrimPrefix(server.URL, "http://"))
	match := func(event listenertest.Event) bool { return event.Seq == 7 }
	if event, found := control.AwaitWithin(t, testwait.Context(t), 0, "the loop pass", match); !found || event.Kind != listenertest.EventLoopPass {
		t.Fatalf("matching event = %+v, found %t", event, found)
	}
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-polling:
			cancel()
		case <-ctx.Done():
		}
	}()
	if event, found := control.AwaitWithin(t, ctx, 0, "a missing run exit", func(listenertest.Event) bool { return false }); found || event.Seq != 0 {
		t.Errorf("canceled wait = %+v, found %t; want no event", event, found)
	}
	testwait.Receive(t, "the cancellation observer to return", done)
	if event := control.Await(t, 0, "the existing loop pass after the canceled wait", match); event.Seq != 7 {
		t.Errorf("Await returned %+v", event)
	}
}
