package fanouttest

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func twoSets(t *testing.T, mailboxes, log RigConfig) *Sets {
	t.Helper()
	s, err := OpenSets(t.Context(), mailboxes, &log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Stop() })
	return s
}

func onThisMachine(t *testing.T) RigConfig {
	return RigConfig{Server: standIn(t, "exec sleep 60"), Dir: t.TempDir()}
}

func TestEachStreamStandsOnOneSetAndItsServersAreNamedForIt(t *testing.T) {
	s := twoSets(t, onThisMachine(t), onThisMachine(t))
	if s.Of(bus.Stream) != s.Log || s.Of(native.MailboxStream) != s.Mailboxes || s.Of("KV_"+native.FanoutBucket) != s.Mailboxes || !s.Two() {
		t.Error("the log stands beside the mailboxes, want it alone on its own servers")
	}
	if log, rest := s.Log.stands(), s.Mailboxes.stands(); !slices.Equal(log, rigStreams[:1]) || !slices.Equal(rest, rigStreams[1:]) {
		t.Errorf("the log's servers hold %q, the others %q; want %q apart from the rest", log, rest, rigStreams[:1])
	}
	for _, r := range s.each() {
		startAll(t, r)
	}
	use, err := s.Log.WatchUse(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if uses, err := use(); err != nil || len(uses) != 4 || uses[1].Process.Process != "log-n1" {
		t.Errorf("the log's servers took %+v, %v; want each named for the log", uses, err)
	}

	one, err := OpenSets(t.Context(), onThisMachine(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	if one.Two() || one.Of(bus.Stream) != one.Of(native.MailboxStream) || len(one.Mailboxes.stands()) != 3 || one.Mailboxes.member(0) != "n1" {
		t.Errorf("without servers of the log's own: %+v, want every stream on n1 to n3", one)
	}
}

func TestTheLeadsOfASetAreThoseOfItsOwnStreams(t *testing.T) {
	r := ledBy(t, 0, "n3", "n2", "n2")
	r.streams = rigStreams[1:]
	leads, err := r.Ready(t.Context(), "n2", nil)
	if err != nil || leads.Has(bus.Stream) || !leads.Has(native.MailboxStream) {
		t.Fatalf("a server that leads the mailboxes and the bucket of a set without the log: %+v, %v; want it ready", leads, err)
	}
	after := leads
	after.Streams = map[string]Lead{rigStreams[1]: leads.Streams[rigStreams[1]], rigStreams[2]: {Leader: "n1"}}
	if moved := after.MovedSince(leads); moved != "the lead of "+rigStreams[2]+" moved from n2 to n1" {
		t.Errorf("the bucket's lead moved: %q, want that alone", moved)
	}
}

func TestTheClocksOfBothSetsAreReadTogether(t *testing.T) {
	s := Sets{Mailboxes: ledBy(t, 0, "", "", ""), Log: ledBy(t, time.Second, "", "", "")}
	reading, err := s.readClocks(t.Context())
	if err != nil || len(reading.Ahead) != 6 || len(reading.Unknown) != 6 || reading.At.IsZero() {
		t.Fatalf("the clocks: %+v, %v; want those of six machines", reading, err)
	}
	if apart := ClocksApart([]ClockReading{reading}); apart < 900*time.Millisecond || apart > 2*time.Second {
		t.Errorf("the clocks can differ by %s, want the second between the two sets", apart)
	}
}

func TestTheDisksOfTheLogsServersAreTimedButNotWaitedFor(t *testing.T) {
	of := func(p99 float64) *Rig {
		r := &Rig{client: &http.Client{}}
		for range members {
			host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintf(w, `{"syncs":60,"p99":%g}`, p99) }))
			t.Cleanup(host.Close)
			r.hosts = append(r.hosts, strings.TrimPrefix(host.URL, "http://"))
		}
		return r
	}
	want := Steady{P99: 4 * time.Millisecond, PerSecond: 20, Clocks: time.Second, Window: 100 * time.Millisecond, Within: time.Second}
	windows, err := (&Sets{Mailboxes: of(0.003), Log: of(0.009)}).AwaitSteady(t.Context(), want)
	if err != nil || len(windows) != 1 || windows[0].LogDisks[2].P99 != 0.009 || windows[0].Disks[2].P99 != 0.003 {
		t.Errorf("slow disks of the log's servers: %+v, %v; want one window, with their times in it", windows, err)
	}
	if _, err := (&Sets{Mailboxes: of(0.009), Log: of(0.003)}).AwaitSteady(t.Context(), want); err == nil || !strings.Contains(err.Error(), "not steady") {
		t.Errorf("slow disks of the mailboxes' servers: %v, want them waited for", err)
	}
}
