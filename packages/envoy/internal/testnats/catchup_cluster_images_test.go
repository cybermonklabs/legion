//go:build unix

package testnats

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/testport"
)

func TestTheMonitorFindsRoutedInterestOnlyInItsAccount(t *testing.T) {
	const subject = "envoy.catchup.v1.tail.session.interest.interest"
	const filter = "envoy.catchup.v1.tail.session.*.*"
	for _, row := range []struct {
		name         string
		routeAccount string
		sid          string
		filter       string
		want         bool
	}{
		{"legacy plain route", "", "STORE " + filter, filter, true},
		{"legacy queue route", "", "STORE " + filter + " envoy-catchup", filter, true},
		{"typed plain route", "", "R STORE " + filter, filter, true},
		{"typed queue route", "", "R STORE " + filter + " envoy-catchup", filter, true},
		{"leaf route with origin", "", "L remote-cluster STORE " + filter, filter, true},
		{"leaf queue route with origin", "", "L remote-cluster STORE " + filter + " envoy-catchup", filter, true},
		{"leaf route without origin", "", "L _ STORE " + filter, filter, true},
		{"pinned plain route", "STORE", filter, filter, true},
		{"pinned typed queue route", "STORE", "R " + filter + " envoy-catchup", filter, true},
		{"pinned leaf queue route", "STORE", "L remote-cluster " + filter + " envoy-catchup", filter, true},
		{"another legacy account", "", "SESSION " + filter, filter, false},
		{"another typed account", "", "R SESSION " + filter + " envoy-catchup", filter, false},
		{"another leaf account", "", "L STORE SESSION " + filter, filter, false},
		{"account name prefix", "", "R STORE_OTHER " + filter, filter, false},
		{"another pinned account", "SESSION", "R " + filter, filter, false},
		{"pinned account overrides sid", "SESSION", "STORE " + filter, filter, false},
		{"another subject", "", "R STORE envoy.catchup.v1.register.session.*.*", "envoy.catchup.v1.register.session.*.*", false},
		{"incomplete typed sid", "", "R STORE", filter, false},
		{"incomplete leaf sid", "", "L remote-cluster STORE", filter, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			listener, err := testport.ListenLoopback()
			if err != nil {
				t.Fatal(err)
			}
			monitor := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/subsz":
					if r.URL.Query().Get("acc") != "STORE" || r.URL.Query().Get("test") != subject || r.URL.Query().Get("subs") != "1" {
						t.Errorf("local subscription query = %s", r.URL.RawQuery)
					}
					_, _ = w.Write([]byte(`{"total":0,"subscriptions_list":[]}`))
				case "/routez":
					if r.URL.Query().Get("subs") != "detail" {
						t.Errorf("routed subscription query = %s", r.URL.RawQuery)
					}
					response := map[string]any{"routes": []any{map[string]any{
						"account":                   row.routeAccount,
						"subscriptions_list_detail": []any{map[string]any{"subject": row.filter, "sid": row.sid}},
					}}}
					if err := json.NewEncoder(w).Encode(response); err != nil {
						t.Errorf("encode routed subscription: %v", err)
					}
				default:
					http.NotFound(w, r)
				}
			}))
			_ = monitor.Listener.Close()
			monitor.Listener = listener
			monitor.Start()
			t.Cleanup(monitor.Close)
			held, err := imageInterest(t, monitor.URL, "STORE", subject)
			if err != nil || held != row.want {
				t.Fatalf("monitor interest = %t, %v; want %t for route account %q and sid %q", held, err, row.want, row.routeAccount, row.sid)
			}
		})
	}
}
