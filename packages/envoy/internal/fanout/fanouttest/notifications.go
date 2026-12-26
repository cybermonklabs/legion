//go:build unix

package fanouttest

import (
	"encoding/json"
	"errors"
	"maps"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// An operator's changes of ENVOY_NOTIFICATIONS' configuration, which refuses every delete and purge
// (declared): only age takes a message from it, and only a higher byte limit gives a full stream
// room. Each goes through JetStream's own STREAM.UPDATE with the configuration the stream's
// information holds, which keeps the source of envoy_context_records whole: nats.go's
// configuration has no field for the source's consumer (ContextHeadsOf).

// AgeGap is the time a test leaves between the newest message AgeOut takes from
// ENVOY_NOTIFICATIONS and the oldest it keeps; half of it is the time AgeOut has to give the
// stream its age back before age takes the kept message too.
const AgeGap = 2 * time.Second

// AwaitAgeGap waits until ENVOY_NOTIFICATIONS' newest message, read again at its leader as the
// operators ops after each wait, is AgeGap old, so the message a test stores next is one AgeOut can
// keep while it takes the one before, whatever another writer stored meanwhile.
func AwaitAgeGap(t testing.TB, ops Operators) {
	t.Helper()
	leader := ops.Leader(bus.Stream)
	testwait.Until(t, bus.Stream+"'s newest message to be "+AgeGap.String()+" old", func() (time.Duration, bool) {
		status, err := leader.StreamStatus(testnats.Context(t), bus.Stream, "")
		if err != nil {
			t.Fatalf("read %s at its leader: %v", bus.Stream, err)
		}
		if status.LastSequence == 0 {
			return 0, true
		}
		newest, err := leader.MessageAt(testnats.Context(t), bus.Stream, status.LastSequence)
		if err != nil {
			t.Fatalf("read %s's newest message at %d: %v", bus.Stream, status.LastSequence, err)
		}
		age := time.Since(newest.Time)
		return age, age >= AgeGap
	})
}

// AgeOut takes every message below seq from ENVOY_NOTIFICATIONS by age, as the stream's age limit
// takes its oldest messages, reading and configuring it as the operators ops: it shortens the
// stream's age, and its duplicate window with it, to between the ages of the messages at seq-1 and
// at seq, waits until the stream's first sequence, read at its leader, is seq, and gives the stream
// its age and window back. The test stores the message at seq AgeGap or more after the one at seq-1
// (AwaitAgeGap). Where the stream holds no message at seq, its newest is at seq-1: AgeOut waits
// until that one is AgeGap old, and age takes every message the stream holds.
func AgeOut(t testing.TB, ops Operators, seq uint64) {
	t.Helper()
	leader := ops.Leader(bus.Stream)
	ctx := testnats.Context(t)
	taken, err := leader.MessageAt(ctx, bus.Stream, seq-1)
	if err != nil {
		t.Fatalf("read %s's message at %d, the newest that age is to take: %v", bus.Stream, seq-1, err)
	}
	kept, err := leader.MessageAt(ctx, bus.Stream, seq)
	switch {
	case errors.Is(err, bus.ErrNoMessage):
		time.Sleep(time.Until(taken.Time.Add(AgeGap)))
		kept.Time = time.Now()
	case err != nil:
		t.Fatalf("read %s's message at %d, the oldest that age is to keep: %v", bus.Stream, seq, err)
	case kept.Time.Sub(taken.Time) < AgeGap:
		t.Fatalf("%s stored its message at %d %v after the one at %d, below AgeGap (%v): age cannot take the one and keep the other", bus.Stream, seq, kept.Time.Sub(taken.Time), seq-1, AgeGap)
	}
	age := time.Since(kept.Time) + AgeGap/2
	declared := notificationsConfig(t, ops)
	short := maps.Clone(declared)
	short["max_age"] = nanoseconds(age)
	short["duplicate_window"] = nanoseconds(age)
	apiRequest(t, ops.Conn(bus.Stream), "$JS.API.STREAM.UPDATE."+bus.Stream, short)
	first := func() uint64 {
		status, err := leader.StreamStatus(testnats.Context(t), bus.Stream, "")
		if err != nil {
			t.Fatalf("read %s at its leader: %v", bus.Stream, err)
		}
		return status.FirstSequence
	}
	testwait.Until(t, "age to take "+bus.Stream+"'s messages below "+strconv.FormatUint(seq, 10), func() (uint64, bool) {
		got := first()
		return got, got >= seq
	})
	apiRequest(t, ops.Conn(bus.Stream), "$JS.API.STREAM.UPDATE."+bus.Stream, declared)
	if got := first(); got != seq {
		t.Fatalf("%s's first sequence is %d once its age is back, want %d: age took a message it was to keep", bus.Stream, got, seq)
	}
}

// LiftNotificationsByteLimit takes ENVOY_NOTIFICATIONS' byte limit away as the operators ops, as
// an operator gives the full stream room: it takes writes again and keeps every message it held.
func LiftNotificationsByteLimit(t testing.TB, ops Operators) {
	t.Helper()
	config := notificationsConfig(t, ops)
	config["max_bytes"] = json.RawMessage("-1")
	apiRequest(t, ops.Conn(bus.Stream), "$JS.API.STREAM.UPDATE."+bus.Stream, config)
}

// DenyNotificationsDeletes makes ENVOY_NOTIFICATIONS refuse deletes and purges again, as its
// declared settings do, as the operators ops. A case made with Options.NotificationsAllowDeletes
// calls it once its own delete has made the gap and before an owner reads the stream, so the
// owner, its claim check among its reads, meets production's settings. No update takes the refusal
// back (nats-server refuses one that cancels deny_delete or deny_purge).
func DenyNotificationsDeletes(t testing.TB, ops Operators) {
	t.Helper()
	config := notificationsConfig(t, ops)
	config["deny_delete"], config["deny_purge"] = json.RawMessage("true"), json.RawMessage("true")
	apiRequest(t, ops.Conn(bus.Stream), "$JS.API.STREAM.UPDATE."+bus.Stream, config)
}

// LimitNotificationsMessageSize makes ENVOY_NOTIFICATIONS refuse each message whose header and
// body together pass size bytes, as the operators ops, and returns the restore of the limit the
// stream held, which the test calls once.
func LimitNotificationsMessageSize(t testing.TB, ops Operators, size int32) (restore func()) {
	t.Helper()
	declared := notificationsConfig(t, ops)
	limited := maps.Clone(declared)
	limited["max_msg_size"] = json.RawMessage(strconv.FormatInt(int64(size), 10))
	apiRequest(t, ops.Conn(bus.Stream), "$JS.API.STREAM.UPDATE."+bus.Stream, limited)
	return func() {
		t.Helper()
		apiRequest(t, ops.Conn(bus.Stream), "$JS.API.STREAM.UPDATE."+bus.Stream, declared)
	}
}

// ReidentifyNotifications gives ENVOY_NOTIFICATIONS identity in place, as the operators ops, with
// the recovery record of a restore that kept the stream and its durables: recoveryID, the identity
// it held as the previous one and its last sequence, read at its leader, as restored_through. It
// returns the record as a link of the stream's chain.
func ReidentifyNotifications(t testing.TB, ops Operators, identity, recoveryID string) listenerwire.RecoveryLink {
	t.Helper()
	config := notificationsConfig(t, ops)
	var metadata map[string]string
	if err := json.Unmarshal(config["metadata"], &metadata); err != nil {
		t.Fatalf("read %s's metadata: %v", bus.Stream, err)
	}
	status, err := ops.Leader(bus.Stream).StreamStatus(testnats.Context(t), bus.Stream, "")
	if err != nil {
		t.Fatalf("read %s at its leader: %v", bus.Stream, err)
	}
	link := listenerwire.RecoveryLink{RecoveryID: recoveryID, From: metadata[bus.StreamIDMetadataKey], To: identity, RestoredThrough: status.LastSequence}
	raw, err := json.Marshal(recorded(t, metadata, link))
	if err != nil {
		t.Fatalf("encode %s's metadata: %v", bus.Stream, err)
	}
	config["metadata"] = raw
	apiRequest(t, ops.Conn(bus.Stream), "$JS.API.STREAM.UPDATE."+bus.Stream, config)
	return link
}

// notificationsConfig is the configuration ENVOY_NOTIFICATIONS' information holds, each field as
// the server wrote it.
func notificationsConfig(t testing.TB, ops Operators) map[string]json.RawMessage {
	t.Helper()
	return configOf(t, ops, bus.Stream)
}

// configOf is the configuration stream's information holds, each field as the server wrote it,
// read as the operator of its store account.
func configOf(t testing.TB, ops Operators, stream string) map[string]json.RawMessage {
	t.Helper()
	var info struct {
		Config map[string]json.RawMessage `json:"config"`
	}
	apiAnswer(t, ops.Conn(stream), "$JS.API.STREAM.INFO."+stream, nil, &info)
	if info.Config == nil {
		t.Fatalf("%s's information holds no configuration", stream)
	}
	return info.Config
}

// nanoseconds is d as JetStream's configuration writes a duration.
func nanoseconds(d time.Duration) json.RawMessage {
	return json.RawMessage(strconv.FormatInt(int64(d), 10))
}
