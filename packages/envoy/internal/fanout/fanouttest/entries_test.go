package fanouttest

import (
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
			fmt.Fprint(w, answers[request.URL.Path])
		}))
		t.Cleanup(server.Close)
		r.Monitors = append(r.Monitors, server.URL)
	}
	return r
}

func TestRigGivesEachMemberTheHubsSync(t *testing.T) {
	opts, err := natsserver.ProcessConfigString(memberConfig("n1", "127.0.0.1:4222", "127.0.0.1:8222", "/store", 1<<30, "127.0.0.1:6222", []string{`"nats-route://127.0.0.1:6222"`}))
	if err != nil {
		t.Fatalf("the server does not read the member's configuration: %v", err)
	}
	if !opts.SyncAlways {
		t.Fatal("the member does not sync each write, as the hub's servers do: its leaders would not wait between two entries")
	}
	if opts.StoreDir != "/store" || opts.JetStreamMaxStore != 1<<30 {
		t.Fatalf("the member stores at most %d bytes in %s, want 1 GiB in /store", opts.JetStreamMaxStore, opts.StoreDir)
	}
}

func TestRigRefusesAMemberThatDoesNotSyncEachWrite(t *testing.T) {
	synced := map[string]string{"/jsz": `{"config":{"sync_interval":120000000000,"sync_always":true}}`}
	unsynced := map[string]string{"/jsz": `{"config":{"sync_interval":120000000000}}`}
	if err := monitors(t, synced, synced, synced).requireSyncedWrites(t.Context()); err != nil {
		t.Fatalf("a rig whose members all sync each write: %v", err)
	}
	err := monitors(t, synced, unsynced, synced).requireSyncedWrites(t.Context())
	if err == nil || !strings.Contains(err.Error(), "n2") || !strings.Contains(err.Error(), "sync_interval: always") {
		t.Fatalf("a rig whose second member does not sync each write: %v, want a refusal that names n2 and the setting", err)
	}
}

func TestRaftReadingTakesTheNewestOfTheMembers(t *testing.T) {
	member := func(message, entry int) map[string]string {
		return map[string]string{
			"/jsz":   fmt.Sprintf(`{"account_details":[{"name":"$G","stream_detail":[{"name":"LOG","stream_raft_group":"S-R3F-a","state":{"last_seq":%d}}]}]}`, message),
			"/raftz": fmt.Sprintf(`{"$SYS":{"S-R3F-a":{"pindex":%d},"_meta_":{"pindex":9000}}}`, entry),
		}
	}
	reading, err := monitors(t, member(70, 12), member(75, 14), member(75, 13)).readRaft(t.Context(), http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]raftMarks{"LOG": {messages: 75, entries: 14}}; !reflect.DeepEqual(reading.streams, want) {
		t.Fatalf("read %+v, want %+v", reading.streams, want)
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
