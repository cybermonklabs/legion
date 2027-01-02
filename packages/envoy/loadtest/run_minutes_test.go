package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// TestTheRunsSummaryCountsEachMinutesFailures: a step whose every read the server answers 503
// writes summary.json's minutes, the one minute of its 3 s window, whose 5xx count is every read it
// sent in the window, so a run that wrote no minutes, or none from its requests, fails here.
func TestTheRunsSummaryCountsEachMinutesFailures(t *testing.T) {
	t.Parallel()
	var gets atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			gets.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
		} else {
			w.WriteHeader(http.StatusCreated)
		}
		_, _ = fmt.Fprint(w, `{}`)
	}))
	defer srv.Close()
	mix, err := parseEventMix("comment=1")
	if err != nil {
		t.Fatal(err)
	}
	routes, err := loadRouteMix("")
	if err != nil {
		t.Fatal(err)
	}
	cfg := runConfig{sessions: 8, events: 5, requests: 40, warmup: time.Second, duration: 3 * time.Second,
		human: 0.1, mix: mix, routes: routes, rngSeed: 1, out: t.TempDir(),
		ep: endpoints{dispatch: srv.URL, pg: "postgres://127.0.0.1:1/none?connect_timeout=1"}}
	lg := log.New(io.Discard, "", 0)
	st := newStep(cfg, planFixtureSeed(8), lg, 1)
	p := st.pops[0]
	a := newAPI(srv.URL, "token", 64)
	p.wr = newWriter(a, p.sf, p.loop, 1, lg)
	st.openWindow(time.Now())
	ctx := context.Background()
	eventsDone := st.runEvents(ctx, p)
	var requestsDone <-chan struct{}
	p.reqs, requestsDone = st.runRequests(ctx, a, p)
	<-eventsDone
	<-requestsDone

	ns := &natsSessions{receipts: newCollector[receipt](16), envelopes: envelopeSamples{data: map[string][]byte{}, marked: map[string]bool{}}}
	live := &dashboard{sockets: &liveSockets{}, frames: newCollector[liveFrame](16)}
	pr := &probes{smp: newSampler(cfg.ep), lp: &lockProbe{}, ls: &lockSampler{}, acc: newAcceptSampler(""), xs: &xactSampler{tr: newXactTracker(0)}}
	sum := st.buildSummary(ns, nil, &registrar{}, live, nil, pr, 0)

	if len(sum.Minutes) != 1 {
		t.Fatalf("summary.json holds %d minutes, want the one minute of the 3 s window", len(sum.Minutes))
	}
	fives, requests := 0, 0
	for _, m := range sum.Minutes {
		fives += m.FiveXX
		requests += m.Requests
	}
	in := len(p.reqs.recs.snapshot())
	if in == 0 || fives != in || requests < in {
		t.Errorf("the minutes count %d 5xx answers of %d requests, want each of the window's %d reads a 5xx", fives, requests, in)
	}
}
