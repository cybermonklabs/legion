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
			set, err := h.settledRoutes(h.routez)
			switch {
			case row.want != "" && (err == nil || !strings.Contains(err.Error(), row.want)):
				t.Fatalf("the settle check answered %q, %v; want a refusal naming %q", set, err, row.want)
			case row.want == "" && err != nil:
				t.Fatalf("the settle check refused: %v", err)
			}
		})
	}
}
