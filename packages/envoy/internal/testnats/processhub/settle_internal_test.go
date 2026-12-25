package processhub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// The hub's settle check reads each member's /routez as nats-server serves it, and counts a peer
// as routed only over a pool connection: the system account's pinned connection ("account":
// "$SYS") stays up while every pool connection between two members is down, and the pool's next
// registration, the first again, clears each one's record of the other. Each row serves three
// members' /routez from stand-in monitors through the hub's own reader, each monitor stamping its
// connections when it serves them: pool connections of three per peer stand a few seconds unless a
// row says otherwise.
func TestTheHubsSettleCheckCountsOnlyAPoolConnectionAsARouteToAPeer(t *testing.T) {
	t.Parallel()
	route := func(rid int, peer, account string, started time.Time) map[string]any {
		r := map[string]any{"rid": rid, "remote_name": peer, "start": started.UTC().Format(time.RFC3339Nano)}
		if account != "" {
			r["account"] = account
		}
		return r
	}
	pool := func(peer string, started time.Time, pinned int, rids ...int) []map[string]any {
		routes := []map[string]any{route(pinned, peer, "$SYS", started)}
		for _, rid := range rids {
			routes = append(routes, route(rid, peer, "", started))
		}
		return routes
	}
	full := func(old time.Time) map[string][]map[string]any {
		return map[string][]map[string]any{
			"n1": append(pool("n2", old, 8, 31, 32, 33), pool("n3", old, 19, 16, 17, 18)...),
			"n2": append(pool("n1", old, 8, 29, 30, 31), pool("n3", old, 19, 16, 17, 18)...),
			"n3": append(pool("n1", old, 11, 8, 9, 10), pool("n2", old, 15, 12, 13, 14)...),
		}
	}
	for _, row := range []struct {
		name    string
		members func(now time.Time) map[string][]map[string]any
		want    string
	}{
		{"a full pool between every two members", func(now time.Time) map[string][]map[string]any {
			return full(now.Add(-3 * time.Second))
		}, ""},
		{"one pool connection between every two members", func(now time.Time) map[string][]map[string]any {
			members := full(now.Add(-3 * time.Second))
			members["n1"] = append(pool("n2", now.Add(-3*time.Second), 8, 31), pool("n3", now.Add(-3*time.Second), 19, 16)...)
			members["n2"] = append(pool("n1", now.Add(-3*time.Second), 8, 29), pool("n3", now.Add(-3*time.Second), 19, 16)...)
			return members
		}, ""},
		{"two members that reach each other only over the system connection, each with a full pool to the third", func(now time.Time) map[string][]map[string]any {
			old := now.Add(-3 * time.Second)
			members := full(old)
			members["n1"] = append(pool("n2", old, 8), pool("n3", old, 19, 16, 17, 18)...)
			members["n2"] = append(pool("n1", old, 8), pool("n3", old, 19, 16, 17, 18)...)
			return members
		}, "member n1 has no pool route to member n2"},
		{"a full pool with one connection younger than the settle time", func(now time.Time) map[string][]map[string]any {
			members := full(now.Add(-3 * time.Second))
			members["n3"][1] = route(8, "n1", "", now.Add(time.Hour))
			return members
		}, "member n3's route 8 to n1 started"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			set, err := standInSettle(t, row.members)
			switch {
			case row.want != "" && (err == nil || !strings.Contains(err.Error(), row.want)):
				t.Fatalf("the settle check answered %q, %v; want a refusal naming %q", set, err, row.want)
			case row.want == "" && err != nil:
				t.Fatalf("the settle check refused: %v", err)
			}
		})
	}
}

// The hub's ElectionBound bounds the wait for the first meta leader, its /jsz reads included: a
// member's monitor that takes a read and never answers it ends the wait at the bound, and the start
// goes afresh, as a start whose members elect none does. It fails where a read outlives the bound.
func TestTheElectionBoundEndsAMonitorReadThatNeverAnswers(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	monitor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(monitor.Close)
	h := &Hub{http: &http.Client{Transport: &http.Transport{}}, ctx: testwait.Context(t), electionBound: 300 * time.Millisecond,
		Monitors: []string{monitor.URL, monitor.URL, monitor.URL}}
	t.Cleanup(h.http.CloseIdleConnections)
	var elected bool
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		elected = h.elected(t, false)
	}()
	t.Cleanup(func() {
		close(release)
		<-finished
	})
	const slack = 2 * time.Second
	select {
	case <-finished:
	case <-time.After(h.electionBound + slack):
		t.Fatalf("the wait for the first meta leader still ran %s after it began, past its bound of %s, on /jsz reads that never answer", h.electionBound+slack, h.electionBound)
	}
	if elected {
		t.Fatalf("the wait answered a meta leader from monitors that never answered")
	}
}

func standInSettle(t *testing.T, members func(now time.Time) map[string][]map[string]any) (string, error) {
	t.Helper()
	h := &Hub{http: &http.Client{Transport: &http.Transport{}}, ctx: testwait.Context(t)}
	t.Cleanup(h.http.CloseIdleConnections)
	for _, name := range []string{"n1", "n2", "n3"} {
		monitor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/routez" {
				http.NotFound(w, r)
				return
			}
			body, err := json.Marshal(map[string]any{"routes": members(time.Now())[name]})
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			_, _ = w.Write(body)
		}))
		t.Cleanup(monitor.Close)
		h.Monitors = append(h.Monitors, monitor.URL)
	}
	return h.settledRoutes()
}
