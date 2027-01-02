package main

import (
	"context"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

const burstTestSearch = "GET /api/v1/search"

// burstTestRun sends the mix for a warm-up of 40 s and a window of 10 s and gives each request's time after
// the load's start, the searches apart from the rest.
func burstTestRun(t *testing.T, burst string) (searches, others map[string]int, rec *mixRecord, from time.Time) {
	t.Helper()
	const warmup, window = 40 * time.Second, 10 * time.Second
	s := mixTestSetup(t, mixReplayOptions{rate: 10})
	if burst != "" {
		b, err := parseSearchBurst(burst, warmup)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.takeSearchBurst(b); err != nil {
			t.Fatal(err)
		}
	}
	searches, others = map[string]int{}, map[string]int{}
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		from = time.Now()
		a := &api{base: "http://dispatch.example", client: &http.Client{Transport: apiTestTransport(func(r *http.Request) (*http.Response, error) {
			httptrace.ContextClientTrace(r.Context()).WroteRequest(httptrace.WroteRequestInfo{})
			mu.Lock()
			defer mu.Unlock()
			if at := time.Since(from).String(); r.Method+" "+r.URL.Path == burstTestSearch {
				searches[at]++
			} else {
				others[at+" "+r.Method]++
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`[]`))}, nil
		})}}
		st := &step{cfg: runConfig{rngSeed: s.opt.rngSeed}, lg: newLogger("test", io.Discard), ids: s.sessionIDs(), nonce: 9502}
		st.mix = newMixRun(s, st.lg)
		st.start = from
		st.winStart, st.winEnd = from.Add(warmup), from.Add(warmup+window)
		load, done := st.runMix(context.Background(), a, &population{requestStream: requestStream})
		<-done
		rec = st.mix.record(load.recs.snapshot(), nil, nil, mixSocketCounts{})
	})
	return searches, others, rec, from
}

// TestTheSearchBurstRaisesTheSearchesAloneAndOnlyInItsTime: for the burst's 20 s inside the warm-up the
// searches come at its rate, each other request goes at the time it goes at without the burst, and so does
// each search outside those 20 s, the window's with them.
func TestTheSearchBurstRaisesTheSearchesAloneAndOnlyInItsTime(t *testing.T) {
	t.Parallel()
	const perSecond, at, length = 30.0, 10 * time.Second, 20 * time.Second
	plain, plainOthers, without, _ := burstTestRun(t, "")
	searches, others, with, from := burstTestRun(t, "30@10s/20s")
	if len(plainOthers) == 0 || !maps.Equal(others, plainOthers) {
		t.Errorf("the burst changes the other requests' times: %d of them with it, %d without", len(others), len(plainOthers))
	}
	in, added := 0, 0
	for text, n := range searches {
		offset, err := time.ParseDuration(text)
		if err != nil {
			t.Fatal(err)
		}
		if offset >= at && offset < at+length {
			in += n
			added += n - plain[text]
		} else if n != plain[text] {
			t.Errorf("%d searches %s after the load's start, outside the burst, want the %d of the run without it", n, text, plain[text])
		}
	}
	for text, n := range plain {
		if searches[text] < n {
			t.Errorf("the run with the burst lost a search %s after the load's start", text)
		}
	}
	if want := perSecond * length.Seconds(); math.Abs(float64(in)-want) > 4*math.Sqrt(want) {
		t.Errorf("%d searches in the burst's %s, want about %g", in, length, want)
	}
	if without.SearchBurst != nil {
		t.Errorf("a run without a burst records %+v", without.SearchBurst)
	}
	b := with.SearchBurst
	if b == nil {
		t.Fatal("the record names no burst")
	}
	own := 0.0
	for i, e := range with.Entries {
		if e.Offered != without.Entries[i].Offered {
			t.Errorf("the window offers %d of %s with the burst and %d without", e.Offered, e.Name, without.Entries[i].Offered)
		}
		if strings.HasPrefix(e.Name, burstTestSearch) {
			own += e.PerSecond
		}
	}
	if b.PerSecond != perSecond || math.Abs(b.MixPerSecond-own) > 1e-9 || own == 0 || !b.From.Equal(from.Add(at)) || !b.To.Equal(from.Add(at+length)) ||
		b.Added != int64(added) || b.Sent != b.Added {
		t.Errorf("the record is %+v, want 30/s over the mix's %g/s from %s for %s, with %d added and sent", *b, own, from.Add(at), length, added)
	}
}

func TestASearchBurstThatCannotBeSentIsRefused(t *testing.T) {
	t.Parallel()
	const warmup = 30 * time.Minute
	for _, text := range []string{"", "45", "45@15m", "@15m/2m", "45@/2m", "45@15m/", "x@15m/2m", "0@15m/2m", "-45@15m/2m", "NaN@15m/2m", "Inf@15m/2m", "45@-1m/2m", "45@15m/0s", "45@15/2", "45@15m/2m/2m"} {
		if b, err := parseSearchBurst(text, warmup); err == nil || !strings.Contains(err.Error(), "-search-burst") || !strings.Contains(err.Error(), searchBurstForm) {
			t.Errorf("-search-burst %q gives %+v and %v, want the form named", text, b, err)
		}
	}
	if _, err := parseSearchBurst("45@29m/2m", warmup); err == nil || !strings.Contains(err.Error(), "the warm-up can end after 30m0s") {
		t.Errorf("a burst that ends in the window gives %v, want it refused", err)
	}
	last, err := parseSearchBurst("45.5@28m/2m", warmup)
	if err != nil || *last != (searchBurst{PerSecond: 45.5, At: 28 * time.Minute, Duration: 2 * time.Minute}) {
		t.Errorf("a burst that ends with the warm-up gives %+v and %v", last, err)
	}
	for name, o := range map[string]mixReplayOptions{"the mix's own rate is above it": {rate: 1000}, "the mix has no search": {only: "GET /api/v1/issues/{key}/events"}} {
		if err := mixTestSetup(t, o).takeSearchBurst(last); err == nil || !strings.Contains(err.Error(), "the mix itself sends") {
			t.Errorf("%s, and the burst gives %v, want it refused", name, err)
		}
	}
	for _, args := range [][]string{{"-source", sourceRequests}, {"-source", sourceMix, "-warmup-from-file", "from"}} {
		args = append(args, "-search-burst", "45@15m/2m")
		if err := runLoad(args); err == nil || !strings.Contains(err.Error(), "-search-burst applies only to -source mix") {
			t.Errorf("run %s gives %v, want the burst refused", fmt.Sprint(args), err)
		}
	}
}
