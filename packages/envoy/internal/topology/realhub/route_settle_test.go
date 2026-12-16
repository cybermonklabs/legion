package realhub_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The hub's settle check reads each member's /routez as nats-server serves it, and counts a peer
// as routed only over a pool connection: the system account's pinned connection ("account":
// "$SYS") stays up while every pool connection between two members is down, and the pool's next
// registration, the first again, clears each one's record of the other. Each row serves three
// members' /routez from stand-in monitors through the hub's own reader, with its connections
// stamped just before the check: pool connections of three per peer stand a few seconds unless a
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
	// pool is a member's pool connections to peer, one per rid, and its pinned system connection.
	pool := func(peer string, started time.Time, pinned int, rids ...int) []map[string]any {
		routes := []map[string]any{route(pinned, peer, "$SYS", started)}
		for _, rid := range rids {
			routes = append(routes, route(rid, peer, "", started))
		}
		return routes
	}
	// full is three members, each with a full pool to each peer.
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
			members["n3"][1] = route(8, "n1", "", now.Add(-time.Second))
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

// standInSettle is the hub's settle check, through the hub's own reader, over members n1, n2 and
// n3 whose stand-in monitors serve the routes members makes, at /routez in nats-server's field
// names. members is called once the monitors are up, just before the check, so a route's age is
// the one the row gives it.
func standInSettle(t *testing.T, members func(now time.Time) map[string][]map[string]any) (string, error) {
	t.Helper()
	h := &hub{http: &http.Client{Transport: &http.Transport{}, Timeout: 2 * time.Second}}
	t.Cleanup(h.http.CloseIdleConnections)
	bodies := make([][]byte, 3)
	for i := range bodies {
		monitor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/routez" {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(bodies[i])
		}))
		t.Cleanup(monitor.Close)
		h.monitors = append(h.monitors, monitor.URL)
	}
	routes := members(time.Now())
	for i, name := range []string{"n1", "n2", "n3"} {
		body, err := json.Marshal(map[string]any{"routes": routes[name]})
		if err != nil {
			t.Fatal(err)
		}
		bodies[i] = body
	}
	return h.settledRoutes()
}
