package fanouttest

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
)

func monitors(t *testing.T, members ...map[string]string) *Rig {
	t.Helper()
	r := &Rig{}
	for _, answers := range members {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
			answer, ok := answers[request.URL.RequestURI()]
			if !ok {
				answer = answers[request.URL.Path]
			}
			fmt.Fprint(w, answer)
		}))
		t.Cleanup(server.Close)
		r.Monitors = append(r.Monitors, server.URL)
	}
	return r
}

func TestRigGivesEachMemberTheHubsSync(t *testing.T) {
	opts := &natsserver.Options{}
	err := opts.ProcessConfigString(memberConfig("n1", "127.0.0.1:4222", "127.0.0.1:8222", "/store", 1<<30, "this-run", "127.0.0.1:6222", []string{`"nats-route://127.0.0.1:6222"`}))
	if err != nil {
		t.Fatalf("the server does not read the member's configuration: %v", err)
	}
	if !opts.SyncAlways {
		t.Fatal("the member does not sync each write, as the hub's servers do: its leaders would not wait between two entries")
	}
	if opts.Cluster.Name != "this-run" {
		t.Fatalf("the member belongs to the cluster %q, want the run's own", opts.Cluster.Name)
	}
	if opts.StoreDir != "/store" || opts.JetStreamMaxStore != 1<<30 {
		t.Fatalf("the member stores at most %d bytes in %s, want 1 GiB in /store", opts.JetStreamMaxStore, opts.StoreDir)
	}
}

func TestRigRefusesAMemberWithOtherSettings(t *testing.T) {
	synced := map[string]string{"/jsz": `{"config":{"sync_interval":120000000000,"sync_always":true}}`}
	unsynced := map[string]string{"/jsz": `{"config":{"sync_interval":120000000000}}`}
	if err := monitors(t, synced, synced, synced).requireSettings(t.Context()); err != nil {
		t.Fatalf("a rig whose members all sync each write: %v", err)
	}
	err := monitors(t, synced, unsynced, synced).requireSettings(t.Context())
	if err == nil || !strings.Contains(err.Error(), "n2") || !strings.Contains(err.Error(), "sync_interval: always") {
		t.Fatalf("a rig whose second member does not sync each write: %v, want a refusal that names n2 and the setting", err)
	}
	limited := map[string]string{"/jsz": `{"config":{"sync_always":true,"max_storage":1024}}`}
	rig := monitors(t, limited, limited, synced)
	rig.StoreLimit = 1024
	if err := rig.requireSettings(t.Context()); err == nil || err.Error() != "member n3 may store 0 bytes, want 1024" {
		t.Errorf("a rig whose third member has another limit: %v, want a refusal that names n3 and both limits", err)
	}
}

func TestTheRigWaitsUntilEachMemberHasAllItsRoutes(t *testing.T) {
	routez := func(system bool, others ...string) string {
		var routes []string
		for _, other := range others {
			for range 3 {
				routes = append(routes, fmt.Sprintf(`{"remote_name":%q}`, other))
			}
			if system {
				routes = append(routes, fmt.Sprintf(`{"remote_name":%q,"account":"$SYS"}`, other))
			}
		}
		return `{"routes":[` + strings.Join(routes, ",") + `]}`
	}
	member := func(routes string) map[string]string {
		return map[string]string{"/varz": `{"cluster":{"pool_size":3}}`, "/routez": routes}
	}
	whole := monitors(t, member(routez(true, "n2", "n3")), member(routez(true, "n1", "n3")), member(routez(true, "n1", "n2")))
	if err := whole.awaitRoutes(t.Context()); err != nil {
		t.Fatalf("a rig whose members have all their routes: %v", err)
	}
	for _, c := range []struct{ name, routes, want string }{
		{"no route for the system's account", routez(false, "n1", "n3"), "n2 has 3 of 3 routes to n1, and 0 for the system's account"},
		{"no route to one member", routez(true, "n1"), "n2 has 0 of 3 routes to n3, and 0 for the system's account"},
	} {
		r := monitors(t, member(routez(true, "n2", "n3")), member(c.routes), member(routez(true, "n1", "n2")))
		if lacking, err := r.lackingRoute(t.Context(), http.DefaultClient); err != nil || lacking != c.want {
			t.Errorf("%s: %q, %v, want %q", c.name, lacking, err, c.want)
		}
		waiting, stop := context.WithTimeout(t.Context(), 250*time.Millisecond)
		if err := r.awaitRoutes(waiting); err == nil {
			t.Errorf("%s: the rig did not wait for it", c.name)
		}
		stop()
	}
}

func TestRaftReadingTakesTheNewestOfTheMembers(t *testing.T) {
	member := func(message, entry int) map[string]string {
		return map[string]string{
			"/jsz":            fmt.Sprintf(`{"account_details":[{"name":"$G","stream_detail":[{"name":"LOG","stream_raft_group":"S-R3F-a","state":{"last_seq":%d}}]}]}`, message),
			"/raftz":          `{"$SYS":{"_meta_":{"pindex":9000}}}`,
			"/raftz?acc=%24G": fmt.Sprintf(`{"$G":{"S-R3F-a":{"pindex":%d}}}`, entry),
		}
	}
	reading, err := monitors(t, member(70, 12), member(75, 14), member(75, 13)).readRaft(t.Context(), http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]raftMarks{"LOG": {messages: 75, entries: 14}}; !reflect.DeepEqual(reading.streams, want) {
		t.Fatalf("read %+v, want %+v", reading.streams, want)
	}
	if _, err := monitors(t, member(70, 0), member(75, 0), member(75, 0)).readRaft(t.Context(), http.DefaultClient); err == nil || !strings.Contains(err.Error(), "Raft log of LOG") {
		t.Fatalf("a stream with no entry at any member: %v, want a refusal that names it", err)
	}
}

func TestEntriesOverGivesTheBusiestWholeInterval(t *testing.T) {
	from := time.Unix(0, 0)
	reading := func(after time.Duration, messages, entries uint64) raftReading {
		return raftReading{at: from.Add(after), streams: map[string]raftMarks{"LOG": {messages: messages, entries: entries}}}
	}
	got := entriesOver([]raftReading{reading(0, 100, 10), reading(time.Second, 800, 105), reading(2*time.Second, 900, 125), reading(2*time.Second+time.Millisecond, 901, 126)})
	want := []StreamEntries{{Stream: "LOG", Seconds: 2.001, Messages: 801, Entries: 116, PeakMessagesPerSecond: 700, PeakEntriesPerSecond: 95}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v: the last interval ends with the watch and is no whole one", got, want)
	}
	short := entriesOver([]raftReading{reading(0, 0, 0), reading(500*time.Millisecond, 200, 25)})
	if short[0].PeakEntriesPerSecond != 50 || short[0].PeakMessagesPerSecond != 400 {
		t.Fatalf("a watch with no whole interval: %+v, want its own rates of 50 entries and 400 messages a second", short[0])
	}
}

func TestTheProbeTakesOnlyALeaderThatPutsManyMessagesInFewEntriesAsWaiting(t *testing.T) {
	for _, c := range []struct {
		name  string
		took  StreamEntries
		waits bool
	}{
		{"a leader that waits", StreamEntries{Messages: 480, Entries: 96, Seconds: 1}, true},
		{"an entry for each message", StreamEntries{Messages: 480, Entries: 470, Seconds: 1}, false},
		{"an entry for each message on a slow machine", StreamEntries{Messages: 115, Entries: 105, Seconds: 1}, false},
	} {
		if err := judgeWait(c.took); (err == nil) != c.waits {
			t.Errorf("%s: %v, want it taken as waiting %v", c.name, err, c.waits)
		}
	}
}
