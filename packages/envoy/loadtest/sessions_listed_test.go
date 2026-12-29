package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestTheListedSessionsAreTheFewestThatDispatchListed(t *testing.T) {
	t.Parallel()
	answers := []string{`[{"session_id":"a"},{"session_id":"b"},{"session_id":"c"}]`, "", `[{"session_id":"a"}]`, `[{"session_id":"a"},{"session_id":"b"}]`}
	var asked atomic.Int64
	ctx, cancel := context.WithCancel(t.Context())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != listedSessionsPath || r.Header.Get("Authorization") != "Bearer shared" {
			t.Errorf("the watch asked %s with %q", r.URL, r.Header.Get("Authorization"))
		}
		n := int(asked.Add(1)) - 1
		if n >= len(answers) {
			cancel()
			return
		}
		if answers[n] == "" {
			http.Error(w, "refilling", http.StatusServiceUnavailable)
			return
		}
		_, _ = fmt.Fprint(w, answers[n])
	}))
	t.Cleanup(server.Close)
	got := watchListedSessions(ctx, &api{base: server.URL, token: "shared", client: server.Client()}, time.Millisecond)
	if got.Reads != 4 || got.Failed != 1 || got.Lowest == nil || *got.Lowest != 1 || !strings.Contains(got.LastError, "503") {
		t.Errorf("the watch kept %+v, want 4 reads, 1 failed with 503, the fewest 1", got)
	}
}

func TestARunThatRegistersFewerSessionsIsJudgedOnWhatDispatchLists(t *testing.T) {
	t.Parallel()
	at := winStart
	run := func(listed *listedSessions, active int64, registered int) (live, sessions, share measure) {
		t.Helper()
		sum := summary{Mix: &mixRecord{Sessions: 26_800, Registered: registered}, Sessions: sessionsSummary{ActiveAtWindowEnd: new(active), Listed: listed}}
		ms := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: map[string]float64{}}, Floors: floorsTenfold,
			Load: loadFactsOf(metaFile{}, sum, mixDocument{}, winStart, winStart.Add(time.Hour))})
		for _, m := range ms {
			if m.ID == measureLoadSessionsScheduled {
				t.Errorf("the run is held to the schedule of all its sessions: %+v", m)
			}
		}
		return measureByID(t, ms, measureLoadLiveSessions), measureByID(t, ms, measureLoadRegistered), measureByID(t, ms, measureLoadRegisteredShare)
	}
	full := &listedSessions{Path: listedSessionsPath, Reads: 60, Lowest: new(int64(22_890)), LowestAt: &at}
	for _, c := range []struct {
		name       string
		listed     *listedSessions
		active     int64
		registered int
		want       [3]measureState
	}{
		{"as planned", full, 2_289, 2_289, [3]measureState{measurePass, measurePass, measurePass}},
		{"an empty list", &listedSessions{Path: listedSessionsPath, Reads: 60, Lowest: new(int64(0)), LowestAt: &at}, 2_289, 2_289, [3]measureState{measureFail, measurePass, measurePass}},
		{"no list answered", &listedSessions{Path: listedSessionsPath, Reads: 60, Failed: 60, LastError: "503"}, 2_289, 2_289, [3]measureState{measureUnmeasured, measurePass, measurePass}},
		{"no reading", nil, 2_289, 2_289, [3]measureState{measureUnmeasured, measurePass, measurePass}},
		{"a tenth of the registered lost", full, 2_400, 2_679, [3]measureState{measurePass, measurePass, measureFail}},
		{"too few registered", full, 2_000, 2_000, [3]measureState{measurePass, measureFail, measurePass}},
	} {
		live, sessions, share := run(c.listed, c.active, c.registered)
		if got := [3]measureState{live.State, sessions.State, share.State}; got != c.want {
			t.Errorf("%s: the lines are %v, want %v (%s; %s)", c.name, got, c.want, live.Reason, sessions.Reason)
		}
	}
}

