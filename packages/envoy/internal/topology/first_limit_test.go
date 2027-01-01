package topology_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

func (s *single) fill(t *testing.T, stream string, messages int) nats.StreamState {
	t.Helper()
	for n := range messages {
		if _, err := s.admin.Publish(fmt.Sprintf("test.%s.%d", stream, n), make([]byte, 1024), nats.Context(testwait.Context(t))); err != nil {
			t.Fatalf("publish message %d to %s: %v", n, stream, err)
		}
	}
	return s.state(t, stream)
}

func (s *single) state(t *testing.T, stream string) nats.StreamState {
	t.Helper()
	info, err := s.admin.StreamInfo(stream, nats.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("read stream %s: %v", stream, err)
	}
	return info.State
}

// The first byte or message limit of a stream is set where the stream refuses a new message when it is
// full and holds at most 70% of the limit, and nothing it holds is deleted. Past 70% it is left unset
// and owed with both numbers, and on a stream that discards old messages it is refused however little
// that holds, since such a stream meets its limit by deleting.
func TestApplySetsAFirstLimitWhereTheStreamRefusesWhenFullAndHasRoom(t *testing.T) {
	t.Parallel()
	const (
		held               = 70
		set, owed, refused = "set", "owed", "refused"
	)
	limitBytes := func(c *nats.StreamConfig, limit uint64) { c.MaxBytes = int64(limit) }
	limitMessages := func(c *nats.StreamConfig, limit uint64) { c.MaxMsgs = int64(limit) }
	heldBytes := func(state nats.StreamState) uint64 { return state.Bytes }
	heldMessages := func(state nats.StreamState) uint64 { return state.Msgs }
	for _, row := range []struct {
		name, field string
		discard     nats.DiscardPolicy
		set         func(*nats.StreamConfig, uint64)
		stored      func(nats.StreamState) uint64
		limit       func(stored uint64) uint64
		outcome     string
	}{
		{"bytes at 70%", "max_bytes", nats.DiscardNew, limitBytes, heldBytes, func(stored uint64) uint64 { return (stored*10 + 6) / 7 }, set},
		{"bytes past 70%", "max_bytes", nats.DiscardNew, limitBytes, heldBytes, func(stored uint64) uint64 { return (stored*10 - 1) / 7 }, owed},
		{"messages at 70%", "max_msgs", nats.DiscardNew, limitMessages, heldMessages, func(uint64) uint64 { return 100 }, set},
		{"messages past 70%", "max_msgs", nats.DiscardNew, limitMessages, heldMessages, func(uint64) uint64 { return 99 }, owed},
		{"bytes of a stream that discards", "max_bytes", nats.DiscardOld, limitBytes, heldBytes, func(stored uint64) uint64 { return stored * 100 }, refused},
		{"messages of a stream that discards", "max_msgs", nats.DiscardOld, limitMessages, heldMessages, func(uint64) uint64 { return 10_000 }, refused},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := startServer(t, 1<<30)
			store := plainRow("LIMITED", 512<<20)
			store.Stream.Discard = row.discard
			deployed := store.Config()
			if row.field == "max_bytes" {
				deployed.MaxBytes = -1
			}
			s.make(t, deployed)
			before := s.fill(t, "LIMITED", held)
			stored := row.stored(before)
			limit := row.limit(stored)
			row.set(store.Stream, limit)

			hub := &sentRequests{Requester: s.api}
			changes, err := reconcile.Apply(testwait.Context(t), hub, []topology.Store{store}, reconcile.Options{MakeMissing: true})
			if after := s.state(t, "LIMITED"); after.Msgs != before.Msgs || after.Bytes != before.Bytes {
				t.Fatalf("after the apply the stream holds %d messages of %d bytes, want the %d of %d it held", after.Msgs, after.Bytes, before.Msgs, before.Bytes)
			}
			if row.outcome == set {
				want := []reconcile.Change{{Stream: "LIMITED", Field: row.field, From: "-1", To: fmt.Sprint(limit)}}
				if err != nil || !slices.Equal(changes, want) {
					t.Fatalf("apply with %d stored under a limit of %d returned %v (%v), want %v", stored, limit, changes, err, want)
				}
				return
			}
			if slices.Contains(hub.subjects, "$JS.API.STREAM.UPDATE.LIMITED") {
				t.Fatal("apply sent an update of the stream whose first limit it left unset")
			}
			if row.outcome == owed {
				want := map[changeKey]reconcile.Owing{{"LIMITED", "", row.field}: reconcile.OwedFirstLimit}
				if err != nil || len(changes) != 1 || !maps.Equal(owings(changes), want) {
					t.Fatalf("apply with %d stored under a limit of %d returned %v (%v), want the first limit owed alone", stored, limit, changes, err)
				}
				if why := changes[0].Owed; !strings.Contains(why, fmt.Sprint(stored)) || !strings.Contains(why, fmt.Sprint(limit)) {
					t.Fatalf("the first limit is owed as %q, want the %d stored and the limit of %d in it", why, stored, limit)
				}
				return
			}
			got := findingsOf(err)
			if keys := refusedKeys(got); !slices.Equal(keys, []changeKey{{"LIMITED", "", row.field}}) || len(changes)+len(got.missing)+len(got.rooms)+len(got.other) > 0 {
				t.Fatalf("apply with %d stored under a limit of %d returned %v (%v), want the first limit refused alone", stored, limit, changes, err)
			}
		})
	}
}

// A stream that discards old messages turns to refusing new ones in the one update that raises its
// limit, so no moment stands between them in which the full stream would refuse, and it keeps every
// message it held.
func TestApplyTurnsADiscardingStreamToRefusingInTheUpdateThatRaisesIt(t *testing.T) {
	t.Parallel()
	s := startServer(t, 1<<30)
	row := plainRow("TURNED", 1<<20)
	deployed := row.Config()
	deployed.Discard, deployed.MaxBytes = nats.DiscardOld, 64<<10
	s.make(t, deployed)
	before := s.fill(t, "TURNED", 100)
	if before.Msgs == 100 {
		t.Fatalf("the stream holds all 100 messages in %d bytes, want it full and discarding", before.Bytes)
	}
	hub := &sentRequests{Requester: s.api}
	changes, err := reconcile.Apply(testwait.Context(t), hub, []topology.Store{row}, reconcile.Options{MakeMissing: true})
	if err != nil || !slices.Equal(changeKeys(changes), []changeKey{{"TURNED", "", "discard"}, {"TURNED", "", "max_bytes"}}) {
		t.Fatalf("apply returned %v (%v), want the discard rule and the byte limit set", changes, err)
	}
	updates := 0
	for _, subject := range hub.subjects {
		if subject == "$JS.API.STREAM.UPDATE.TURNED" {
			updates++
		}
	}
	if updates != 1 {
		t.Fatalf("apply sent %d updates of the stream, want one", updates)
	}
	if after := s.state(t, "TURNED"); after.Msgs != before.Msgs || after.FirstSeq != before.FirstSeq {
		t.Fatalf("after the apply the stream holds %d messages from sequence %d, want its %d from %d", after.Msgs, after.FirstSeq, before.Msgs, before.FirstSeq)
	}
	if after := s.fill(t, "TURNED", 1); after.Msgs != before.Msgs+1 {
		t.Fatalf("after one more message the stream holds %d, want %d", after.Msgs, before.Msgs+1)
	}
}

// Turning per-message TTLs on makes nats-server read every stored message while it holds the stream, and
// nobody has measured for how long, so Apply does it on an empty stream alone.
func TestApplyTurnsPerMessageTTLsOnOnlyWhereTheStreamIsEmpty(t *testing.T) {
	t.Parallel()
	for _, messages := range []int{0, 1} {
		t.Run(fmt.Sprintf("%d messages", messages), func(t *testing.T) {
			t.Parallel()
			s := startServer(t, 1<<30)
			row := plainRow("EXPIRING", 2<<20)
			row.Stream.AllowMsgTTL = true
			deployed := row.Config()
			deployed.AllowMsgTTL, deployed.MaxBytes = false, 1<<20
			s.make(t, deployed)
			s.fill(t, "EXPIRING", messages)
			changes, err := reconcile.Apply(testwait.Context(t), s.api, []topology.Store{row}, reconcile.Options{MakeMissing: true})
			got := findingsOf(err)
			config, _ := s.streamConfig(t, "EXPIRING")
			if config.MaxBytes != 2<<20 {
				t.Fatalf("after the apply the byte limit is %d, want its row's", config.MaxBytes)
			}
			if messages == 0 {
				if err != nil || !config.AllowMsgTTL || len(changes) != 2 {
					t.Fatalf("on an empty stream apply returned %v (%v) and left per-message TTLs %t, want them on", changes, err, config.AllowMsgTTL)
				}
				return
			}
			if keys := refusedKeys(got); config.AllowMsgTTL || !slices.Equal(keys, []changeKey{{"EXPIRING", "", "allow_msg_ttl"}}) || len(changes) != 1 {
				t.Fatalf("on a stream that holds a message apply returned %v (%v) and left per-message TTLs %t, want them refused and off", changes, err, config.AllowMsgTTL)
			}
		})
	}
}
