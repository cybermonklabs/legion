package fanouttest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/unanswered"
	"github.com/sjawhar/envoy/internal/testnats"
)

func streamsLedBy(leaders ...string) string {
	var streams []string
	for i, stream := range rigStreams {
		streams = append(streams, fmt.Sprintf(`{"name":%q,"cluster":{"leader":%q,"leader_since":"2026-12-30T12:00:0%dZ"},"consumer_detail":[{"name":"c%d","created":"2026-12-30T12:01:00Z"}]}`, stream, leaders[i], i, i))
	}
	return `{"account_details":[{"stream_detail":[` + strings.Join(streams, ",") + `]}]}`
}

func ledBy(t *testing.T, ahead time.Duration, leaders ...string) *Rig {
	t.Helper()
	says := map[string]string{"/jsz": streamsLedBy(leaders...)}
	r := monitors(t, says, says, says)
	r.client = &http.Client{}
	for range r.Monitors {
		clock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(time.Now().Add(ahead)) }))
		t.Cleanup(clock.Close)
		r.hosts = append(r.hosts, strings.TrimPrefix(clock.URL, "http://"))
	}
	return r
}

func TestNoPlayStartsWithoutItsLeads(t *testing.T) {
	leads, err := ledBy(t, 0, "n2", "n2", "n2").Ready(t.Context(), "n2", nil)
	if err != nil || leads.Streams[rigStreams[2]] != (Lead{Leader: "n2", Since: time.Date(2026, 12, 30, 12, 0, 2, 0, time.UTC)}) || len(leads.Readers) != 3 {
		t.Fatalf("a server that leads all three: %+v, %v; want its leads, their times and the log's consumer on each server", leads, err)
	}
	for i, stream := range rigStreams {
		leaders := []string{"n2", "n2", "n2"}
		leaders[i] = "n3"
		if _, err := ledBy(t, 0, leaders...).Ready(t.Context(), "n2", nil); err == nil || !strings.Contains(err.Error(), "n3 leads "+stream+", not n2") {
			t.Errorf("a play whose server lacks the lead of %s is let go: %v", stream, err)
		}
	}
	if _, err := ledBy(t, 0, "n1", "n2", "n3").Ready(t.Context(), "", nil); err != nil {
		t.Errorf("a play that wants no server to lead: %v", err)
	}
	if _, err := ledBy(t, 0, "", "n2", "n2").Ready(t.Context(), "n2", nil); err == nil || !strings.Contains(err.Error(), "nobody leads "+rigStreams[0]) {
		t.Errorf("a stream without a leader: %v, want an error that says so", err)
	}
	if _, err := ledBy(t, 0, "n1", "", "n3").Ready(t.Context(), "", nil); err == nil || err.Error() != "nobody leads "+rigStreams[1] {
		t.Errorf("a play that wants no server to lead, and has a stream that nobody leads, is let go: %v", err)
	}
}

func TestALeadThatMovedWithoutAnAnswerIsSeen(t *testing.T) {
	server, _ := testnats.StartOptions(t, &natsserver.Options{Host: "127.0.0.1", Port: natsserver.RANDOM_PORT, NoSigs: true})
	conn, err := nats.Connect(server.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	var moved atomic.Bool
	if _, err := conn.Subscribe("$JS.API.STREAM.LEADER.STEPDOWN.>", func(*nats.Msg) { moved.Store(true) }); err != nil {
		t.Fatal(err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	monitor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		last := "n1"
		if moved.Load() {
			last = "n2"
		}
		fmt.Fprint(w, streamsLedBy("n2", "n2", last))
	}))
	t.Cleanup(monitor.Close)
	r := &Rig{URLs: []string{server.ClientURL()}, Monitors: []string{monitor.URL, monitor.URL, monitor.URL}}
	ctx, stop := context.WithTimeout(t.Context(), 5*leadWithin)
	defer stop()
	if leads, err := r.MoveLeads(ctx, "n2"); err != nil || leads.NotLed("n2") != "" || !moved.Load() {
		t.Fatalf("a lead that moved without an answer is not seen: %+v, %v", leads, err)
	}
}

func TestAFillingIsVoidOnceALeadLeftItsServer(t *testing.T) {
	server, _ := testnats.StartOptions(t, &natsserver.Options{Host: "127.0.0.1", Port: natsserver.RANDOM_PORT, NoSigs: true})
	conn, err := nats.Connect(server.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	var moved atomic.Bool
	if _, err := conn.Subscribe("$JS.API.>", func(*nats.Msg) { moved.Store(true) }); err != nil {
		t.Fatal(err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	monitor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		last := "n2"
		if moved.Load() {
			last = "n3"
		}
		fmt.Fprint(w, streamsLedBy("n2", "n2", last))
	}))
	t.Cleanup(monitor.Close)
	r := &Rig{URLs: []string{server.ClientURL()}, Monitors: []string{monitor.URL, monitor.URL, monitor.URL}}
	made, err := r.ReadLeads(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(t.Context(), 10*movesEach)
	defer stop()
	rec := &FillRecord{}
	if _, _, err := (&Filling{}).Write(ctx, oneSet(r), "n2", made, rec); !errors.Is(err, ErrVoid) || len(rec.Void) != 1 || !strings.Contains(rec.Void[0], "moved from n2 to n3") {
		t.Fatalf("a lead left its server during the filling, whose question got no answer: %v, void %q; want the filling void", err, rec.Void)
	}
}

func TestNoPlayStartsOnceAServerRestarted(t *testing.T) {
	start := time.Date(2026, 12, 30, 12, 0, 0, 5, time.UTC)
	of := func(starts ...time.Time) *Rig {
		var says []map[string]string
		for _, at := range starts {
			says = append(says, map[string]string{"/jsz": streamsLedBy("n1", "n1", "n1"), "/varz": fmt.Sprintf(`{"start":%q}`, at.Format(time.RFC3339Nano))})
		}
		return monitors(t, says...)
	}
	before := []time.Time{start, start, start}
	if _, err := of(before...).Ready(t.Context(), "", before); err != nil {
		t.Errorf("no server restarted: %v", err)
	}
	if _, err := of(start, start, start.Add(time.Nanosecond)).Ready(t.Context(), "", before); err == nil || !strings.Contains(err.Error(), "restarted since the run began: n3 at 2026-12-30T12:00:00.000000006Z") {
		t.Errorf("a play whose third server restarted is let go: %v", err)
	}
}

func TestNoPlayStartsWithClocksTooFarApart(t *testing.T) {
	ahead := ledBy(t, time.Second, "n2", "n2", "n2")
	if err := oneSet(ahead).RequireClocks(t.Context(), 900*time.Millisecond); err != nil {
		t.Errorf("servers on this machine have its clock: %v", err)
	}
	ahead.Here, ahead.About = "this machine", []MemberAbout{{Machine: "another"}}
	if err := oneSet(ahead).RequireClocks(t.Context(), 900*time.Millisecond); err == nil || !strings.Contains(err.Error(), "clocks can differ by 1") {
		t.Errorf("a play with clocks a second apart is let go: %v", err)
	}
	near := ledBy(t, 0, "n2", "n2", "n2")
	near.Here, near.About = ahead.Here, ahead.About
	if err := (&Sets{Log: ahead, Mailboxes: near}).RequireClocks(t.Context(), 900*time.Millisecond); err == nil || !strings.Contains(err.Error(), "clocks can differ by 1") {
		t.Errorf("a play whose log's servers have clocks a second ahead is let go: %v", err)
	}
}

func TestALeadThatMovedOrCameBackIsNamed(t *testing.T) {
	at := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	of := func(leaders ...Lead) Leads {
		l := Leads{Streams: map[string]Lead{}}
		for i, lead := range leaders {
			l.Streams[rigStreams[i]] = lead
		}
		return l
	}
	before := of(Lead{"n1", at}, Lead{"n1", at}, Lead{"n1", at})
	if moved := before.MovedSince(before); moved != "" {
		t.Errorf("leads that stayed: %q", moved)
	}
	after := of(Lead{"n2", at.Add(time.Second)}, Lead{"n1", at.Add(time.Second)})
	want := []string{"the lead of " + rigStreams[0] + " moved from n1 to n2", "the lead of " + rigStreams[1] + " left n1 and came back", "the lead of " + rigStreams[2] + " moved from n1 to nobody"}
	if moved := after.MovedSince(before); moved != strings.Join(want, "; ") {
		t.Errorf("one lead that moved, one that came back and one that is gone: %q, want %q", moved, want)
	}
}

func TestTheServerOfALogReaderIsKnownUntilItMayHaveMoved(t *testing.T) {
	start, run := Leads{}, ReplicaRun{}
	for slice := range 8 {
		start.Readers = append(start.Readers, LogReader{Server: memberName(slice % 3)})
		run.Slices = append(run.Slices, SliceRun{Slice: slice})
	}
	run.Slices[4].Notes = []Note{{Kind: unanswered.Restarted}}
	got := ReadersAtEnd(start, run, func(server string) bool { return server == "n3" })
	if want := []string{"n1", "n2", "", "n1", "", "", "n1", "n2"}; !slices.Equal(got, want) {
		t.Errorf("the readers at the end are on %q, want %q: none for slice 4, which made a new one, and none on n3, which restarted", got, want)
	}
	start.Readers = start.Readers[:7]
	if got := ReadersAtEnd(start, run, func(string) bool { return false }); slices.ContainsFunc(got, func(server string) bool { return server != "" }) {
		t.Errorf("with seven readers at the start nobody knows whose each is: %q", got)
	}
}
