package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheOverloadPoolsWaitedNoLongerThanBetweenTwoFreeReadings(t *testing.T) {
	t.Parallel()
	from := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	at := func(seconds float64) time.Time { return from.Add(time.Duration(seconds * float64(time.Second))) }
	var readings []poolReading
	for i := range 40 {
		second := float64(i) / 2
		a := poolReading{At: at(second), Done: at(second).Add(100 * time.Millisecond), Server: "dispatch-0", Pools: []string{"requests", "rooms"}}
		switch {
		case second >= 3 && second < 5, second == 6:
			a.Full = []string{"rooms"}
		case second == 5 || second == 5.5:
			a.Pools, a.Error = nil, "no answer"
		}
		b := poolReading{At: at(second), Done: at(second).Add(100 * time.Millisecond), Server: "dispatch-1", Pools: []string{"requests"}}
		readings = append(readings, b, a)
	}
	readings = append(readings, poolReading{At: at(-60), Done: at(-59), Server: "dispatch-0", Pools: []string{"old"}, Full: []string{"old"}})
	want := []overloadPool{
		{Pool: "rooms", Readings: 40, Unread: 2, Full: 5, AtMostMs: 4100},
		{Pool: "requests", Readings: 80, Unread: 2, Full: 0, AtMostMs: 1600},
	}
	if got := overloadPoolWaits(readings, from, at(20)); !reflect.DeepEqual(got, want) {
		t.Errorf("the pools read\n%+v, want\n%+v", got, want)
	}
}

func TestTheOverloadSamplerReadsWhichPoolsAreFull(t *testing.T) {
	t.Parallel()
	const gauges = `dispatch_db_pool_in_use_conns{pool="requests"} 7
dispatch_db_pool_in_use_conns{pool="rooms"} 4
dispatch_db_pool_open_conns{pool="requests"} 8
dispatch_db_pool_open_conns{pool="rooms"} 4
dispatch_db_pool_max_conns{pool="requests"} 8
dispatch_db_pool_max_conns{pool="rooms"} 4
`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(gauges)) }))
	t.Cleanup(server.Close)
	port, err := strconv.Atoi(server.URL[strings.LastIndexByte(server.URL, ':')+1:])
	if err != nil {
		t.Fatal(err)
	}
	states := filepath.Join(t.TempDir(), "pods.json")
	raw, err := json.Marshal([]podState{{Name: "dispatch-0", Port: port}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(states, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	lines := make(chan []byte, 100)
	go readPools(ctx, states, lineWriter(lines))
	var got poolReading
	if err := json.Unmarshal(testwait.Receive(t, "a reading of the server's pools", lines), &got); err != nil {
		t.Fatal(err)
	}
	if got.Server != "dispatch-0" || got.Error != "" || got.Done.Before(got.At) || !reflect.DeepEqual(got.Pools, []string{"requests", "rooms"}) || !reflect.DeepEqual(got.Full, []string{"rooms"}) {
		t.Errorf("the reading is %+v, want the pool of the rooms full", got)
	}
}

type lineWriter chan []byte

func (w lineWriter) Write(p []byte) (int, error) {
	select {
	case w <- []byte(string(p)):
	default:
	}
	return len(p), nil
}

func TestTheOverloadSamplerCountsTheSessionsOfAPoolInEveryProcess(t *testing.T) {
	dsn := sessionsTestDatabase(t)
	for _, process := range []string{"8b3d66aa-d8f4-4f2e-b050-ee4067937ac4", "d80a2e32-1245-413d-ba02-9417ba3517b8"} {
		holdSession(t, dsn, "dispatch-sampled "+process)
	}
	s := &overloadSampler{pg: dsn}
	out := overloadSample{Sessions: map[string]int{}, InUse: map[string]int{}}
	if err := s.readSessions(t.Context(), &out); err != nil {
		t.Fatal(err)
	}
	defer s.conn.Close(context.Background())
	if got := out.Sessions["dispatch-sampled"]; got != 2 {
		t.Errorf("the pool of two processes has %d sessions in %v, want 2", got, out.Sessions)
	}
}
