//go:build testhooks

package session

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func newReapHeartbeatRig(t *testing.T, chunked bool) *reapHeartbeatRig {
	t.Helper()
	stamp := clocktest.New(time.Now().Truncate(time.Millisecond))
	r := &reapHeartbeatRig{client: setupNATS(t), stamp: stamp, knownWrites: &reapKnownWrites{}, deletes: &reapEntryDelete{}, met: metrics.New(), logs: &lockedWriter{}}
	r.counter = r.met.NewCounter("envoy_known_session_reap_writes_total", "Known-record bucket writes sent by the session reaper.")
	r.registry = reapingRegistry(t, r.client, &clock{}, WithSessionClock(stamp.Now), WithSessionLogger(slog.New(slog.NewTextHandler(r.logs, nil))), WithSessionBucketWrap(r.deletes.wrap))
	r.known = openKnownOn(t, r.client.Conn, stamp.Now, WithKnownSessionTimers(clocktest.New(stamp.Now())), WithKnownSessionBucketWrap(r.knownWrites.wrap),
		WithKnownSessionTouches(KnownSessionTouches{Sessions: func() []ListedSession { return nil }, Ready: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }}))
	r.knownRows = rawKnown(t, r.client.Conn)
	var err error
	r.entries, err = r.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	topics := []string{"notifications.team.reap"}
	if chunked {
		topics = kvchunktest.Topics("reap", 4000)
	}
	if err := r.known.RecordWithin(testwait.Context(t), KnownSession{SessionID: "ses_reap_heartbeat", Title: "record kept after the entry", Topics: topics}, nil); err != nil {
		t.Fatal(err)
	}
	if chunked {
		kvchunktest.HeadLayout(t, r.knownRows, "ses_reap_heartbeat")
	}
	stamp.Advance(45 * time.Minute)
	if err := r.registry.Put("ses_reap_heartbeat", SessionEntry{MachineID: "test-machine", Port: 1}); err != nil {
		t.Fatal(err)
	}
	r.heartbeat = stamp.Now().UnixMilli()
	stamp.Advance(3 * time.Minute)
	r.knownWrites.sent.Store(0)
	r.knownWrites.stored.Store(0)
	return r
}

func TestTheReaperWritesTheDeletedEntrysHeartbeatBeforeTheDelete(t *testing.T) {
	t.Parallel()
	r := newReapHeartbeatRig(t, false)
	r.deletes.before = func() {
		if got := r.record(t).LastSeen; got != r.heartbeat {
			t.Errorf("known last_seen at the entry delete = %d, want %d written before the delete", got, r.heartbeat)
		}
	}
	if got := r.reap(t); got != 1 {
		t.Errorf("reaped %d entries, want 1", got)
	}
	if r.deletes.calls.Load() != 1 {
		t.Errorf("entry deletes = %d, want 1", r.deletes.calls.Load())
	}
	if _, err := r.entries.Get("ses_reap_heartbeat"); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Errorf("entry after reap = %v, want absent", err)
	}
	r.requireHeartbeat(t, r.heartbeat)
}

func TestAnUnfencedCandidateGetsTheJudgedEntrysHeartbeat(t *testing.T) {
	t.Parallel()
	r := newReapHeartbeatRig(t, false)
	// Hold an older candidate in the copy while the bucket gets a newer entry. A read whose
	// epoch differs from the handle's cannot fence that candidate, so the pass must judge again.
	r.registry.StopWatch()
	r.registry.mu.Lock()
	_, epoch := r.registry.watcher.Handle()
	r.registry.cache.BeginRead(kvwatch.Read{Epoch: epoch + 1})
	r.registry.mu.Unlock()
	judged := r.heartbeat + (20 * time.Minute).Milliseconds()
	value, err := json.Marshal(SessionEntry{SessionID: "ses_reap_heartbeat", MachineID: "test-machine", Port: 1, UpdatedAt: judged})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.entries.Put("ses_reap_heartbeat", value); err != nil {
		t.Fatal(err)
	}
	r.stamp.Advance(25 * time.Minute)
	candidates := r.registry.goneCandidates(r.stamp.Now())
	if len(candidates) != 1 || candidates[0].revision != 0 || judged-candidates[0].lastSeen <= (10*time.Minute).Milliseconds() {
		t.Fatalf("unfenced candidates = %+v, judged heartbeat %d; want an unfenced candidate more than 10 minutes older", candidates, judged)
	}
	if got := r.reap(t); got != 1 {
		t.Errorf("reaped %d entries, want the newer entry judged gone", got)
	}
	r.requireHeartbeat(t, judged)
}

func TestAKnownRecordWithALaterLastSeenIsNotWritten(t *testing.T) {
	t.Parallel()
	r := newReapHeartbeatRig(t, false)
	record := r.record(t)
	record.LastSeen = r.heartbeat + time.Minute.Milliseconds()
	value, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.knownRows.Put(record.SessionID, value); err != nil {
		t.Fatal(err)
	}
	before := r.knownSequence(t)
	if got := r.reap(t); got != 1 {
		t.Errorf("reaped %d entries, want 1", got)
	}
	r.requireHeartbeat(t, record.LastSeen)
	if got := r.knownSequence(t); got != before || r.knownWrites.sent.Load() != 0 {
		t.Errorf("known sequence %d -> %d, sends %d; want no write of a later last_seen", before, got, r.knownWrites.sent.Load())
	}
	if got := counterValue(t, r.met, "envoy_known_session_reap_writes_total"); got != 0 {
		t.Errorf("reap known counter = %d, want 0", got)
	}
}

func TestAReapWhoseKnownWriteDoesNotLandKeepsTheEntry(t *testing.T) {
	t.Parallel()
	r := newReapHeartbeatRig(t, false)
	before := r.record(t).LastSeen
	refusal := errors.New("the known bucket refuses this write")
	r.knownWrites.beforeHead = func() error { return refusal }
	if got := r.reap(t); got != 0 {
		t.Errorf("reaped %d entries after the known write failed, want 0", got)
	}
	if _, err := r.entries.Get("ses_reap_heartbeat"); err != nil {
		t.Errorf("entry after failed known write = %v, want the entry kept", err)
	}
	if got := r.record(t).LastSeen; got != before {
		t.Errorf("failed write changed last_seen to %d, want %d", got, before)
	}
	if logs := r.logs.String(); !strings.Contains(logs, "level=WARN") || !strings.Contains(logs, refusal.Error()) || !strings.Contains(logs, "ses_reap_heartbeat") {
		t.Errorf("failed known write logged no warning naming the session and error: %s", logs)
	}
	attempts := r.knownWrites.sent.Load()
	if attempts == 0 {
		t.Error("the pass sent no attempt of the required known write")
	}
	r.knownWrites.beforeHead = nil
	if got := r.reap(t); got != 1 {
		t.Errorf("next pass reaped %d entries, want 1 after retrying the known write", got)
	}
	if r.knownWrites.sent.Load() <= attempts {
		t.Error("the next pass did not try the known write again")
	}
	r.requireHeartbeat(t, r.heartbeat)
}

func TestADeleteThatLosesAfterTheKnownWriteLeavesTheEntry(t *testing.T) {
	t.Parallel()
	r := newReapHeartbeatRig(t, false)
	r.deletes.before = func() {
		r.requireHeartbeat(t, r.heartbeat)
		value, err := json.Marshal(SessionEntry{SessionID: "ses_reap_heartbeat", MachineID: "returned-machine", Port: 2, UpdatedAt: r.stamp.Now().UnixMilli()})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.entries.Put("ses_reap_heartbeat", value); err != nil {
			t.Fatal(err)
		}
	}
	if got := r.reap(t); got != 0 {
		t.Errorf("reaped %d entries after the delete lost its fence, want 0", got)
	}
	entry, err := r.entries.Get("ses_reap_heartbeat")
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeEntry("ses_reap_heartbeat", entry.Value())
	if err != nil || decoded.MachineID != "returned-machine" {
		t.Errorf("entry after the delete lost = %+v, %v; want the new registration kept", decoded, err)
	}
	r.requireHeartbeat(t, r.heartbeat)
}

// Another listener's delete of the session that lands while the reaper writes the session's last
// heartbeat into its known record (SessionReaper.Known, the delete's beforeDelete) is a delete this
// registry did not make: OnDelete reports it, so a consumer sweep keeps the consumer's name for its
// retry, and the reaper's delete, fenced on the revision it judged, takes nothing away.
func TestADeleteAnotherListenerMakesDuringTheReapersKnownWriteReachesOnDelete(t *testing.T) {
	t.Parallel()
	r := newReapHeartbeatRig(t, false)
	deletes := &lapseRecorder{}
	t.Cleanup(r.registry.OnDelete(deletes.record))
	changes, _ := watchSessionChanges(t, r.registry)
	var deleted atomic.Bool
	r.knownWrites.beforeHead = func() error {
		if deleted.CompareAndSwap(false, true) {
			if err := r.entries.Delete("ses_reap_heartbeat"); err != nil {
				t.Fatalf("another listener's delete of the entry: %v", err)
			}
			awaitSessionChange(t, changes, func(c sessionChange) bool { return c.sessionID == "ses_reap_heartbeat" && !c.live }, "the copy's removal of the entry another listener deleted")
		}
		return nil
	}
	if got := r.reap(t); got != 0 {
		t.Errorf("reaped %d entries, want 0: another listener deleted the entry first", got)
	}
	if !deleted.Load() {
		t.Fatal("the reaper wrote no known record, so no delete landed during that write")
	}
	if got := deletes.read(); !slices.Equal(got, []string{"ses_reap_heartbeat"}) {
		t.Errorf("OnDelete reported %v, want [ses_reap_heartbeat]: another listener's delete during the reaper's known-record write", got)
	}
}

func TestTheReapKnownWriteIsCountedForEachBucketWriteWhenItIsSent(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                       string
		chunked, lost, deleteLoses bool
	}{
		{name: "one message"}, {name: "record stored in chunks", chunked: true},
		{name: "answer lost after commit", lost: true}, {name: "entry delete loses", deleteLoses: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newReapHeartbeatRig(t, row.chunked)
			before := r.knownSequence(t)
			if row.lost {
				r.knownWrites.loseHead.Store(true)
			}
			if row.deleteLoses {
				r.deletes.before = func() {
					entry, err := r.entries.Get("ses_reap_heartbeat")
					if err != nil {
						t.Fatal(err)
					}
					if _, err := r.entries.Put(entry.Key(), entry.Value()); err != nil {
						t.Fatal(err)
					}
				}
			}
			reaped := r.reap(t)
			sent, stored, lost := r.knownWrites.sent.Load(), r.knownWrites.stored.Load(), r.knownWrites.lost.Load()
			// A record stored in chunks takes more than one stored write; how many depends on the
			// chunk size, which this test does not pin. A record of one message takes exactly one.
			if row.chunked && stored <= 1 {
				t.Errorf("known bucket stored %d writes for a record stored in chunks, want its chunks and its head stored apart", stored)
			}
			if !row.chunked && stored != 1 {
				t.Errorf("known bucket stored %d writes, want 1 for a record of one message", stored)
			}
			if committed := r.knownSequence(t) - before; committed != uint64(stored) {
				t.Errorf("known stream advanced %d, want %d stored attempts, including %d whose answer was lost", committed, stored, lost)
			}
			count := counterValue(t, r.met, "envoy_known_session_reap_writes_total")
			if count != sent || count == 0 {
				t.Errorf("reap known counter = %d, want %d distinct bucket sends, not one per record or per successful answer", count, sent)
			}
			if row.lost && lost != 1 {
				t.Errorf("lost answers = %d, want 1 stored head with its answer lost", lost)
			}
			wantReaped := 1
			if row.deleteLoses {
				wantReaped = 0
			}
			if !row.lost && reaped != wantReaped {
				t.Errorf("reaped %d, want %d with delete loses %t", reaped, wantReaped, row.deleteLoses)
			}
			r.requireHeartbeat(t, r.heartbeat)
			got, want := r.record(t).Topics, counterReapTopics(row.chunked)
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Error("reap known write changed the record's topics")
			}
		})
	}
}
