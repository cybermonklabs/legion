package redeliver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	guardStreamInfo = "STREAM.INFO"
	guardMessageGet = "STREAM.MSG.GET"
)

const guardNoMessage = `{"type":"io.nats.jetstream.api.v1.stream_msg_get_response","error":{"code":404,"err_code":10037,"description":"no message found"}}`

func stateSubject(key string) string { return "$KV." + bus.WebhookRedeliveryBucket + "." + key }

type guardFixture struct {
	stream string

	mu      sync.Mutex
	answers map[string]map[string][]string
	lost    int
}

func (f *guardFixture) RequestWithContext(_ context.Context, subject string, data []byte) (*natsgo.Msg, error) {
	var request struct {
		SubjectsFilter string `json:"subjects_filter"`
		LastBySubject  string `json:"last_by_subj"`
	}
	if err := json.Unmarshal(data, &request); err != nil {
		return nil, fmt.Errorf("decode the guard's request to %s: %w", subject, err)
	}
	var kind, of string
	switch subject {
	case "$JS.API." + guardStreamInfo + "." + f.stream:
		kind, of = guardStreamInfo, request.SubjectsFilter
	case "$JS.API." + guardMessageGet + "." + f.stream:
		kind, of = guardMessageGet, request.LastBySubject
	default:
		return nil, fmt.Errorf("the fixture answers stream %s's filtered info and last messages, not %s %s", f.stream, subject, data)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.lost > 0 {
		f.lost--
		return nil, bus.ErrRequestLostWithConnection
	}
	answers := f.answers[of][kind]
	if len(answers) == 0 {
		return nil, fmt.Errorf("the fixture holds no answer to %s for %s", subject, of)
	}
	if len(answers) > 1 {
		f.answers[of][kind] = answers[1:]
	}
	return &natsgo.Msg{Subject: subject, Data: []byte(answers[0])}, nil
}

func guardLeaderInfo(t *testing.T, stream, subject string, listed bool) string {
	t.Helper()
	state := map[string]any{
		"messages": 4, "bytes": 812, "first_seq": 3, "first_ts": "2026-12-24T00:00:00Z",
		"last_seq": 6, "last_ts": "2026-12-24T00:00:05Z", "num_subjects": 4, "consumer_count": 0,
	}
	total := 0
	if listed {
		state["subjects"] = map[string]uint64{subject: 1}
		total = 1
	}
	peer := func(name string) map[string]any {
		return map[string]any{"name": name, "current": true, "active": 1_000_000, "lag": 0}
	}
	answer, err := json.Marshal(map[string]any{
		"type":    "io.nats.jetstream.api.v1.stream_info_response",
		"total":   total,
		"offset":  0,
		"limit":   100_000,
		"config":  map[string]any{"name": stream, "num_replicas": 3, "storage": "file"},
		"created": "2026-12-24T00:00:00Z",
		"state":   state,
		"cluster": map[string]any{
			"name":         "hub",
			"leader":       "hub-1",
			"leader_since": "2026-12-24T00:00:01Z",
			"replicas":     []map[string]any{peer("hub-0"), peer("hub-2")},
		},
		"ts": "2026-12-24T00:00:06Z",
	})
	if err != nil {
		t.Fatalf("encode the leader's filtered stream info: %v", err)
	}
	return string(answer)
}

func guardSeries(t *testing.T, registry *metrics.Registry, stream, writer string) (int64, bool) {
	t.Helper()
	const name = "envoy_unreadable_subject_total"
	series := fmt.Sprintf("%s{stream=%q,writer=%q} ", name, stream, writer)
	for line := range strings.SplitSeq(string(registry.Text(name)), "\n") {
		if value, ok := strings.CutPrefix(line, series); ok {
			count, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("read %q: %v", line, err)
			}
			return count, true
		}
	}
	return 0, false
}

func unreadableKeys(t *testing.T, keys ...string) *guardFixture {
	t.Helper()
	fixture := &guardFixture{stream: stateStream, answers: map[string]map[string][]string{}}
	for _, key := range keys {
		subject := stateSubject(key)
		fixture.answers[subject] = map[string][]string{
			guardStreamInfo: {guardLeaderInfo(t, stateStream, subject, true)},
			guardMessageGet: {guardNoMessage},
		}
	}
	return fixture
}

func guardedSweeper(t *testing.T, fixture *guardFixture) (*Sweeper, *metrics.Registry) {
	t.Helper()
	conn := testnats.Connect(t, testnats.URL(t))
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	registry := metrics.New()
	s := &Sweeper{Logger: slog.New(slog.DiscardHandler), Unreadable: bus.RegisterUnreadableSubjects(registry), guardRequests: fixture, Open: func(ctx context.Context) (bus.KeyValue, error) {
		return OpenState(ctx, conn, js, 1)
	}}
	if err := s.openState(testwait.Context(t)); err != nil {
		t.Fatalf("open the sweep's bucket: %v", err)
	}
	if count, exported := guardSeries(t, registry, stateStream, stateWriter); !exported || count != 0 {
		t.Fatalf("before any write the series of the redelivery writer reads %d, exported %t; want it exported at 0", count, exported)
	}
	return s, registry
}

func TestExpectEmptyWritesUseTheGuard(t *testing.T) {
	t.Parallel()
	t.Run("A13", func(t *testing.T) {
		const guid = "guid-guarded-claim"
		s, registry := guardedSweeper(t, unreadableKeys(t, (&Sweeper{}).recordKey(guid)))

		claim := record{InFlight: true, ClaimedAt: time.Now().UTC(), Delivery: githubapp.Delivery{GUID: guid}}
		revision, claimed, err := s.putRecord(guid, claim, 0)
		if claimed || !errors.Is(err, bus.ErrUnreadableSubject) {
			t.Fatalf("the first claim over a subject the leader lists and cannot read answered revision %d, claimed %t, %v; want the bucket unavailable (bus.ErrUnreadableSubject), not claimed elsewhere", revision, claimed, err)
		}
		if _, err := s.state.Get(s.recordKey(guid)); !errors.Is(err, natsgo.ErrKeyNotFound) {
			t.Fatalf("reading the record after the refused claim answered %v, want none: the claim was sent over an unreadable subject", err)
		}
		if count, _ := guardSeries(t, registry, stateStream, stateWriter); count != 1 {
			t.Fatalf("the series of the redelivery writer reads %d, want 1", count)
		}
	})
	t.Run("A13_reader", func(t *testing.T) {
		const guid, absent = "guid-guarded-read", "guid-never-written"
		fixture := unreadableKeys(t, (&Sweeper{}).recordKey(guid), (&Sweeper{}).key(cursorKey))
		never := stateSubject((&Sweeper{}).recordKey(absent))
		fixture.answers[never] = map[string][]string{guardStreamInfo: {guardLeaderInfo(t, stateStream, never, false)}}
		s, registry := guardedSweeper(t, fixture)

		if current, revision, err := s.readRecord(guid); err == nil {
			t.Fatalf("the read of a record the leader lists and cannot read answered %+v at revision %d, want it unavailable, not absent: a sweep would start the delivery over", current, revision)
		}
		if cursor, revision, err := s.readCursor(); err == nil {
			t.Fatalf("the read of a cursor the leader lists and cannot read answered %+v at revision %d, want it unavailable, not absent: a sweep would list from the start", cursor, revision)
		}
		if count, _ := guardSeries(t, registry, stateStream, stateWriter); count != 2 {
			t.Fatalf("the series of the redelivery writer reads %d after two unreadable reads, want 2", count)
		}
		if current, revision, err := s.readRecord(absent); err != nil || revision != 0 || current.open() {
			t.Fatalf("the read of a record the leader does not list answered %+v at revision %d, %v; want it absent", current, revision, err)
		}
	})
	t.Run("A13_reconnect", func(t *testing.T) {
		const guid = "guid-over-a-reconnect"
		key := (&Sweeper{}).recordKey(guid)
		fixture := &guardFixture{stream: stateStream, answers: map[string]map[string][]string{
			stateSubject(key): {guardStreamInfo: {guardLeaderInfo(t, stateStream, stateSubject(key), false)}},
		}}
		s, _ := guardedSweeper(t, fixture)
		waits := 0
		s.state.reconnected = func(error) bool { waits++; return true }

		fixture.lost = 1
		if current, revision, err := s.readRecord(guid); err != nil || revision != 0 || waits != 1 {
			t.Fatalf("the read whose confirmation the connection lost answered %+v at revision %d, %v after %d waits; want it absent after one", current, revision, err, waits)
		}
		fixture.lost = 1
		claim := record{InFlight: true, ClaimedAt: time.Now().UTC(), Delivery: githubapp.Delivery{GUID: guid}}
		if _, claimed, err := s.putRecord(guid, claim, 0); err != nil || !claimed || waits != 2 {
			t.Fatalf("the first claim whose guard's read the connection lost answered claimed %t, %v after %d waits; want it claimed after one more", claimed, err, waits)
		}
	})
}
