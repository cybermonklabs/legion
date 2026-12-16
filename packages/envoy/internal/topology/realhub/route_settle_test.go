package realhub_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The hub's settle check reads each member's /routez as nats-server serves it and counts a peer
// reached only over a pool connection. Each row serves three members' /routez from a stand-in
// monitor, every connection started a minute ago: with n1's only connection to n2 pinned to the
// system account ("account": "$SYS"), the check refuses, naming n1 and n2, since that connection
// stays up while every pool connection between them is down and the pool's next registration
// clears each one's record of the other; with a pool connection between every two members, it
// answers the route set.
func TestTheHubsSettleCheckCountsOnlyAPoolConnectionAsARouteToAPeer(t *testing.T) {
	t.Parallel()
	started := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano)
	route := func(rid int, peer, account string) map[string]any {
		r := map[string]any{"rid": rid, "remote_name": peer, "start": started}
		if account != "" {
			r["account"] = account
		}
		return r
	}
	for _, row := range []struct {
		name string
		n1   []map[string]any
		want string
	}{
		{"n1 reaches n2 only over the system account's connection", []map[string]any{route(1, "n2", "$SYS"), route(2, "n3", "")}, "member n1 has no pool route to member n2"},
		{"a pool connection between every two members", []map[string]any{route(1, "n2", "$SYS"), route(2, "n2", ""), route(3, "n3", "")}, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			members := map[string][]map[string]any{
				"n1": row.n1,
				"n2": {route(4, "n1", ""), route(5, "n3", "")},
				"n3": {route(6, "n1", ""), route(7, "n2", "")},
			}
			set, err := standInSettle(t, members)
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
// n3 whose stand-in monitors serve members' routes at /routez in nats-server's field names.
func standInSettle(t *testing.T, members map[string][]map[string]any) (string, error) {
	t.Helper()
	h := &hub{http: http.DefaultClient}
	for _, name := range []string{"n1", "n2", "n3"} {
		body, err := json.Marshal(map[string]any{"routes": members[name]})
		if err != nil {
			t.Fatal(err)
		}
		monitor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/routez" {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(body)
		}))
		t.Cleanup(monitor.Close)
		h.monitors = append(h.monitors, monitor.URL)
	}
	return h.settledRoutes(h.routez)
}

// The routes of merge-group job 153398131113's control_05_admin_delete when its placement probe
// passed, 12:13:51.33Z, read from the three members' logs: a pool of three per peer and the system
// account's pinned route, every route standing past the settle time. n1 and n2, the meta leader,
// held only their pinned route to each other (rid 8, inbound to n1 from n2 since the start): the
// pool's connections had closed as duplicates at 12:13:50.358Z, and three came back at
// 12:13:51.434-.436Z (n1's rids 31-33, n2's 29-31). The first of them registered as the pool's
// first connection between the two, which clears each one's record of the other's JetStream
// configuration and statistics (nats-server server/route.go:2371-2389), and the apply's stream
// create at 12:13:51.44Z failed "no suitable peers for placement, peer offline". The check refuses
// those routes, answers the set once the pools have registered, and refuses again with one route
// younger than the settle time.
func TestTheHubsSettleCheckRefusesTheRoutesTheFailedMergeGroupProbePassedOn(t *testing.T) {
	t.Parallel()
	old := time.Now().Add(-3 * time.Second).UTC().Format(time.RFC3339Nano)
	young := time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano)
	route := func(rid int, peer, account, started string) map[string]any {
		r := map[string]any{"rid": rid, "remote_name": peer, "start": started}
		if account != "" {
			r["account"] = account
		}
		return r
	}
	pool := func(peer string, rids ...int) []map[string]any {
		var routes []map[string]any
		for _, rid := range rids {
			routes = append(routes, route(rid, peer, "", old))
		}
		return routes
	}
	atTheProbe := func() map[string][]map[string]any {
		return map[string][]map[string]any{
			"n1": append(append([]map[string]any{route(8, "n2", "$SYS", old)}, pool("n3", 16, 17, 18)...), route(19, "n3", "$SYS", old)),
			"n2": append(append([]map[string]any{route(8, "n1", "$SYS", old)}, pool("n3", 16, 17, 18)...), route(19, "n3", "$SYS", old)),
			"n3": append(append(pool("n1", 8, 9, 10), route(11, "n1", "$SYS", old)), append(pool("n2", 12, 13, 14), route(15, "n2", "$SYS", old))...),
		}
	}
	completed := func() map[string][]map[string]any {
		members := atTheProbe()
		members["n1"] = append(members["n1"], pool("n2", 31, 32, 33)...)
		members["n2"] = append(members["n2"], pool("n1", 29, 30, 31)...)
		return members
	}
	if set, err := standInSettle(t, atTheProbe()); err == nil || !strings.Contains(err.Error(), "member n1 has no pool route to member n2") {
		t.Fatalf("the routes the failed probe passed on read as %q, %v; want a refusal naming n1's missing pool to n2", set, err)
	}
	if set, err := standInSettle(t, completed()); err != nil {
		t.Fatalf("the routes once the pools between n1 and n2 registered were refused: %v (%s)", err, set)
	}
	members := completed()
	members["n3"][0] = route(8, "n1", "", young)
	if set, err := standInSettle(t, members); err == nil || !strings.Contains(err.Error(), "member n3's route 8 to n1 started") {
		t.Fatalf("the routes with n3's route 8 to n1 a second old read as %q, %v; want a refusal naming that route", set, err)
	}
}
