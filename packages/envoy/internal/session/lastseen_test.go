//go:build testhooks

package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/bus/bustest"
)

func lastSeenBucket(t *testing.T, conn *natsgo.Conn) bus.KeyValue {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	kv, err := bus.EnsureKeyValue(t.Context(), conn, js, &natsgo.KeyValueConfig{Bucket: bus.LastSeenBucket, History: 1, Replicas: 1, Storage: natsgo.FileStorage, TTL: DefaultLastSeenWindow})
	if err != nil {
		t.Fatalf("open the last-seen bucket: %v", err)
	}
	return kv
}

func lastSeenPod(t *testing.T, name string, ttl time.Duration, options ...SessionRegistryOption) *SessionRegistry {
	t.Helper()
	client := setupNATS(t)
	options = append([]SessionRegistryOption{WithSessionReplicas(1), WithSessionTTL(ttl)}, options...)
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, options...)
	if err != nil {
		t.Fatalf("open pod %s's session registry: %v", name, err)
	}
	t.Cleanup(reg.StopWatch)
	giveSeen(reg, lastSeenBucket(t, client.Conn))
	if err := reg.WaitForCacheReady(testnats.Context(t)); err != nil {
		t.Fatalf("warm pod %s's session cache: %v", name, err)
	}
	return reg
}

func awaitLastSeenRegistrationExpiry(t *testing.T, reg *SessionRegistry, sessionID string, ttl time.Duration) int64 {
	t.Helper()
	kv := reg.watcher.KV()
	written, err := kv.Get(sessionID)
	if err != nil {
		t.Fatalf("read %s's registration before expiry: %v", sessionID, err)
	}
	testwait.WithinPolling(t, ttl+10*time.Second, 50*time.Millisecond, sessionID+"'s registration to expire in JetStream", func() bool {
		_, err := kv.Get(sessionID)
		if err != nil && !errors.Is(err, natsgo.ErrKeyNotFound) {
			t.Fatalf("read %s while its registration expires: %v", sessionID, err)
		}
		return errors.Is(err, natsgo.ErrKeyNotFound)
	})
	if _, err := reg.Get(sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("pod a's cache still holds the expired %s: %v", sessionID, err)
	}
	return written.Created().UnixMilli()
}

// A session that heartbeated only through pod A and then expired is reported with one last-seen
// time by every pod: pod B, started after the session lapsed on a connection of its own, answers
// what pod A answers: both read the session's `seen.` record in the last-seen bucket, though pod
// B's cache never held the session.
func TestEveryPodReportsALapsedSessionsLastSeenAlike(t *testing.T) {
	const (
		sessionID = "ses_lapsing"
		ttl       = 3 * time.Second
	)
	a := lastSeenPod(t, "a", ttl)
	if err := a.Put(sessionID, SessionEntry{Port: 4242, MachineID: "box-a"}); err != nil {
		t.Fatalf("register %s through pod a: %v", sessionID, err)
	}
	want := awaitLastSeenRegistrationExpiry(t, a, sessionID, ttl)
	if onA := a.LastSeenEntry(t.Context(), sessionID).UpdatedAt; onA != want {
		t.Fatalf("pod a reports %s last seen %d, want the server's registration timestamp %d", sessionID, onA, want)
	}
	b := lastSeenPod(t, "b", ttl)
	if onB := b.LastSeenEntry(t.Context(), sessionID).UpdatedAt; onB != want {
		t.Fatalf("pod b, started after %s lapsed, reports last seen %d, want the server's registration timestamp %d", sessionID, onB, want)
	}
}

// Every pod answers a lapsed session's last-seen time out of the bucket's `seen.` record alone,
// so a pod that watched the session answers exactly what a pod that never saw it answers for as
// long as the window lasts, and nothing once the record is gone. The listener keeps the record for
// the whole window and more (cmd/listener's lastSeenAge), so a live deployment reaches the
// second case for a record that could not be read or that a bucket with a shorter MaxAge dropped.
// A pod that kept an answer of its own would go on reporting the session after the bucket's
// record was gone, and two pods would answer GET /v1/interests/ differently for one session.
func TestEveryPodAnswersAlikeOnceTheBucketsLastSeenRecordIsGone(t *testing.T) {
	const (
		sessionID = "ses_outlives_record"
		ttl       = 2 * time.Second
	)
	a := lastSeenPod(t, "a", ttl, WithLastSeenRetention(time.Minute))
	if err := a.Put(sessionID, SessionEntry{Port: 4243, MachineID: "box-a"}); err != nil {
		t.Fatalf("register %s through pod a: %v", sessionID, err)
	}
	want := awaitLastSeenRegistrationExpiry(t, a, sessionID, ttl)
	b := lastSeenPod(t, "b", ttl, WithLastSeenRetention(time.Minute))
	if onA, onB := a.LastSeenEntry(t.Context(), sessionID).UpdatedAt, b.LastSeenEntry(t.Context(), sessionID).UpdatedAt; onA != want || onB != want {
		t.Fatalf("pods a and b report %s last seen %d and %d while the record stands, want the server's registration timestamp %d on both", sessionID, onA, onB, want)
	}
	if err := a.seen.Delete(bus.LastSeenKey(sessionID)); err != nil {
		t.Fatalf("remove %s's seen record: %v", sessionID, err)
	}
	onA, onB := a.LastSeenEntry(t.Context(), sessionID).UpdatedAt, b.LastSeenEntry(t.Context(), sessionID).UpdatedAt
	if onA != onB {
		t.Fatalf("pod a, which watched %s, reports last seen %d once the bucket's record is gone; pod b reports %d", sessionID, onA, onB)
	}
	if onA != 0 {
		t.Fatalf("pods report %s last seen %d with no record in the bucket, want none", sessionID, onA)
	}
}

// A registry's LastSeenWindow is the span seenUntil adds to a registration write at the TTL and
// retention the registry runs with: one TTL and then the retention, never less than that TTL, and
// DefaultLastSeenWindow on a registry opened with no option over a bucket it created. The
// listener sizes the last-seen bucket's age by it (cmd/listener's lastSeenAge), so a `seen.`
// record stands for as long as any pod reports it.
func TestLastSeenWindowIsWhereSeenUntilEndsALapsedSessionsAnswer(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	opened, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(opened.StopWatch)
	if got := opened.LastSeenWindow(); got != DefaultLastSeenWindow {
		t.Fatalf("a default registry's last-seen window is %s, want DefaultLastSeenWindow, %s", got, DefaultLastSeenWindow)
	}

	const at = int64(1_800_000_000_000)
	for _, row := range []struct {
		ttl, want time.Duration
	}{
		{ttl: time.Hour, want: time.Hour + LastSeenMemory},
		{ttl: 6 * time.Hour, want: 12 * time.Hour},
	} {
		r := newTestRegistry(row.ttl)
		r.lastSeenRetention = LastSeenMemory
		window := r.LastSeenWindow()
		if window != row.want {
			t.Errorf("the last-seen window at a %s TTL is %s, want %s: the TTL and the retention, never less than the TTL", row.ttl, window, row.want)
		}
		if until, want := seenUntil(at, r.ttl, r.retention()), time.UnixMilli(at).Add(window); !until.Equal(want) {
			t.Errorf("at a %s TTL a lapsed session's answer ends at %v, want the write plus the last-seen window, %v", row.ttl, until, want)
		}
	}
}

type failingPutKV struct {
	natsgo.KeyValue
}

var errSeenPut = errors.New("injected last-seen put failure")

func (failingPutKV) Put(string, []byte) (uint64, error) { return 0, errSeenPut }

type failingPutJS struct {
	jetstream.KeyValue
}

func (failingPutJS) Put(context.Context, string, []byte) (uint64, error) { return 0, errSeenPut }

func (failingPutJS) Create(context.Context, string, []byte, ...jetstream.KVCreateOpt) (uint64, error) {
	return 0, errSeenPut
}

func (failingPutJS) Update(context.Context, string, []byte, uint64) (uint64, error) {
	return 0, errSeenPut
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// A last-seen record the bucket refuses is a WARN, not a failed registration: the session is
// registered all the same.
func TestARegistrationWhoseLastSeenRecordFailsIsStillWritten(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	var logs syncBuffer
	state := lastSeenBucket(t, client.Conn)
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1),
		WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	giveSeen(reg, bus.NewKeyValue(failingPutKV{KeyValue: state.Legacy()}, failingPutJS{KeyValue: state.WatchHandle()}, state.Streams()))
	t.Cleanup(reg.StopWatch)
	if _, err := reg.PutWithin(testnats.Context(t), "ses_unrecorded", SessionEntry{Port: 4242, MachineID: "box-a"}, nil); err != nil {
		t.Fatalf("register with a failing last-seen record: %v, want the registration written", err)
	}
	if _, err := reg.watcher.KV().Get("ses_unrecorded"); err != nil {
		t.Fatalf("read the registration from the session bucket: %v", err)
	}
	if got := logs.String(); !strings.Contains(got, "level=WARN") || !strings.Contains(got, "session last-seen not recorded") || !strings.Contains(got, errSeenPut.Error()) {
		t.Fatalf("no WARN naming the failed last-seen record:\n%s", got)
	}
}

func giveSeen(reg *SessionRegistry, kv bus.KeyValue) {
	reg.SetLastSeenBucket(kv)
	reg.mu.Lock()
	reg.seenBound.set = time.Hour
	reg.mu.Unlock()
}

// An unchanged heartbeat, the one compare-and-swap PutAt writes, records the session's last-seen
// time as a full registration does: the server's timestamp of that write. Without it a lapsed
// session reads as last seen at the last full registration, up to the kept registration's trust
// before its last heartbeat.
func TestAnUnchangedHeartbeatRecordsItsLastSeen(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_heartbeat"
	client := setupNATS(t)
	var logs syncBuffer
	state := lastSeenBucket(t, client.Conn)
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1),
		WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(reg.StopWatch)
	giveSeen(reg, state)
	ctx := testnats.Context(t)
	entry := SessionEntry{Port: 4242, MachineID: "box-a"}
	registered, err := reg.PutWithin(ctx, sessionID, entry, nil)
	if err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	if err := state.Legacy().Delete(bus.LastSeenKey(sessionID)); err != nil {
		t.Fatalf("delete the full registration's last-seen record: %v", err)
	}
	written, _, lost, err := reg.PutAt(ctx, sessionID, entry, registered.Revision, nil)
	if err != nil || lost {
		t.Fatalf("the unchanged heartbeat at revision %d: lost=%v err=%v", registered.Revision, lost, err)
	}
	js, err := client.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	sessions, err := js.KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	heartbeat, err := sessions.Get(sessionID)
	if err != nil || heartbeat.Revision() != written {
		t.Fatalf("UNKNOWN: the session bucket answers %s with %v (%v), not the heartbeat at revision %d", sessionID, heartbeat, err, written)
	}
	record, err := state.Get(bus.LastSeenKey(sessionID))
	if err != nil {
		t.Fatalf("read the heartbeat's last-seen record: %v\nregistry log:\n%s", err, logs.String())
	}
	var seen seenRecord
	if err := json.Unmarshal(record.Value(), &seen); err != nil || seen.At != heartbeat.Created().UnixMilli() {
		t.Fatalf("last-seen record %q (%v), want the heartbeat's timestamp %d", record.Value(), err, heartbeat.Created().UnixMilli())
	}
	if got := logs.String(); strings.Contains(got, "level=WARN") {
		t.Fatalf("the registry warned:\n%s", got)
	}
}

// A renewal, the write the registration route makes in place of a registration while a
// private-project or repository read fails (RenewWithin), records the session's last-seen time as a
// registration does: the server's timestamp of the renewal's write. Without it a session that kept
// renewing through such an outage reads, once lapsed, as last seen at its last full registration.
func TestARenewalRecordsItsLastSeen(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_renewed"
	client := setupNATS(t)
	var logs syncBuffer
	state := lastSeenBucket(t, client.Conn)
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1),
		WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(reg.StopWatch)
	giveSeen(reg, state)
	ctx := testnats.Context(t)
	registered, err := reg.PutWithin(ctx, sessionID, SessionEntry{Port: 4242, MachineID: "box-a"}, nil)
	if err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	if err := state.Legacy().Delete(bus.LastSeenKey(sessionID)); err != nil {
		t.Fatalf("delete the registration's last-seen record: %v", err)
	}
	renewedAt, err := reg.RenewWithin(ctx, sessionID, func(SessionEntry) bool { return true }, nil)
	if err != nil || renewedAt == 0 {
		t.Fatalf("UNKNOWN: the renewal of %s renewed nothing (at %d): %v", sessionID, renewedAt, err)
	}
	js, err := client.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	sessions, err := js.KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	renewal, err := sessions.Get(sessionID)
	if err != nil || renewal.Revision() <= registered.Revision {
		t.Fatalf("UNKNOWN: the session bucket answers %s with %v (%v), not a renewal after the registration at revision %d", sessionID, renewal, err, registered.Revision)
	}
	record, err := state.Get(bus.LastSeenKey(sessionID))
	if err != nil {
		t.Fatalf("read the renewal's last-seen record: %v\nregistry log:\n%s", err, logs.String())
	}
	var seen seenRecord
	if err := json.Unmarshal(record.Value(), &seen); err != nil || seen.At != renewal.Created().UnixMilli() {
		t.Fatalf("last-seen record %q (%v), want the renewal's timestamp %d", record.Value(), err, renewal.Created().UnixMilli())
	}
	if got := logs.String(); strings.Contains(got, "level=WARN") {
		t.Fatalf("the registry warned:\n%s", got)
	}
}

type hangingGetKV struct {
	natsgo.KeyValue
	release <-chan struct{}
}

func (h hangingGetKV) Get(string) (natsgo.KeyValueEntry, error) {
	<-h.release
	return nil, natsgo.ErrTimeout
}

// A last-seen bucket that does not answer costs the registration its own short bound
// (lastSeenRecordBudget), not the registration's context: the caller still has that context for
// the reads it makes after the write, cmd/listener's read of the interest row among them. The
// registration is written and the record is the WARN.
func TestAHangingLastSeenBucketLeavesTheRegistrationItsContext(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_hanging_seen"
	client := setupNATS(t)
	var logs syncBuffer
	state := lastSeenBucket(t, client.Conn)
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1),
		WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(reg.StopWatch)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	reg.SetLastSeenBucket(bus.NewKeyValue(hangingGetKV{KeyValue: state.Legacy(), release: release}, state.WatchHandle(), state.Streams()))
	ctx, cancel := context.WithTimeout(testnats.Context(t), 20*lastSeenRecordBudget)
	defer cancel()
	if _, err := reg.PutWithin(ctx, sessionID, SessionEntry{Port: 4242, MachineID: "box-a"}, nil); err != nil {
		t.Fatalf("register %s beside a hanging last-seen bucket: %v, want the registration written", sessionID, err)
	}
	if err := ctx.Err(); err != nil {
		t.Fatalf("the registration returned with its context ended (%v): the last-seen record waited out the caller's whole budget", err)
	}
	if got := logs.String(); !strings.Contains(got, "level=WARN") || !strings.Contains(got, "session last-seen not recorded") {
		t.Fatalf("no WARN naming the unrecorded last-seen time:\n%s", got)
	}
}

// The read of a lapsed session's record waits no longer than its caller's context: a last-seen
// bucket that does not answer ends the read when that context ends, with no time and a WARN, so a
// request that reads it keeps its own budget.
func TestALastSeenReadOfAHangingBucketEndsWithItsContext(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_read_hanging"
	client := setupNATS(t)
	var logs syncBuffer
	state := lastSeenBucket(t, client.Conn)
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1),
		WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(reg.StopWatch)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	reg.SetLastSeenBucket(bus.NewKeyValue(hangingGetKV{KeyValue: state.Legacy(), release: release}, state.WatchHandle(), state.Streams()))
	ctx, cancel := context.WithTimeout(testnats.Context(t), lastSeenRecordBudget)
	defer cancel()
	bound, stop := context.WithTimeout(testnats.Context(t), 20*lastSeenRecordBudget)
	defer stop()
	done := make(chan int64, 1)
	go func() { done <- reg.LastSeenEntry(ctx, sessionID).UpdatedAt }()
	select {
	case at := <-done:
		if at != 0 {
			t.Fatalf("a read of a bucket that does not answer reported %s last seen at %d, want 0", sessionID, at)
		}
	case <-bound.Done():
		t.Fatalf("the read of a bucket that does not answer was still waiting %s after its %s context", 20*lastSeenRecordBudget, lastSeenRecordBudget)
	}
	if got := logs.String(); !strings.Contains(got, "level=WARN") || !strings.Contains(got, "session last-seen unavailable") {
		t.Fatalf("no WARN naming the unread last-seen record:\n%s", got)
	}
}

// A read on a context already ended reads nothing and logs nothing: a request whose budget one
// unanswered read spent answers its further rows with no time, and its log holds that one read's
// WARN, not one per row.
func TestALastSeenReadOnAnEndedContextSendsNothingAndLogsNothing(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	var logs syncBuffer
	state := lastSeenBucket(t, client.Conn)
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1),
		WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(reg.StopWatch)
	giveSeen(reg, state)
	ended, cancel := context.WithCancel(testnats.Context(t))
	cancel()
	for _, sessionID := range []string{"ses_row_one", "ses_row_two", "ses_row_three"} {
		if at := reg.LastSeenEntry(ended, sessionID).UpdatedAt; at != 0 {
			t.Fatalf("a read on an ended context reported %s last seen at %d, want 0", sessionID, at)
		}
	}
	if got := logs.String(); strings.Contains(got, "level=WARN") {
		t.Fatalf("reads on an ended context logged:\n%s", got)
	}
}

// A registration through a connection holding exactly the listener's grant
// (testnats.ListenerGrant, the grant envoy-infra renders) records the session's last-seen time,
// with no WARN: the registration write is read back by key, a direct get on the key's subject,
// which the grant allows. A read by revision would be a direct get on the session stream's bare
// subject, which the grant refuses: that read would wait out its bound and write no record.
func TestARegistrationUnderTheListenersGrantRecordsItsLastSeen(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_granted"
	seed, public := testnats.User(t)
	granted := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.ListenerGrant(t, "box-a")})
	conn, err := testnats.ConnectSeed(t, granted.URL(), seed)
	if err != nil {
		t.Fatalf("connect as the listener's user: %v", err)
	}
	t.Cleanup(conn.Close)
	var logs syncBuffer
	bustest.ProvisionURL(t, granted.AdminURL, 1)
	reg, err := OpenSessionRegistry(t.Context(), conn, WithSessionReplicas(1),
		WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	if err != nil {
		t.Fatalf("open the session registry under the listener's grant: %v", err)
	}
	t.Cleanup(reg.StopWatch)
	giveSeen(reg, lastSeenBucket(t, conn))
	if _, err := reg.PutWithin(testnats.Context(t), sessionID, SessionEntry{Port: 4242, MachineID: "box-a"}, nil); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}

	admin := testnats.Connect(t, granted.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	sessions, err := js.KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	written, err := sessions.Get(sessionID)
	if err != nil {
		t.Fatalf("read %s's registration: %v", sessionID, err)
	}
	state, err := js.KeyValue(bus.LastSeenBucket)
	if err != nil {
		t.Fatalf("open the last-seen bucket: %v", err)
	}
	entry, err := state.Get(bus.LastSeenKey(sessionID))
	if err != nil {
		t.Fatalf("read %s's last-seen record: %v\nregistry log:\n%s", sessionID, err, logs.String())
	}
	var record seenRecord
	if err := json.Unmarshal(entry.Value(), &record); err != nil {
		t.Fatalf("decode %s's last-seen record %q: %v", sessionID, entry.Value(), err)
	}
	if want := written.Created().UnixMilli(); record.At != want {
		t.Fatalf("last seen = %d, want the server's timestamp of the registration write, %d", record.At, want)
	}
	if got := logs.String(); strings.Contains(got, "level=WARN") {
		t.Fatalf("the registry warned under the listener's grant:\n%s", got)
	}
}

// A registration write that a newer write replaced before its read back records nothing: the read
// by key finds the newer revision, and that write records its own time. The newer write's own
// read back records it.
//
//nolint:paralleltest // runs before the package's parallel tests, whose NATS servers on a loaded box outlast its writes' wait.
func TestALastSeenReadBackThatFindsANewerWriteRecordsNothing(t *testing.T) {
	const sessionID = "ses_replaced"
	client := setupNATS(t)
	var logs syncBuffer
	state := lastSeenBucket(t, client.Conn)
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1),
		WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	giveSeen(reg, state)
	t.Cleanup(reg.StopWatch)
	value, err := encodeSessionEntry(SessionEntry{Port: 4242, MachineID: "box-a"})
	if err != nil {
		t.Fatalf("encode the registration: %v", err)
	}
	kv := reg.watcher.KV()
	older, err := kv.Put(sessionID, value)
	if err != nil {
		t.Fatalf("write the older registration: %v", err)
	}
	newer, err := kv.Put(sessionID, value)
	if err != nil {
		t.Fatalf("write the newer registration: %v", err)
	}

	reg.recordSeen(testnats.Context(t), kv, sessionID, older)
	if entry, err := state.Get(bus.LastSeenKey(sessionID)); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("the replaced write recorded %v, %v; want no last-seen record", entry, err)
	}
	reg.recordSeen(testnats.Context(t), kv, sessionID, newer)
	entry, err := state.Get(bus.LastSeenKey(sessionID))
	if err != nil {
		t.Fatalf("read the newer write's last-seen record: %v", err)
	}
	written, err := kv.Get(sessionID)
	if err != nil {
		t.Fatalf("read the newer registration: %v", err)
	}
	var record seenRecord
	if err := json.Unmarshal(entry.Value(), &record); err != nil || record.At != written.Created().UnixMilli() {
		t.Fatalf("last-seen record %q (%v), want the newer write's timestamp %d", entry.Value(), err, written.Created().UnixMilli())
	}
	if got := logs.String(); strings.Contains(got, "level=WARN") {
		t.Fatalf("the registry warned:\n%s", got)
	}
}

type heldSeenWrite struct {
	jetstream.KeyValue
	armed   atomic.Bool
	reached chan []byte
	release chan struct{}
	resume  func()
}

func holdNextSeenWrite(t *testing.T, reg *SessionRegistry) *heldSeenWrite {
	held := &heldSeenWrite{KeyValue: reg.seen.WatchHandle(), reached: make(chan []byte, 1), release: make(chan struct{})}
	held.armed.Store(true)
	held.resume = sync.OnceFunc(func() { close(held.release) })
	t.Cleanup(held.resume)
	giveSeen(reg, bus.NewKeyValue(reg.seen.Legacy(), held, reg.seen.Streams()))
	return held
}

func (w *heldSeenWrite) hold(ctx context.Context, value []byte) error {
	if !w.armed.CompareAndSwap(true, false) {
		return nil
	}
	w.reached <- value
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-w.release:
		return nil
	}
}

func (w *heldSeenWrite) Put(ctx context.Context, key string, value []byte) (uint64, error) {
	if err := w.hold(ctx, value); err != nil {
		return 0, err
	}
	return w.KeyValue.Put(ctx, key, value)
}

func (w *heldSeenWrite) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	if err := w.hold(ctx, value); err != nil {
		return 0, err
	}
	return w.KeyValue.Create(ctx, key, value, opts...)
}

func (w *heldSeenWrite) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	if err := w.hold(ctx, value); err != nil {
		return 0, err
	}
	return w.KeyValue.Update(ctx, key, value, revision)
}

const (
	seenOrderSession = "ses_seen_order"
	seenOrderBudget  = 30 * time.Second
	seenOrderTries   = 4
)

type seenOrderRig struct {
	t   *testing.T
	ctx context.Context
}

type seenOrderPod struct {
	name string
	reg  *SessionRegistry
	logs *syncBuffer
}

func newSeenOrderRig(t *testing.T) *seenOrderRig {
	ctx, cancel := context.WithTimeout(testwait.Context(t), seenOrderBudget)
	t.Cleanup(cancel)
	return &seenOrderRig{t: t, ctx: ctx}
}

func (r *seenOrderRig) pod(name string) *seenOrderPod {
	r.t.Helper()
	client := setupNATS(r.t)
	p := &seenOrderPod{name: name, logs: &syncBuffer{}}
	var err error
	p.reg, err = OpenSessionRegistry(r.ctx, client.Conn, WithSessionReplicas(1), WithSessionTTL(time.Minute),
		WithSessionRequestWait(seenOrderBudget), WithSessionLogger(slog.New(slog.NewTextHandler(p.logs, nil))))
	if err != nil {
		r.t.Fatalf("open %s's session registry: %v", name, err)
	}
	r.t.Cleanup(p.reg.StopWatch)
	js, err := jetStreamUntilGiveUp(r.t, client.Conn)
	if err != nil {
		r.t.Fatalf("jetstream for %s: %v", name, err)
	}
	seen, err := bus.EnsureKeyValue(r.ctx, client.Conn, js, &natsgo.KeyValueConfig{Bucket: bus.LastSeenBucket, History: 1, Replicas: 1, Storage: natsgo.FileStorage, TTL: DefaultLastSeenWindow})
	if err != nil {
		r.t.Fatalf("open %s's last-seen bucket: %v", name, err)
	}
	giveSeen(p.reg, seen)
	if err := p.reg.WaitForCacheReady(r.ctx); err != nil {
		r.t.Fatalf("UNKNOWN: %s's session cache was not warm within %s: %v", name, seenOrderBudget, err)
	}
	return p
}

func (p *seenOrderPod) warnings() int {
	return strings.Count(p.logs.String(), "session last-seen not recorded")
}

func (r *seenOrderRig) register(p *seenOrderPod, port int) <-chan error {
	done := make(chan error, 1)
	go func() {
		_, err := p.reg.PutWithin(r.ctx, seenOrderSession, SessionEntry{Port: port, MachineID: "box-a"}, nil)
		done <- err
	}()
	return done
}

func (r *seenOrderRig) returned(p *seenOrderPod, done <-chan error) error {
	r.t.Helper()
	select {
	case err := <-done:
		return err
	case <-r.ctx.Done():
		r.t.Fatalf("UNKNOWN: %s's registration did not return within %s:\n%s", p.name, seenOrderBudget, p.logs.String())
		return nil
	}
}

func (r *seenOrderRig) seenAt(p *seenOrderPod) int64 {
	r.t.Helper()
	at, err := readSeen(r.ctx, p.reg.seen, seenOrderSession)
	if err != nil {
		r.t.Fatalf("UNKNOWN: read %s's last-seen record through %s: %v", seenOrderSession, p.name, err)
	}
	return at
}

func (r *seenOrderRig) failedTry(p *seenOrderPod, try, warned int, err error, control string) {
	r.t.Helper()
	if err == nil && p.warnings() == warned {
		r.t.Fatalf("%s's registration returned with no error and no WARN, and without %s:\n%s", p.name, control, p.logs.String())
	}
	if r.ctx.Err() != nil {
		r.t.Fatalf("UNKNOWN: %s's registration did not reach %s within %s (last error %v):\n%s", p.name, control, seenOrderBudget, err, p.logs.String())
	}
	if try == seenOrderTries {
		r.t.Fatalf("%s's registration did not reach %s in %d tries, each ending in an error or a WARN (last error %v):\n%s", p.name, control, try, err, p.logs.String())
	}
}

func (r *seenOrderRig) stall(p *seenOrderPod, port int) (*heldSeenWrite, int64, <-chan error) {
	r.t.Helper()
	held := holdNextSeenWrite(r.t, p.reg)
	for try := 1; ; try++ {
		warned := p.warnings()
		done := r.register(p, port)
		select {
		case data := <-held.reached:
			var record seenRecord
			if json.Unmarshal(data, &record) != nil || record.At <= 0 {
				r.t.Fatalf("UNKNOWN: %s's stalled write carries %q, not a last-seen time", p.name, data)
			}
			return held, record.At, done
		case err := <-done:
			r.failedTry(p, try, warned, err, "its last-seen write")
		case <-r.ctx.Done():
			r.t.Fatalf("UNKNOWN: %s's last-seen write did not stall within %s:\n%s", p.name, seenOrderBudget, p.logs.String())
		}
	}
}

func (r *seenOrderRig) writtenAt(p *seenOrderPod) int64 {
	r.t.Helper()
	kv := p.reg.watcher.KV()
	entry, _, err := bus.BoundedOn(r.ctx, kv, func() (natsgo.KeyValueEntry, error) { return kv.Get(seenOrderSession) })
	if err != nil {
		r.t.Fatalf("UNKNOWN: read %s's registration through %s: %v", seenOrderSession, p.name, err)
	}
	return entry.Created().UnixMilli()
}

func (r *seenOrderRig) recorded(p *seenOrderPod, port int, prior int64) int64 {
	r.t.Helper()
	for try := 1; ; try++ {
		warned := p.warnings()
		err := r.returned(p, r.register(p, port))
		control := "its last-seen record"
		if err == nil {
			wrote, at := r.writtenAt(p), r.seenAt(p)
			if at == max(wrote, prior) {
				return at
			}
			control = fmt.Sprintf("a last-seen record of %d, the later of its write at %d and %d (the record holds %d)", max(wrote, prior), wrote, prior, at)
		}
		r.failedTry(p, try, warned, err, control)
	}
}

func pastMilli(t *testing.T, at int64) {
	t.Helper()
	testwait.Until(t, "the clock to pass the last recorded millisecond", func() (int64, bool) {
		now := time.Now().UnixMilli()
		return now, now > at
	})
}

//nolint:paralleltest // runs before the package's parallel tests, whose NATS servers on a loaded box outlast seenOrderBudget.
func TestAStalledLastSeenWriteNeverMovesANewerTimeBack(t *testing.T) {
	for _, row := range []struct {
		name    string
		earlier bool
	}{
		{"over no record", false},
		{"over an earlier registration's record", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newSeenOrderRig(t)
			first, second := r.pod("the first pod"), r.pod("the second pod")
			if row.earlier {
				pastMilli(t, r.recorded(first, 4241, 0))
			}
			held, older, stalled := r.stall(first, 4242)
			pastMilli(t, older)
			newer := r.recorded(second, 4243, older)
			if newer <= older {
				t.Fatalf("UNKNOWN: the second pod's registration recorded %d, not a time after the stalled %d", newer, older)
			}
			held.resume()
			if err := r.returned(first, stalled); err != nil {
				t.Fatalf("the first pod's stalled registration: %v", err)
			}
			if got := r.seenAt(second); got != newer {
				t.Fatalf("last seen moved from %d to %d once the first pod's stalled write of %d went on, want %d kept", newer, got, older, newer)
			}
			pastMilli(t, newer)
			r.recorded(first, 4244, newer)
		})
	}
}

//nolint:paralleltest // runs before the package's parallel tests, whose NATS servers on a loaded box outlast seenOrderBudget.
func TestANewerLastSeenWriteThatLostItsRevisionToAnOlderOneReadsAgainAndLands(t *testing.T) {
	r := newSeenOrderRig(t)
	first, second := r.pod("the first pod"), r.pod("the second pod")
	olderHeld, older, olderDone := r.stall(second, 4242)
	pastMilli(t, older)
	newerHeld, newer, newerDone := r.stall(first, 4243)
	if newer <= older {
		t.Fatalf("UNKNOWN: the first pod's stalled write carries %d, not a time after the second pod's %d", newer, older)
	}
	olderHeld.resume()
	if err := r.returned(second, olderDone); err != nil {
		t.Fatalf("the second pod's stalled registration: %v", err)
	}
	if got := r.seenAt(second); got != older {
		t.Fatalf("UNKNOWN: the second pod's write recorded %d, want %d at the revision both pods read:\n%s", got, older, second.logs.String())
	}
	newerHeld.resume()
	if err := r.returned(first, newerDone); err != nil {
		t.Fatalf("the first pod's stalled registration: %v", err)
	}
	if got := r.seenAt(second); got != newer {
		t.Fatalf("last seen %d once the first pod's write of %d lost its revision to the older %d, want %d", got, newer, older, newer)
	}
}

type behindGetKV struct {
	natsgo.KeyValue
	mu     sync.Mutex
	before map[string]natsgo.KeyValueEntry
}

func (b *behindGetKV) Put(key string, value []byte) (uint64, error) {
	before, err := b.KeyValue.Get(key)
	if err != nil && !errors.Is(err, natsgo.ErrKeyNotFound) {
		return 0, err
	}
	revision, err := b.KeyValue.Put(key, value)
	if err == nil {
		b.mu.Lock()
		b.before[key] = before
		b.mu.Unlock()
	}
	return revision, err
}

func (b *behindGetKV) Get(key string) (natsgo.KeyValueEntry, error) {
	b.mu.Lock()
	before, put := b.before[key]
	b.mu.Unlock()
	switch {
	case !put:
		return b.KeyValue.Get(key)
	case before == nil:
		return nil, natsgo.ErrKeyNotFound
	}
	return before, nil
}

type unansweredLeaderKV struct {
	*behindGetKV
}

var errLeaderUnanswered = errors.New("injected leader read with no answer")

func (unansweredLeaderKV) NewestFromLeader(context.Context, string) (natsgo.KeyValueEntry, error) {
	return nil, errLeaderUnanswered
}

// A registration write whose read back a copy behind the session bucket's leader answers is read
// again from the leader and recorded. With ENVOY_NATS_REPLICAS above 1 such a copy can answer the
// direct get (bus.KeyValue.Get) one write behind: no record for a first registration, the previous
// write for a later one. Neither means a newer write replaced this one, so recordSeen reads the key
// from the stream's leader, which holds every write, and records the server's time of this write,
// with no WARN. A leader read that gets no answer either records nothing and is the WARN that
// names the read back.
//
//nolint:paralleltest // runs before the package's parallel tests, whose NATS servers on a loaded box outlast its writes' wait.
func TestALastSeenReadBackThatACopyBehindAnswersIsReadAgainFromTheLeader(t *testing.T) {
	client := setupNATS(t)
	var logs syncBuffer
	state := lastSeenBucket(t, client.Conn)
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1),
		WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	giveSeen(reg, state)
	t.Cleanup(reg.StopWatch)
	value, err := encodeSessionEntry(SessionEntry{Port: 4242, MachineID: "box-a"})
	if err != nil {
		t.Fatalf("encode the registration: %v", err)
	}
	stored := reg.watcher.KV()
	js, err := client.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	legacy, err := js.KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	behind := &behindGetKV{KeyValue: legacy, before: map[string]natsgo.KeyValueEntry{}}
	kv := bus.NewKeyValue(behind, stored.WatchHandle(), stored.Streams())

	for _, row := range []struct {
		name, sessionID string
		earlier         int
	}{
		{"a first registration, which the copy holds no record of", "ses_behind_first", 0},
		{"a later registration, whose previous write the copy answers", "ses_behind_later", 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			for range row.earlier {
				if _, err := legacy.Put(row.sessionID, value); err != nil {
					t.Fatalf("write an earlier registration of %s: %v", row.sessionID, err)
				}
			}
			written, err := kv.Put(row.sessionID, value)
			if err != nil {
				t.Fatalf("write the registration of %s: %v", row.sessionID, err)
			}
			if entry, err := kv.Get(row.sessionID); err == nil && entry.Revision() >= written || err != nil && !errors.Is(err, natsgo.ErrKeyNotFound) {
				t.Fatalf("UNKNOWN: the copy answers %s's revision %d with %v (%v), not a write behind, so the row reads nothing", row.sessionID, written, entry, err)
			}
			reg.recordSeen(testnats.Context(t), kv, row.sessionID, written)
			entry, err := state.Get(bus.LastSeenKey(row.sessionID))
			if err != nil {
				t.Fatalf("read %s's last-seen record: %v\nregistry log:\n%s", row.sessionID, err, logs.String())
			}
			registration, err := legacy.Get(row.sessionID)
			if err != nil || registration.Revision() != written {
				t.Fatalf("UNKNOWN: the session bucket answers %s with %v (%v), not the registration at revision %d", row.sessionID, registration, err, written)
			}
			var record seenRecord
			if err := json.Unmarshal(entry.Value(), &record); err != nil || record.At != registration.Created().UnixMilli() {
				t.Fatalf("last-seen record %q (%v), want the registration write's timestamp %d", entry.Value(), err, registration.Created().UnixMilli())
			}
			if got := logs.String(); strings.Contains(got, "level=WARN") {
				t.Fatalf("the registry warned:\n%s", got)
			}
		})
	}

	t.Run("a leader read that gets no answer either", func(t *testing.T) {
		const sessionID = "ses_behind_unanswered"
		kv := bus.NewKeyValue(unansweredLeaderKV{behind}, stored.WatchHandle(), stored.Streams())
		written, err := kv.Put(sessionID, value)
		if err != nil {
			t.Fatalf("write the registration of %s: %v", sessionID, err)
		}
		reg.recordSeen(testnats.Context(t), kv, sessionID, written)
		if entry, err := state.Get(bus.LastSeenKey(sessionID)); !errors.Is(err, natsgo.ErrKeyNotFound) {
			t.Fatalf("the unread write recorded %v, %v; want no last-seen record", entry, err)
		}
		if got := logs.String(); !strings.Contains(got, "level=WARN") || !strings.Contains(got, "the registration write could not be read back") || !strings.Contains(got, errLeaderUnanswered.Error()) {
			t.Fatalf("no WARN naming the read back that got no answer:\n%s", got)
		}
	})
}

// A write of the gap mark alone (SetRepositoryGap, ClearRepositoryGap) leaves the session's
// last-seen time where its last registration put it, and a renewal of the stored entry
// (RenewWithin) moves it to the renewal's stamp: the mark says nothing of whether the session
// answers, and a renewal stands for the heartbeats a repository outage refuses. The registry has
// no last-seen bucket, as the edge listener's has none (it opens none), so once the session lapses
// LastSeen answers the stamp of the last entry its copy held (lastSeenLocked), and the test reads
// that stamp from the entry the copy holds. Its clock moves on a second before each write, so a
// write that stamped the entry would show. Control: with SetRepositoryGap stamping the entry as
// RenewWithin does, the mark's write moves the last-seen time and the row fails.
func TestAGapMarkWriteLeavesTheSessionsLastSeenAndARenewalMovesIt(t *testing.T) {
	t.Parallel()
	const sessionID, mark = "ses_mark_last_seen", "a-mark"
	var clock atomic.Int64
	clock.Store(time.Now().UnixMilli())
	client := setupNATS(t)
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1),
		WithSessionClock(func() time.Time { return time.UnixMilli(clock.Load()) }))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(reg.StopWatch)
	if err := reg.Put(sessionID, SessionEntry{MachineID: "box-a"}); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	stamp := func(after string) int64 {
		entry, err := reg.Get(sessionID)
		if err != nil {
			t.Fatalf("UNKNOWN: read %s's entry after %s: %v", sessionID, after, err)
		}
		return entry.UpdatedAt
	}
	registered := clock.Load()
	if seen := stamp("its registration"); seen != registered {
		t.Fatalf("UNKNOWN: %s's last-seen time after its registration is %d, not the registration's stamp %d, so the row reads nothing", sessionID, seen, registered)
	}

	for _, write := range []struct {
		what  string
		write func() error
		mark  string
	}{
		{"a gap mark (SetRepositoryGap)", func() error { return reg.SetRepositoryGap(t.Context(), sessionID, mark, nil) }, mark},
		{"the mark's clear (ClearRepositoryGap)", func() error { return reg.ClearRepositoryGap(t.Context(), sessionID, mark, nil) }, ""},
	} {
		clock.Add(time.Second.Milliseconds())
		if err := write.write(); err != nil {
			t.Fatalf("%s: %v", write.what, err)
		}
		if entry, err := reg.Get(sessionID); err != nil || entry.RepositoryGap != write.mark {
			t.Fatalf("UNKNOWN: after %s %s's entry is %+v (%v), not marked %q, so the write did not land and the row holds nothing", write.what, sessionID, entry, err, write.mark)
		}
		if seen := stamp(write.what); seen != registered {
			t.Fatalf("%s moved %s's last-seen time to %d from the registration's %d: a write of the mark alone says nothing of whether the session answers",
				write.what, sessionID, seen, registered)
		}
	}

	clock.Add(time.Second.Milliseconds())
	if _, err := reg.RenewWithin(t.Context(), sessionID, func(SessionEntry) bool { return true }, nil); err != nil {
		t.Fatalf("renew %s: %v", sessionID, err)
	}
	if seen, renewed := stamp("the renewal"), clock.Load(); seen != renewed {
		t.Fatalf("after the renewal %s's last-seen time is %d, want the renewal's stamp %d", sessionID, seen, renewed)
	}
}
