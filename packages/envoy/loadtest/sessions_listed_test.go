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

func TestTheWatchKeepsTheFewestAndTheMostSessionsThatDispatchListed(t *testing.T) {
	t.Parallel()
	answers := []string{`[{"session_id":"a"},{"session_id":"b"}]`, "", `[{"session_id":"a"}]`, `[{"session_id":"a"},{"session_id":"b"},{"session_id":"c"}]`}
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
	if got.Reads != 4 || got.Failed != 1 || got.Lowest == nil || *got.Lowest != 1 || *got.Highest != 3 || !strings.Contains(got.LastError, "503") {
		t.Errorf("the watch kept %+v, want 4 reads, 1 failed with 503, the fewest 1 and the most 3", got)
	}
}

func TestARunThatRegistersFewerSessionsIsJudgedOnWhatDispatchLists(t *testing.T) {
	t.Parallel()
	listed := func(lowest, highest int64) *listedSessions {
		at := winStart
		return &listedSessions{Path: listedSessionsPath, Reads: 60, Lowest: &lowest, LowestAt: &at, Highest: &highest}
	}
	ids := []string{measureLoadLiveSessions, measureLoadSessionsOff, measureLoadRegistered, measureLoadRegisteredOff}
	const pass, fail, unread = measurePass, measureFail, measureUnmeasured
	for _, c := range []struct {
		name     string
		listed   *listedSessions
		active   int64
		sessions int
		want     []measureState
	}{
		{"as planned", listed(22_890, 22_890), 2_289, 22_890, []measureState{pass, pass, pass, pass}},
		{"the most that 5% takes", listed(22_890, 24_034), 2_403, 22_890, []measureState{pass, pass, pass, pass}},
		{"one session more than 5% takes", listed(22_890, 24_035), 2_404, 22_890, []measureState{pass, fail, pass, fail}},
		{"one session under each floor", listed(22_889, 22_890), 2_288, 22_890, []measureState{fail, pass, fail, pass}},
		{"more than 5% under each schedule", listed(21_745, 22_890), 2_174, 22_890, []measureState{fail, fail, fail, fail}},
		{"a run that schedules more and lists them all", listed(26_781, 26_781), 2_289, 26_781, []measureState{pass, fail, pass, pass}},
		{"an empty list", listed(0, 0), 2_289, 22_890, []measureState{fail, fail, pass, pass}},
		{"no list answered", &listedSessions{Path: listedSessionsPath, Reads: 60, Failed: 60, LastError: "503"}, 2_289, 22_890, []measureState{unread, unread, pass, pass}},
		{"no reading", nil, 2_289, 22_890, []measureState{unread, unread, pass, pass}},
	} {
		sum := summary{Mix: &mixRecord{Sessions: c.sessions, Registered: 2_289}, Sessions: sessionsSummary{ActiveAtWindowEnd: new(c.active), Listed: c.listed}}
		ms := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: map[string]float64{}}, Floors: floorsTenfold,
			Load: loadFactsOf(metaFile{}, sum, mixDocument{}, winStart, winStart.Add(time.Hour))})
		if hasMeasure(ms, measureLoadSessionsScheduled) {
			t.Errorf("%s: the listener's sessions are held to the schedule of all the run's sessions", c.name)
		}
		for i, id := range ids {
			if m := measureByID(t, ms, id); m.State != c.want[i] || !m.Gated {
				t.Errorf("%s: %s is %+v, want it gated and %s", c.name, id, m, c.want[i])
			}
		}
	}
}
