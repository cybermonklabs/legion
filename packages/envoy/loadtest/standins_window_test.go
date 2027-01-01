package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// A call that its caller left in the warm-up is in the reading at the window's start, so the
// window's difference does not hold it; one that began in the warm-up and is left in the window is
// not, so the difference does.
func TestTheRunReadsWhatTheStandInsServedWhenTheWindowOpens(t *testing.T) {
	t.Parallel()
	arrived := make(chan struct{}, 2)
	handler := countStandIn(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		arrived <- struct{}{}
		<-r.Context().Done()
	}), log.New(io.Discard, "", 0), func(*http.Request) string { return "merge_window" }, "merge_window")
	server := httptest.NewTLSServer(handler)
	defer server.Close()
	client := standInsClient()
	call := func() (leave func()) {
		ctx, cancel := context.WithCancel(context.Background())
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/conflicts", nil)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			if resp, err := client.Do(req); err == nil {
				_ = resp.Body.Close()
			}
		}()
		<-arrived
		return func() { cancel(); <-done }
	}
	abandoned := func(want int64) {
		for deadline := time.Now().Add(10 * time.Second); handler.of("merge_window").calls[standInAbandoned].Load() != want; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("the stand-in did not count %d abandoned calls", want)
			}
		}
	}
	standIns, err := parseStandIns("merge_window=" + server.URL + "/,legion=http://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}

	leaveInWindow := call()
	var waited time.Time
	got := readStandInsServedAt(context.Background(), client, standIns, winStart, func(_ context.Context, at time.Time) bool {
		waited = at
		call()()
		abandoned(1)
		return true
	})
	if !waited.Equal(winStart) {
		t.Errorf("the reading waited for %s, want the window's start", waited)
	}
	var start standInServed
	if err := json.Unmarshal(got["merge_window"], &start); err != nil || !start.Alive || start.Abandoned != 1 {
		t.Errorf("the reading at the window's start is %s (%v), want the warm-up's 1 abandoned call", got["merge_window"], err)
	}
	if string(got["legion"]) != `{"alive":false}` {
		t.Errorf("a stand-in that does not answer reads %s, want it not alive", got["legion"])
	}
	leaveInWindow()
	abandoned(2)
	end := readStandInsServedAt(context.Background(), client, standIns, winStart, func(context.Context, time.Time) bool { return true })
	var after standInServed
	if err := json.Unmarshal(end["merge_window"], &after); err != nil || after.Abandoned-start.Abandoned != 1 {
		t.Errorf("the window's difference is %d abandoned calls (%v), want the 1 that was left in it", after.Abandoned-start.Abandoned, err)
	}
}

func TestStandInsAreKeysAndURLs(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"merge_window", "=http://a:1", "legion=a:1", "legion=http://a:1,"} {
		if got, err := parseStandIns(bad); err == nil {
			t.Errorf("-stand-ins %q gave %v, want a refusal", bad, got)
		}
	}
}
