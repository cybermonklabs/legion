//go:build unix

package testnats

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"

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

func TestTheRestoreMonitorWaitsForEveryLiveStreamGroup(t *testing.T) {
	for _, mode := range []string{"image", "process"} {
		t.Run(mode, func(t *testing.T) {
			for _, row := range []struct {
				name       string
				replicas   int
				hosts      int
				paused     bool
				catchingUp bool
				committed  uint64
				applied    uint64
				noGroup    bool
				unread     bool
				killed     bool
				want       bool
			}{
				{name: "all current", replicas: 3, hosts: 3, committed: 10, applied: 10, want: true},
				{name: "paused apply", replicas: 3, hosts: 3, paused: true, committed: 10, applied: 10},
				{name: "snapshot catch-up", replicas: 3, hosts: 3, catchingUp: true, committed: 10, applied: 10},
				{name: "unapplied commit", replicas: 3, hosts: 3, committed: 10, applied: 9},
				{name: "behind another commit", replicas: 3, hosts: 3, committed: 9, applied: 9},
				{name: "missing host", replicas: 3, hosts: 2, committed: 10, applied: 10},
				{name: "nonhost ignored", replicas: 2, hosts: 2, committed: 10, applied: 10, want: true},
				{name: "default one copy", hosts: 1, want: true},
				{name: "no hosts", replicas: 3},
				{name: "missing Raft group", replicas: 3, hosts: 3, committed: 10, applied: 10, noGroup: true},
				{name: "monitor unread", replicas: 3, hosts: 3, committed: 10, applied: 10, unread: true},
				{name: "known killed host", replicas: 3, hosts: 3, committed: 10, applied: 10, killed: true, want: mode == "process"},
			} {
				t.Run(row.name, func(t *testing.T) {
					const account, stream, group = "STORE", "RESTORED", "S-R3-restored"
					c := &CatchupCluster{Cluster: &Cluster{}, config: CatchupClusterConfig{MemberProcesses: mode == "process"}}
					for i := range 3 {
						listener, err := testport.ListenLoopback()
						if err != nil {
							t.Fatal(err)
						}
						monitor := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							w.Header().Set("Content-Type", "application/json")
							if i == 2 && (row.unread || row.killed) {
								http.Error(w, "member is unreadable", http.StatusServiceUnavailable)
								return
							}
							switch r.URL.Path {
							case "/jsz":
								query := r.URL.Query()
								if query.Get("acc") != account || query.Get("accounts") != "true" || query.Get("streams") != "true" ||
									query.Get("config") != "true" || query.Get("raft") != "true" {
									t.Errorf("stream query = %s", r.URL.RawQuery)
								}
								details := []natsserver.StreamDetail{{Name: "OTHER", Config: &natsserver.StreamConfig{Replicas: 3, Storage: natsserver.MemoryStorage}}}
								if i < row.hosts {
									held := natsserver.StreamDetail{
										Name:      stream,
										Config:    &natsserver.StreamConfig{Replicas: row.replicas, Storage: natsserver.MemoryStorage},
										State:     natsserver.StreamState{Msgs: 1, FirstSeq: 7, LastSeq: 7},
										RaftGroup: group,
									}
									if row.noGroup {
										held.RaftGroup = ""
									}
									details = append(details, held)
								}
								info := natsserver.JSInfo{AccountDetails: []*natsserver.AccountDetail{
									{Name: "ANOTHER", Streams: []natsserver.StreamDetail{{Name: stream, Config: &natsserver.StreamConfig{Replicas: 3, Storage: natsserver.MemoryStorage}}}},
									{Name: account, Streams: details},
								}}
								if err := json.NewEncoder(w).Encode(info); err != nil {
									t.Error(err)
								}
							case "/raftz":
								if r.URL.Query().Get("acc") != account || r.URL.Query().Get("group") != group {
									t.Errorf("stream Raft query = %s", r.URL.RawQuery)
								}
								state := natsserver.RaftzGroup{Committed: 10, Applied: 10}
								if i == 1 {
									state.Paused, state.CatchingUp = row.paused, row.catchingUp
									state.Committed, state.Applied = row.committed, row.applied
								}
								if err := json.NewEncoder(w).Encode(natsserver.RaftzStatus{account: {group: state}}); err != nil {
									t.Error(err)
								}
							default:
								http.NotFound(w, r)
							}
						}))
						_ = monitor.Listener.Close()
						monitor.Listener = listener
						monitor.Start()
						t.Cleanup(monitor.Close)
						c.images = append(c.images, catchupImage{monitor: monitor.URL})
						if mode == "process" && !(row.killed && i == 2) {
							c.processMembers = append(c.processMembers, CatchupMemberProcess{Name: memberName(i), MonitorURL: monitor.URL})
						}
					}
					err := c.imageStreamRestored(t, account, stream)
					if (err == nil) != row.want {
						t.Fatalf("restore complete = %t (%v), want %t", err == nil, err, row.want)
					}
				})
			}
		})
	}
	if err := (&CatchupCluster{Cluster: &Cluster{}}).imageStreamRestored(t, "STORE", "RESTORED"); err == nil {
		t.Fatal("restore completed without a configured endpoint")
	}
}

func TestTheRestoreMonitorRefusesAPausedHostUntilItApplies(t *testing.T) {
	const account, stream, group = "STORE", "RESTORED", "S-R3-restored"
	state := natsserver.RaftzGroup{Paused: true, Committed: 10, Applied: 10}
	var stateMu sync.Mutex
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	monitor := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var response any
		switch r.URL.Path {
		case "/jsz":
			response = natsserver.JSInfo{AccountDetails: []*natsserver.AccountDetail{{Name: account, Streams: []natsserver.StreamDetail{{
				Name: stream, Config: &natsserver.StreamConfig{Replicas: 3, Storage: natsserver.MemoryStorage}, RaftGroup: group,
				State: natsserver.StreamState{Msgs: 1, FirstSeq: 7, LastSeq: 7},
			}}}}}
		case "/raftz":
			stateMu.Lock()
			response = natsserver.RaftzStatus{account: {group: state}}
			stateMu.Unlock()
		default:
			http.NotFound(w, r)
			return
		}
		if err := json.NewEncoder(w).Encode(response); err != nil {
			t.Error(err)
		}
	}))
	_ = monitor.Listener.Close()
	monitor.Listener = listener
	monitor.Start()
	t.Cleanup(monitor.Close)
	c := &CatchupCluster{images: []catchupImage{{monitor: monitor.URL}}}
	untilErr(t, boundOf(t), "a paused host to resume and apply its commit", func() (error, bool) {
		err := c.imageStreamRestored(t, account, stream)
		stateMu.Lock()
		defer stateMu.Unlock()
		switch {
		case state.Paused:
			if err == nil {
				t.Fatal("restore completed while its host had paused applies")
			}
			state.Paused, state.Applied = false, 9
		case state.Applied < state.Committed:
			if err == nil {
				t.Fatal("restore completed before its host applied the commit")
			}
			state.Applied = state.Committed
		default:
			return err, err == nil
		}
		return err, false
	})
}
