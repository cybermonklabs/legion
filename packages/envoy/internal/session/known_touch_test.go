package session

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk/kvchunktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go"
)

type knownTouchRig struct {
	known  *KnownSessions
	clock  *knownClock
	timers *clocktest.Fake
	kv     nats.KeyValue
}

func heartbeatingAt(clk *knownClock, ids ...string) func() []ListEntry {
	return func() []ListEntry {
		listed := make([]ListEntry, 0, len(ids))
		for _, id := range ids {
			now := clk.Now().UnixMilli()
			listed = append(listed, ListEntry{SessionID: id, SessionEntry: SessionEntry{UpdatedAt: now, CredentialAt: now}})
		}
		return listed
	}
}

func newKnownTouchRig(t *testing.T, ids ...string) knownTouchRig {
	t.Helper()
	return newKnownTouchRigOn(t, setupHeldNATS(t).Conn, ids...)
}

func newKnownTouchRigOn(t *testing.T, conn *nats.Conn, ids ...string) knownTouchRig {
	t.Helper()
	return newKnownTouchRigListing(t, conn, func(clk *knownClock) func() []ListEntry { return heartbeatingAt(clk, ids...) })
}

func newKnownTouchRigListing(t *testing.T, conn *nats.Conn, listing func(clk *knownClock) func() []ListEntry) knownTouchRig {
	t.Helper()
	clk := &knownClock{at: time.Now().Truncate(time.Millisecond)}
	timers := clocktest.New(clk.Now())
	touches := KnownSessionTouches{Sessions: listing(clk), Ready: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }}
	known := openKnownOn(t, conn, clk.Now, WithKnownSessionTimers(timers), WithKnownSessionTouches(touches))
	timers.AwaitArmedAt(t, "the known store's hourly sweep", timers.Now().Add(time.Hour))
	return knownTouchRig{known, clk, timers, rawKnown(t, conn)}
}

func (r knownTouchRig) put(t *testing.T, record KnownSession) uint64 {
	t.Helper()
	value, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	revision, err := r.kv.Put(record.SessionID, value)
	if err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the copy to hold "+record.SessionID, func() bool {
		row, ok := r.known.Get(record.SessionID)
		return ok && reflect.DeepEqual(row, record)
	})
	return revision
}

func (r knownTouchRig) pass(t *testing.T) {
	t.Helper()
	next := r.timers.Now().Add(time.Hour)
	r.timers.AwaitArmedAt(t, "the next hourly pass", next)
	r.timers.Set(next)
	r.timers.AwaitArmedAt(t, "the hourly pass to finish", next.Add(time.Hour))
}

func (r knownTouchRig) read(t *testing.T, id string) KnownSession {
	t.Helper()
	record, found, err := r.known.Read(testwait.Context(t), id)
	if err != nil || !found {
		t.Fatalf("Read(%s) = %+v, %t, %v; want a known record", id, record, found, err)
	}
	return record
}

func (r knownTouchRig) requireTouched(t *testing.T, id string, revision uint64) KnownSession {
	t.Helper()
	record := r.read(t, id)
	entry, err := r.kv.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if record.LastSeen != r.clock.Now().UnixMilli() || entry.Revision() <= revision {
		t.Fatalf("%s after the sweep: last_seen %d, revision %d; want last_seen %d and revision past %d", id, record.LastSeen, entry.Revision(), r.clock.Now().UnixMilli(), revision)
	}
	return record
}

func (r knownTouchRig) passWithin(t *testing.T) {
	t.Helper()
	r.known.pass(testwait.Context(t))
}

func TestTheSweepTouchesOnlyTheDueRecordsOfSessionsOfItsMachineThatAreNotGone(t *testing.T) {
	t.Parallel()
	r := newKnownTouchRig(t, "ses_live", "ses_unresponsive", "ses_young")
	now := r.clock.Now()
	revisions := map[string]uint64{}
	for _, id := range []string{"ses_live", "ses_unresponsive", "ses_young", "ses_gone", "ses_other_machine"} {
		age := 24 * time.Hour
		if id == "ses_young" {
			age -= time.Minute
		}
		revisions[id] = r.put(t, KnownSession{SessionID: id, Topics: []string{"notifications.team.touch"}, LastSeen: now.Add(-age).UnixMilli()})
	}
	wrapped := &touchWriteKV{KeyValue: r.kv}
	useKnownKV(t, r.known, wrapped)
	r.pass(t)
	if got := wrapped.calls.Load(); got != 2 {
		t.Errorf("due whole-record touches = %d; want exactly one each for live and unresponsive", got)
	}
	for _, id := range []string{"ses_live", "ses_unresponsive"} {
		r.requireTouched(t, id, revisions[id])
	}
	for _, id := range []string{"ses_young", "ses_gone", "ses_other_machine"} {
		entry, err := r.kv.Get(id)
		if err != nil || entry.Revision() != revisions[id] {
			t.Errorf("%s revision moved: %v, %v; want %d", id, entry, err, revisions[id])
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheSweepTouchesOnceAfterAStartAndThenEachHour(t *testing.T) {
	t.Parallel()
	t.Run("the known read completes first", knownTouchStartWithKnownReadFirst)
	t.Run("the session read completes before the bucket opens", knownTouchStartWithSessionReadFirst)
}

func knownTouchStartWithKnownReadFirst(t *testing.T) {
	t.Parallel()
	client := setupHeldNATS(t)
	clk := &knownClock{at: time.Now().Add(-25 * time.Hour).Truncate(time.Millisecond)}
	seed := openKnownOn(t, client.Conn, clk.Now, WithKnownSessionTimers(clocktest.New(clk.Now())))
	if err := register(t, seed, KnownSession{SessionID: "ses_start_touch", Topics: []string{"notifications.team.start"}}); err != nil {
		t.Fatal(err)
	}
	seed.StopWatch()
	clk.set(clk.Now().Add(25 * time.Hour))
	timers := clocktest.New(clk.Now())
	ready := make(chan struct{})
	var release sync.Once
	t.Cleanup(func() { release.Do(func() { close(ready) }) })
	known := openKnownOn(t, client.Conn, clk.Now, WithKnownSessionTimers(timers), WithKnownSessionTouches(KnownSessionTouches{
		Sessions: heartbeatingAt(clk, "ses_start_touch"),
		Ready: func(ctx context.Context) error {
			select {
			case <-ready:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	}))
	r := knownTouchRig{known, clk, timers, rawKnown(t, client.Conn)}
	entry, err := r.kv.Get("ses_start_touch")
	if err != nil {
		t.Fatal(err)
	}
	initial := entry.Revision()
	if got := r.read(t, "ses_start_touch"); got.LastSeen == clk.Now().UnixMilli() {
		t.Fatal("start touched before the session copy completed its first read")
	}
	release.Do(func() { close(ready) })
	testwait.Eventually(t, "the start pass to touch once both first reads completed, without a timer tick", func() bool {
		got, found, err := known.Read(testwait.Context(t), "ses_start_touch")
		return err == nil && found && got.LastSeen == clk.Now().UnixMilli()
	})
	r.requireTouched(t, "ses_start_touch", initial)
	before, err := r.kv.Get("ses_start_touch")
	if err != nil {
		t.Fatal(err)
	}
	for hour := 1; hour <= 25; hour++ {
		clk.set(clk.Now().Add(time.Hour))
		r.pass(t)
		after, err := r.kv.Get("ses_start_touch")
		if err != nil {
			t.Fatal(err)
		}
		if hour == 24 {
			r.requireTouched(t, "ses_start_touch", before.Revision())
		} else if after.Revision() != before.Revision() {
			t.Fatalf("hour %d touched a record younger than a day", hour)
		}
		before = after
	}
}

func knownTouchStartWithSessionReadFirst(t *testing.T) {
	t.Parallel()
	client := setupHeldNATS(t)
	clk := &knownClock{at: time.Now().Add(-25 * time.Hour).Truncate(time.Millisecond)}
	seed := openKnownOn(t, client.Conn, clk.Now, WithKnownSessionTimers(clocktest.New(clk.Now())))
	const id = "ses_late_known_read"
	if err := register(t, seed, KnownSession{SessionID: id, Topics: []string{"notifications.team.late_start"}}); err != nil {
		t.Fatal(err)
	}
	seed.StopWatch()
	raw, err := bus.OpenKeyValue(t.Context(), client.Conn, client.JS(), bus.KnownSessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	before, err := raw.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	clk.set(clk.Now().Add(25 * time.Hour))
	timers := clocktest.New(clk.Now())
	opts := knownSessionsOpts{
		now:   clk.Now,
		clock: timers,
		touches: KnownSessionTouches{
			Sessions: heartbeatingAt(clk, id),
			Ready:    func(context.Context) error { return nil },
		},
	}
	known := newKnownSessions(client.Conn, opts)
	t.Cleanup(known.StopWatch)
	go known.sweepUntilStopped()
	first := timers.Now().Add(time.Hour)
	timers.AwaitArmedAt(t, "the sweep while its bucket has not opened", first)
	clk.set(clk.Now().Add(time.Hour))
	timers.Set(first)
	timers.AwaitArmedAt(t, "the hourly pass to finish without the start pass's read", first.Add(time.Hour))
	if got, err := raw.Get(id); err != nil || got.Revision() != before.Revision() {
		t.Fatalf("a sweep touched before its bucket's completed first read: %v, %v", got, err)
	}
	known.startWatch(raw)
	if err := known.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the start touch after the late bucket's first read, without another tick", func() bool {
		got, found, err := known.Read(testwait.Context(t), id)
		return err == nil && found && got.LastSeen == clk.Now().UnixMilli()
	})
	r := knownTouchRig{known, clk, timers, raw.Legacy()}
	r.requireTouched(t, id, before.Revision())
}

// If this test fails because it is brittle, delete it.
func TestATouchWritesWhatTheLeaderHoldsAndMovesOnlyLastSeen(t *testing.T) {
	t.Parallel()
	r := newKnownTouchRig(t, "ses_leader_touch")
	old := KnownSession{SessionID: "ses_leader_touch", Title: "copy", Topics: []string{"notifications.team.copy"}, LastSeen: r.clock.Now().Add(-26 * time.Hour).UnixMilli(), Principal: "copy@example.com", PrincipalRecorded: true}
	r.put(t, old)
	leader := old
	leader.SessionID = "ses_touch_source"
	leader.Title, leader.Topics, leader.Capabilities, leader.Principal = "leader", []string{"notifications.team.leader"}, []string{"write"}, "leader@example.com"
	leader.LastSeen = r.clock.Now().Add(-25 * time.Hour).UnixMilli()
	value, err := json.Marshal(leader)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(value, &fields); err != nil {
		t.Fatal(err)
	}
	fields["newer_build_field"] = json.RawMessage(`{"kept":["every","key"]}`)
	value, err = json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	revision, err := r.kv.Put(old.SessionID, value)
	if err != nil {
		t.Fatal(err)
	}
	watcher := r.known.watch()
	_, epoch := watcher.Handle()
	r.known.mu.Lock()
	r.known.records.Put(watcher, epoch, old.SessionID, newKnownRow(old, kvchunk.Layout{}), revision+10000)
	r.known.mu.Unlock()
	r.pass(t)
	got := r.requireTouched(t, old.SessionID, revision)
	leader.LastSeen = r.clock.Now().UnixMilli()
	readView := leader
	readView.SessionID = old.SessionID
	if !reflect.DeepEqual(got, readView) {
		t.Fatalf("touch = %+v; want the leader's record %+v", got, readView)
	}
	entry, err := r.kv.Get(old.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	var kept map[string]json.RawMessage
	if err := json.Unmarshal(entry.Value(), &kept); err != nil {
		t.Fatal(err)
	}
	delete(fields, "last_seen")
	delete(kept, "last_seen")
	delete(fields, "session_id")
	delete(kept, "session_id")
	if !reflect.DeepEqual(kept, fields) {
		t.Fatalf("touch changed the leader's metadata: got %s; want %s", entry.Value(), value)
	}
	if _, found := r.known.Get(leader.SessionID); found {
		t.Fatal("touch installed the record under its stored id instead of its bucket key")
	}
}

type touchWriteKV struct {
	nats.KeyValue
	calls  atomic.Int64
	before func(string)
	active atomic.Int64
	max    atomic.Int64
}

func (kv *touchWriteKV) Update(key string, value []byte, revision uint64) (uint64, error) {
	return kv.update(key, func() (uint64, error) { return kv.KeyValue.Update(key, value, revision) })
}

func (kv *touchWriteKV) update(key string, write func() (uint64, error)) (uint64, error) {
	kv.calls.Add(1)
	active := kv.active.Add(1)
	defer kv.active.Add(-1)
	for previous := kv.max.Load(); active > previous && !kv.max.CompareAndSwap(previous, active); previous = kv.max.Load() {
	}
	if kv.before != nil {
		kv.before(key)
	}
	return write()
}

func TestATouchThatAnotherWriteBeatsKeepsTheOtherWrite(t *testing.T) {
	t.Parallel()
	r := newKnownTouchRig(t, "ses_touch_raced")
	old := KnownSession{SessionID: "ses_touch_raced", Topics: []string{"notifications.team.before"}, LastSeen: r.clock.Now().Add(-25 * time.Hour).UnixMilli()}
	r.put(t, old)
	winner := old
	winner.Title, winner.Principal, winner.PrincipalRecorded, winner.LastSeen = "registration won", "winner@example.com", true, r.clock.Now().UnixMilli()
	value, err := json.Marshal(winner)
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	wrapped := &touchWriteKV{KeyValue: r.kv, before: func(key string) {
		once.Do(func() {
			if _, err := r.kv.Put(key, value); err != nil {
				panic(err)
			}
		})
	}}
	useKnownKV(t, r.known, wrapped)
	r.pass(t)
	if got := wrapped.calls.Load(); got != 1 {
		t.Fatalf("the touch sent %d head attempts; want exactly one, beaten by the registration, with no retry", got)
	}
	if got := r.read(t, old.SessionID); !reflect.DeepEqual(got, winner) {
		t.Fatalf("record after the raced touch = %+v; want %+v", got, winner)
	}
}

func TestARecordTheLeaderHoldsYoungerThanADayGetsNoTouch(t *testing.T) {
	t.Parallel()
	r := newKnownTouchRig(t, "ses_leader_young", "ses_leader_due")
	old := r.clock.Now().Add(-25 * time.Hour).UnixMilli()
	behindCopy(t, r.known, "ses_leader_young", []string{"notifications.team.young"}, old, "leader@example.com", "copy@example.com")
	young := KnownSession{SessionID: "ses_leader_young", Topics: []string{"notifications.team.young"}, LastSeen: r.clock.Now().Add(-time.Hour).UnixMilli(), Principal: "leader@example.com", PrincipalRecorded: true}
	value, err := json.Marshal(young)
	if err != nil {
		t.Fatal(err)
	}
	youngRevision, err := r.kv.Put(young.SessionID, value)
	if err != nil {
		t.Fatal(err)
	}
	dueRevision := r.put(t, KnownSession{SessionID: "ses_leader_due", Topics: []string{"notifications.team.due"}, LastSeen: old})
	r.pass(t)
	r.requireTouched(t, "ses_leader_due", dueRevision)
	entry, err := r.kv.Get(young.SessionID)
	if err != nil || entry.Revision() != youngRevision {
		t.Fatalf("young leader record was touched: %v, %v; want revision %d", entry, err, youngRevision)
	}
	if got := r.read(t, young.SessionID); !reflect.DeepEqual(got, young) {
		t.Fatalf("young leader record = %+v; want %+v", got, young)
	}
}

func TestATouchMovesTheLastSeenOfARecordOnlyWhereTheRecordsScopeCoversTheRegistration(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		projects []string
		touched  bool
	}{
		{"a registration naming PRIV under a record naming PUB", []string{"PRIV"}, false},
		{"a registration naming PUB under a record naming PUB (control)", []string{"PUB"}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const id = "ses_touch_scope"
			r := newKnownTouchRigListing(t, setupHeldNATS(t).Conn, func(clk *knownClock) func() []ListEntry {
				return func() []ListEntry {
					now := clk.Now().UnixMilli()
					return []ListEntry{{SessionID: id, SessionEntry: SessionEntry{UpdatedAt: now, Projects: row.projects, BrokerToken: true, CredentialAt: now}}}
				}
			})
			record := KnownSession{
				SessionID: id, Topics: []string{"notifications.team.scope"}, LastSeen: r.clock.Now().Add(-25 * time.Hour).UnixMilli(),
				Principal: "owner@example.com", PrincipalRecorded: true, Scope: NewKnownScope("owner@example.com", TokenProjects{Named: []string{"PUB"}}),
			}
			revision := r.put(t, record)
			r.pass(t)
			if row.touched {
				r.requireTouched(t, id, revision)
				return
			}
			if entry, err := r.kv.Get(id); err != nil || entry.Revision() != revision {
				t.Errorf("the record's revision moved: %v, %v; want %d kept", entry, err, revision)
			}
			if got := r.read(t, id); got.LastSeen != record.LastSeen {
				t.Errorf("the record's last_seen = %d; want %d kept, not the heartbeat of a registration naming PRIV", got.LastSeen, record.LastSeen)
			}
		})
	}
}

func TestAPassMakesItsTouchesOneAtATime(t *testing.T) {
	t.Parallel()
	ids := []string{"ses_serial_a", "ses_serial_b", "ses_serial_c"}
	r := newKnownTouchRig(t, ids...)
	revisions := map[string]uint64{}
	for _, id := range ids {
		revisions[id] = r.put(t, KnownSession{SessionID: id, LastSeen: r.clock.Now().Add(-25 * time.Hour).UnixMilli()})
	}
	entered, release := make(chan string, len(ids)), make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	wrapped := &touchWriteKV{KeyValue: r.kv, before: func(id string) { entered <- id; <-release }}
	useKnownKV(t, r.known, wrapped)
	next := r.timers.Now().Add(time.Hour)
	r.timers.Set(next)
	testwait.Until(t, "the first serial touch or the completed hourly pass", func() (string, bool) {
		select {
		case id := <-entered:
			return id, true
		default:
		}
		if slices.ContainsFunc(r.timers.Armed(), func(at time.Time) bool { return at.Equal(next.Add(time.Hour)) }) {
			t.Fatal("the hourly pass completed without sending any of its due touches")
		}
		return "no touch has entered the bucket", false
	})
	if got := wrapped.calls.Load(); got != 1 {
		t.Errorf("%d writes entered while the first answer was held; want 1", got)
	}
	once.Do(func() { close(release) })
	r.timers.AwaitArmedAt(t, "all touches to finish", next.Add(time.Hour))
	if got := wrapped.max.Load(); got != 1 {
		t.Errorf("maximum simultaneous touch calls = %d; want 1", got)
	}
	if got := wrapped.calls.Load(); got != int64(len(ids)) {
		t.Errorf("touch calls = %d; want %d", got, len(ids))
	}
	for _, id := range ids {
		r.requireTouched(t, id, revisions[id])
	}
}

func TestALiveSessionUnchangedForThirtyOneDaysKeepsItsKnownRecordAndPrincipal(t *testing.T) {
	t.Parallel()
	r := newKnownTouchRig(t, "ses_thirty_one_days")
	const id = "ses_thirty_one_days"
	if err := register(t, r.known, KnownSession{SessionID: id, Topics: []string{"notifications.team.long_lived"}, Principal: "still@example.com"}); err != nil {
		t.Fatal(err)
	}
	wrapped := &touchWriteKV{KeyValue: r.kv}
	useKnownKV(t, r.known, wrapped)
	var lastTouch time.Time
	touches := 0
	before, err := r.kv.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	start := r.clock.Now()
	for day := 0; day < 31; day++ {
		for _, offset := range []int{23, 24} {
			hour := day*24 + offset
			writesBefore := wrapped.calls.Load()
			r.clock.set(start.Add(time.Duration(hour) * time.Hour))
			r.pass(t)
			cached, ok := r.known.Get(id)
			if !ok || cached.Principal != "still@example.com" || !cached.PrincipalRecorded {
				t.Fatalf("hour %d: Get = %+v, %t; want the registered principal", hour, cached, ok)
			}
			leader := r.read(t, id)
			if leader.Principal != "still@example.com" || !leader.PrincipalRecorded {
				t.Fatalf("hour %d: leader lost principal: %+v", hour, leader)
			}
			if age := r.clock.Now().Sub(time.UnixMilli(leader.LastSeen)); age > 25*time.Hour {
				t.Fatalf("hour %d: leader's last_seen is %s behind its current heartbeat; want at most 25h", hour, age)
			}
			after, err := r.kv.Get(id)
			if err != nil {
				t.Fatal(err)
			}
			writes := wrapped.calls.Load() - writesBefore
			if writes < 0 || writes > 1 {
				t.Fatalf("hour %d sent %d touch writes for one whole record; want at most 1", hour, writes)
			}
			if (writes == 1) != (after.Revision() > before.Revision()) {
				t.Fatalf("hour %d: %d touch writes moved revision %d to %d; each touch must restart the bucket's retention", hour, writes, before.Revision(), after.Revision())
			}
			if after.Revision() != before.Revision() {
				if !lastTouch.IsZero() && r.clock.Now().Sub(lastTouch) < 24*time.Hour {
					t.Fatalf("hour %d: touched twice inside 24 hours", hour)
				}
				if leader.LastSeen != r.clock.Now().UnixMilli() {
					t.Fatalf("hour %d: a touch did not stamp now", hour)
				}
				lastTouch = r.clock.Now()
				touches++
			}
			before = after
		}
	}
	if touches != 31 {
		t.Fatalf("touches = %d; want one per day for 31 days", touches)
	}
}

// If this test fails because it is brittle, delete it.
func TestATouchOfARecordInChunksKeepsEveryTopic(t *testing.T) {
	t.Parallel()
	conn := setupSessionBus(t, kvchunktest.SmallPayloadURL(t), bustest.Held(t)...).Conn
	r := newKnownTouchRigOn(t, conn, "ses_touch_chunks")
	topics := kvchunktest.Topics("daily", 250)
	r.clock.set(r.clock.Now().Add(-25 * time.Hour))
	if err := register(t, r.known, KnownSession{SessionID: "ses_touch_chunks", Topics: topics, Principal: "chunks@example.com"}); err != nil {
		t.Fatal(err)
	}
	layout := kvchunktest.HeadLayout(t, r.kv, "ses_touch_chunks")
	if layout.Chunks != 2 {
		t.Fatalf("fixture has %d chunks; want 2", layout.Chunks)
	}
	entry, err := r.kv.Get("ses_touch_chunks")
	if err != nil {
		t.Fatal(err)
	}
	watcher := r.known.watch()
	_, epoch := watcher.Handle()
	r.known.mu.Lock()
	r.known.records.Put(watcher, epoch, "ses_touch_chunks", newKnownRow(KnownSession{SessionID: "ses_touch_chunks", Topics: []string{"notifications.team.copy"}, LastSeen: r.clock.Now().UnixMilli()}, kvchunk.Layout{}), entry.Revision()+10000)
	r.known.mu.Unlock()
	r.clock.set(r.clock.Now().Add(25 * time.Hour))
	r.passWithin(t)
	r.requireTouched(t, "ses_touch_chunks", entry.Revision())
	kv := r.known.watch().KV()
	head, err := kv.ReadFromLeader(testwait.Context(t), "ses_touch_chunks")
	if err != nil || head.Kind != bus.LeaderPut {
		t.Fatalf("leader head after the touch = %+v, %v; want the record's head", head, err)
	}
	value, _, _, err := kvchunk.Read(testwait.Context(t), kv, "ses_touch_chunks", head.Value, head.Revision)
	if err != nil {
		t.Fatalf("join the leader's record after the touch: %v", err)
	}
	var got KnownSession
	if err := json.Unmarshal(value, &got); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Topics, topics) || got.Principal != "chunks@example.com" || !got.PrincipalRecorded {
		t.Fatalf("touch lost the leader's chunked record: topics %d, principal %q, recorded %t; want %d topics and its principal", len(got.Topics), got.Principal, got.PrincipalRecorded, len(topics))
	}
	for _, key := range layout.Keys() {
		if _, err := r.kv.Get(key); err == nil {
			t.Errorf("replaced chunk %s remains after the touch", key)
		}
	}
}
