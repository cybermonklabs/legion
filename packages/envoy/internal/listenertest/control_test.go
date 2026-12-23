package listenertest_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testwait"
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

func TestTheContextControlReadsReportsAndCancelsMissingEvidence(t *testing.T) {
	t.Parallel()
	waiting := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/test/census":
			fmt.Fprint(w, `{"served":true,"epoch":4,"record":{"revision":7,"nonce":"ABCDEFGHIJKLMNOPQRSTUVWXYZ"}}`)
		case "/test/recipient-row-observed":
			if r.URL.Query().Get("session_id") != "ses_input" || r.URL.Query().Get("subject") != "notifications.team.input" {
				http.Error(w, "wrong recipient", http.StatusBadRequest)
				return
			}
			fmt.Fprint(w, `{"session_id":"ses_input","known":true,"counted":true}`)
		case "/test/metric-clock":
			if r.Method == http.MethodPost {
				var move map[string]string
				if err := json.NewDecoder(r.Body).Decode(&move); err != nil || move["advance"] != "45s" {
					http.Error(w, "wrong move", http.StatusBadRequest)
					return
				}
			}
			fmt.Fprint(w, `{"now":"2026-12-12T10:00:45Z"}`)
		case "/test/binding-probe":
			w.WriteHeader(http.StatusAccepted)
		case "/test/events":
			if r.URL.Query().Get("after") != "7" {
				fmt.Fprint(w, `{"events":[{"seq":7,"kind":"binding-read-settled","binding":{"result":"positive","generation":"g1","subject":"binding.1"}}]}`)
				return
			}
			waiting <- struct{}{}
			<-r.Context().Done()
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client := listenertest.NewControl(t, strings.TrimPrefix(server.URL, "http://"))
	ctx := testwait.Context(t)
	census, err := client.CensusRecordContext(ctx)
	if err != nil || !census.Served || census.Record == nil || census.Record.Revision != 7 {
		t.Fatalf("census = %+v, %v", census, err)
	}
	row, err := client.RecipientRowObservedContext(ctx, "ses_input", "notifications.team.input")
	if err != nil || !row.Known || row.Counted == nil || !*row.Counted {
		t.Fatalf("row = %+v, %v", row, err)
	}
	if _, err := client.MetricClockContext(ctx); err != nil {
		t.Fatal(err)
	}
	moved, err := client.AdvanceMetricClockContext(ctx, 45*time.Second)
	if err != nil || moved.Now.Format(time.RFC3339) != "2026-12-12T10:00:45Z" {
		t.Fatalf("metric clock = %+v, %v", moved, err)
	}
	if err := client.ProbeBindingContext(ctx); err != nil {
		t.Fatal(err)
	}
	event, err := client.AwaitContext(ctx, 0, func(e listenertest.Event) bool { return e.Kind == listenertest.EventBindingReadSettled })
	if err != nil || event.Binding == nil || event.Binding.Generation != "g1" {
		t.Fatalf("binding read = %+v, %v", event, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-waiting:
			cancel()
		case <-canceled.Done():
		}
	}()
	if _, err := client.AwaitContext(canceled, 7, func(listenertest.Event) bool { return false }); !errors.Is(err, context.Canceled) {
		t.Fatalf("missing report = %v, want cancellation", err)
	}
	refused := listenertest.NewControl(t, strings.TrimPrefix(server.URL, "http://")+"/absent")
	if _, err := refused.CensusRecordContext(ctx); !errors.Is(err, listenertest.ErrNoControl) {
		t.Fatalf("absent control = %v", err)
	}
}
