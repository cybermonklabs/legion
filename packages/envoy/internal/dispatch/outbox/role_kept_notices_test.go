package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roleresolution"
	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/envoy/topology"
)

func lastKeptNotice(ctx context.Context, client *bus.Client, subject string) (bus.StoredMessage, error) {
	raw, err := client.JS().GetLastMsg(topology.KeptNoticesStream, subject, natsgo.Context(ctx))
	if err != nil {
		return bus.StoredMessage{}, err
	}
	return bus.StoredMessage{Sequence: raw.Sequence, Subject: raw.Subject, Data: raw.Data, Time: raw.Time, MsgID: raw.Header.Get(natsgo.MsgIdHdr)}, nil
}

func keptNoticeCount(t *testing.T, client *bus.Client, filter string) uint64 {
	t.Helper()
	info, err := client.JS().StreamInfo(topology.KeptNoticesStream, &natsgo.StreamInfoRequest{SubjectsFilter: filter})
	if err != nil {
		t.Fatalf("read the kept-notices stream's subjects under %s: %v", filter, err)
	}
	var count uint64
	for _, n := range info.State.Subjects {
		count += n
	}
	return count
}

type storedRead struct {
	Seq  uint64 `json:"seq"`
	Next string `json:"next_by_subj"`
	Last string `json:"last_by_subj"`
}

type storedReadTap struct {
	conn  *natsgo.Conn
	reads chan *natsgo.Msg
}

func tapStoredReads(t *testing.T, conn *natsgo.Conn) *storedReadTap {
	t.Helper()
	tap := &storedReadTap{conn: conn, reads: make(chan *natsgo.Msg, 1<<16)}
	subscription, err := conn.ChanSubscribe("$JS.API.STREAM.MSG.GET."+bus.Stream, tap.reads)
	if err != nil {
		t.Fatalf("subscribe to the stream's stored-message requests: %v", err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the tap: %v", err)
	}
	return tap
}

func (tap *storedReadTap) all(t *testing.T) []storedRead {
	t.Helper()
	if err := tap.conn.Flush(); err != nil {
		t.Fatalf("flush the tap: %v", err)
	}
	var reads []storedRead
	for {
		select {
		case msg := <-tap.reads:
			var read storedRead
			if err := json.Unmarshal(msg.Data, &read); err != nil {
				t.Fatalf("decode the stored-message request %q: %v", msg.Data, err)
			}
			reads = append(reads, read)
		default:
			return reads
		}
	}
}

func fillerAt(t *testing.T, rig *roleRig) bus.StoredMessage {
	t.Helper()
	ack, err := rig.client.JS().Publish("notifications.team.kept-notice-filler", []byte("{}"))
	if err != nil {
		t.Fatalf("store a filler message: %v", err)
	}
	stored, err := rig.client.StoredMessageAtInTurn(context.Background(), ack.Sequence)
	if err != nil {
		t.Fatalf("read back the filler at %d: %v", ack.Sequence, err)
	}
	return stored
}

func giveUpStretch(t *testing.T, rig *roleRig, role, keepFor string) bus.KeptLaneGivenUp {
	t.Helper()
	from, through, floor := fillerAt(t, rig), fillerAt(t, rig), fillerAt(t, rig)
	stream, _, err := rig.client.StreamIDAndLastSequence(context.Background())
	if err != nil {
		t.Fatalf("read the stream's identity: %v", err)
	}
	notice := bus.KeptLaneGivenUp{
		Stream: stream, Role: role, KeepFor: keepFor, Cursor: from.Sequence - 1, From: from.Sequence, Through: through.Sequence,
		Reason: bus.KeptGivenUpBelowFloor, Floor: floor.Sequence, FloorAt: floor.Time.UnixMilli(), GivenUpAt: time.Now().UnixMilli(),
	}
	if err := rig.client.PublishKeptLaneGivenUp(context.Background(), notice); err != nil {
		t.Fatalf("store the given-up notice of role %s: %v", role, err)
	}
	return notice
}

type expiredCopyKey struct {
	event    int64
	role     string
	sequence uint64
}

func expireRoutedCopy(t *testing.T, rig *roleRig, outbox *Outbox, key, role string) expiredCopyKey {
	t.Helper()
	event := rig.routedEvent(t, key, role, model.Actor{Kind: "user", ID: "alice"})
	outbox.scan(context.Background(), unfenced{})
	lane := keptLane(t, rig.client, role)
	if len(lane) == 0 {
		t.Fatalf("role %s's kept lane holds no copy after the scan", role)
	}
	notice := expire(t, rig.client, role, lane[len(lane)-1])
	return expiredCopyKey{event: event.ID, role: role, sequence: notice.Sequence}
}

type givenUpKey struct {
	role, keepFor string
	from, through uint64
}

func recordedExpiries(t *testing.T, rig *roleRig) map[expiredCopyKey]int {
	t.Helper()
	rows, err := rig.database.Pool.Query(context.Background(), `select event_id, role, copy_sequence from outbox_role_copy_expiries`)
	if err != nil {
		t.Fatalf("read the recorded expiries: %v", err)
	}
	defer rows.Close()
	found := map[expiredCopyKey]int{}
	for rows.Next() {
		var key expiredCopyKey
		var sequence int64
		if err := rows.Scan(&key.event, &key.role, &sequence); err != nil {
			t.Fatalf("scan a recorded expiry: %v", err)
		}
		key.sequence = uint64(sequence)
		found[key]++
	}
	return found
}

func recordedNotes(t *testing.T, rig *roleRig) map[givenUpKey]int {
	t.Helper()
	rows, err := rig.database.Pool.Query(context.Background(), `select role, keep_for, from_sequence, through_sequence from outbox_role_given_up_notes`)
	if err != nil {
		t.Fatalf("read the given-up notes: %v", err)
	}
	defer rows.Close()
	found := map[givenUpKey]int{}
	for rows.Next() {
		var key givenUpKey
		var from, through int64
		if err := rows.Scan(&key.role, &key.keepFor, &from, &through); err != nil {
			t.Fatalf("scan a given-up note: %v", err)
		}
		key.from, key.through = uint64(from), uint64(through)
		found[key]++
	}
	return found
}

func exactlyOnce[K comparable](want map[K]bool, got map[K]int) error {
	var faults []string
	for key := range want {
		if got[key] != 1 {
			faults = append(faults, fmt.Sprintf("%+v recorded %d times", key, got[key]))
		}
	}
	for key, n := range got {
		if !want[key] {
			faults = append(faults, fmt.Sprintf("%+v recorded %d times though no notice names it", key, n))
		}
	}
	if len(faults) != 0 {
		slices.Sort(faults)
		return errors.New(strings.Join(faults, "; "))
	}
	return nil
}

func holderBackoffFault(attempts int, wait time.Duration) error {
	if attempts < 1 {
		return nil
	}
	want := 10 * time.Minute
	if attempts <= 5 {
		want = min(30*time.Second<<(attempts-1), want)
	}
	if wait < want-5*time.Second || wait > want+5*time.Second {
		return fmt.Errorf("after %d resolves with no holder a note waits %s, want %s", attempts, wait, want)
	}
	return nil
}

type noticeRun struct {
	t        *testing.T
	rig      *roleRig
	deps     Deps
	outbox   *Outbox
	tap      *storedReadTap
	reads    []storedRead
	expiries map[expiredCopyKey]bool
	notes    map[givenUpKey]bool
	claimed  map[string]string
	issues   int
	failAck  atomic.Int64
	failed   atomic.Int64
}

func newNoticeRun(t *testing.T) *noticeRun {
	t.Helper()
	rig := newRoleRig(t)
	js, err := rig.conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	durable := topology.KeptNoticesDurableConfig()
	durable.AckWait = time.Second
	if _, err := js.UpdateConsumer(topology.KeptNoticesStream, &durable); err != nil {
		t.Fatalf("shorten the durable's ack wait for the test: %v", err)
	}
	run := &noticeRun{t: t, rig: rig, expiries: map[expiredCopyKey]bool{}, notes: map[givenUpKey]bool{}, claimed: map[string]string{}}
	run.deps = rig.withIssueMessages(t, rig.deps())
	setBeforeKeptNoticeAck(t, &run.deps, func(uint64) error {
		if run.failAck.Add(-1) >= 0 {
			run.failed.Add(1)
			return errors.New("the process stopped after the notice's transaction and before its ack")
		}
		return nil
	})
	run.outbox = holding(t, run.deps)
	run.tap = tapStoredReads(t, rig.conn)
	if _, err := rig.client.NextStoredMessage(context.Background(), bus.KeptTopicPrefix+"given-up.>", 1); err != nil && !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Fatalf("control: read by subject through the outbox's client: %v", err)
	}
	if reads := run.tap.all(t); !slices.ContainsFunc(reads, func(read storedRead) bool { return read.Next == bus.KeptTopicPrefix+"given-up.>" }) {
		t.Fatalf("control: the tap saw %+v, not the read by subject the outbox's client sent; it cannot see the outbox's reads", reads)
	}
	return run
}

type noticeOp struct {
	kind string
	arg  int
}

func (op noticeOp) String() string { return fmt.Sprintf("%s(%d)", op.kind, op.arg) }

func (r *noticeRun) apply(op noticeOp) {
	r.t.Helper()
	switch op.kind {
	case "expire":
		r.issues++
		key := expireRoutedCopy(r.t, r.rig, r.outbox, fmt.Sprintf("T-%d", r.issues), fmt.Sprintf("expiry-only-%d", r.issues))
		r.expiries[key] = true
	case "give-up":
		keepFor := ""
		if op.arg%2 == 1 {
			keepFor = (10 * time.Minute).String()
		}
		notice := giveUpStretch(r.t, r.rig, fmt.Sprintf("given-up-%d", op.arg%3), keepFor)
		r.notes[givenUpKey{role: notice.Role, keepFor: notice.KeepFor, from: notice.From, through: notice.Through}] = true
	case "pass":
		r.outbox.passKeptExpiries(context.Background(), unfenced{})
	case "restart":
		r.outbox = holding(r.t, r.deps)
	case "lose-ack":
		r.failAck.Store(1)
	case "wait":
		time.Sleep(1100 * time.Millisecond)
	case "claim":
		role := fmt.Sprintf("given-up-%d", op.arg%3)
		holder := "ses_" + strings.ReplaceAll(role, "-", "_")
		r.rig.claim(r.t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
		r.claimed[role] = holder
	case "due":
		if _, err := r.rig.database.Pool.Exec(context.Background(), `update outbox_role_given_up_notes set next_attempt_at = null where posted_at is null`); err != nil {
			r.t.Fatalf("make the notes due: %v", err)
		}
	}
	r.reads = append(r.reads, r.tap.all(r.t)...)
}

func (r *noticeRun) settle() {
	r.t.Helper()
	for _, kind := range []string{"wait", "pass", "pass", "due", "pass", "wait", "pass"} {
		r.apply(noticeOp{kind: kind})
	}
}

func (r *noticeRun) check() {
	r.t.Helper()
	if len(r.expiries)+len(r.notes) == 0 {
		r.t.Fatal("UNKNOWN: the run published no notice, so nothing it checks was exercised")
	}
	exact := 0
	for _, read := range r.reads {
		switch {
		case read.Last != "" && keptLaneSubject(read.Last):
			// The handover's read of a kept role lane that answers no message reads the lane's end
			// to tell an empty lane from an unreadable one (bus.Client.NextStoredMessage).
		case read.Last != "":
			r.t.Errorf("I1: the outbox read the last message of %s", read.Last)
		case read.Next == "":
			exact++
		case !keptLaneSubject(read.Next):
			r.t.Errorf("I1: the outbox read %s by subject from %d", read.Next, read.Seq)
		}
	}
	if exact == 0 {
		r.t.Fatalf("UNKNOWN: the tap saw no read by exact sequence in %d reads, though each notice the outbox records reads one; it may not see the outbox's reads", len(r.reads))
	}
	if err := exactlyOnce(r.expiries, recordedExpiries(r.t, r.rig)); err != nil {
		r.t.Errorf("I2: the expiry notices: %v", err)
	}
	if err := exactlyOnce(r.notes, recordedNotes(r.t, r.rig)); err != nil {
		r.t.Errorf("I2: the given-up notices: %v", err)
	}
	for role, holder := range r.claimed {
		told := directSystemMessages(r.t, r.rig.database, "session:"+holder)
		var notes int
		for key := range r.notes {
			if key.role == role {
				notes++
			}
		}
		if notes > 0 && (len(told) == 0 || len(told) > notes) {
			r.t.Errorf("I3: role %s's live holder got %d messages for %d stretches, want at least one and at most one per stretch", role, len(told), notes)
		}
	}
	for i := range 3 {
		if _, held := r.claimed[fmt.Sprintf("given-up-%d", i)]; held {
			continue
		}
		rows, err := r.rig.database.Pool.Query(context.Background(), `
			select max(attempt_count), extract(epoch from max(next_attempt_at) - now())
			from outbox_role_given_up_notes where role = $1 and posted_at is null and next_attempt_at is not null
			having count(*) > 0
		`, fmt.Sprintf("given-up-%d", i))
		if err != nil {
			r.t.Fatalf("read the waits of the unheld role's notes: %v", err)
		}
		for rows.Next() {
			var attempts int
			var wait float64
			if err := rows.Scan(&attempts, &wait); err != nil {
				r.t.Fatalf("scan a note's wait: %v", err)
			}
			if attempts == 0 {
				r.t.Errorf("I4: role given-up-%d's notes wait with no resolve counted", i)
			}
			if err := holderBackoffFault(attempts, time.Duration(wait*float64(time.Second))); err != nil {
				r.t.Errorf("I4: %v", err)
			}
		}
		rows.Close()
	}
}

func keptLaneSubject(subject string) bool {
	return strings.HasPrefix(subject, bus.KeptRoleSubjectPrefix) || strings.HasPrefix(subject, bus.KeptRoleForPrefix)
}

func noticeSeed(seed uint64, steps int) []noticeOp {
	random := rand.New(rand.NewPCG(seed, seed^0x6b65707473))
	kinds := []string{"expire", "give-up", "give-up", "pass", "pass", "restart", "lose-ack", "wait", "claim", "due"}
	ops := []noticeOp{{kind: "give-up", arg: int(seed)}}
	for range steps {
		ops = append(ops, noticeOp{kind: kinds[random.IntN(len(kinds))], arg: random.IntN(6)})
	}
	return ops
}

// TestEveryKeptNoticeIsRecordedOnceWithNoReadBySubject plays expiry and given-up notices, written
// through the listeners' own bus functions, with passes, restarts, lost acknowledgements, a
// holder's claim and the notes falling due, in fixed rows and seeded runs. After each run:
//   - I1: the outbox read the notification stream only by exact sequence, but for the handover's
//     read of a kept role lane and that read's check of the lane's end after a miss, never a notice
//     subject or the last message of any other subject;
//   - I2: each notice is recorded exactly once - an expiry row per expiry notice, a note per
//     given-up stretch - and no note names a stretch no notice gave up, so a role with expiry
//     notices alone has no note (C3);
//   - I3: a role's live holder is told, at most once per stretch;
//   - I4: a role with no live holder has each of its notes wait min(30 s × 2^(n-1), 10 min) after n
//     resolves.
//
// A run that published no notice, or whose tap saw no read by exact sequence, is UNKNOWN. Each run
// first sends a read by subject through the outbox's own client and fails unless the tap sees it
// (C1); C2 deletes one note and C4 waits a constant 30 s, and each must fail its invariant.
func TestEveryKeptNoticeIsRecordedOnceWithNoReadBySubject(t *testing.T) {
	t.Parallel()
	t.Run("C2: a deleted note fails I2", func(t *testing.T) {
		t.Parallel()
		want := map[givenUpKey]bool{{role: "a", from: 1, through: 2}: true, {role: "a", from: 3, through: 4}: true}
		if exactlyOnce(want, map[givenUpKey]int{{role: "a", from: 1, through: 2}: 1}) == nil {
			t.Fatal("I2 passed with one of two notes deleted")
		}
	})
	t.Run("C4: a constant 30 s wait fails I4", func(t *testing.T) {
		t.Parallel()
		if holderBackoffFault(3, 30*time.Second) == nil {
			t.Fatal("I4 passed a third resolve that waited 30 s")
		}
	})
	fixed := []struct {
		name string
		ops  []noticeOp
	}{
		{"a first pass reads each kind of notice", []noticeOp{{"give-up", 0}, {"expire", 0}, {"pass", 0}}},
		{"an expiry-only role gets no note", []noticeOp{{"expire", 1}, {"expire", 2}, {"give-up", 0}, {"pass", 0}, {"pass", 0}}},
		{"an acknowledgement lost after the record", []noticeOp{{"give-up", 0}, {"expire", 0}, {"lose-ack", 0}, {"pass", 0}, {"wait", 0}, {"restart", 0}, {"pass", 0}}},
		{"an unheld role backs off and a claimed one is told", []noticeOp{{"give-up", 0}, {"give-up", 1}, {"pass", 0}, {"due", 0}, {"pass", 0}, {"due", 0}, {"pass", 0}, {"claim", 1}, {"due", 0}, {"pass", 0}}},
	}
	for _, row := range fixed {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			run := newNoticeRun(t)
			for _, op := range row.ops {
				run.apply(op)
			}
			run.settle()
			run.check()
		})
	}
	for seed := uint64(1); seed <= 12; seed++ {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			ops := noticeSeed(seed, 12)
			t.Logf("seed %d plays %v", seed, ops)
			run := newNoticeRun(t)
			for _, op := range ops {
				run.apply(op)
			}
			run.settle()
			run.check()
		})
	}
}

// TestAKeptNoticeRecordedBeforeACrashIsRecordedOnceWhenDeliveredAgain stores an expiry notice and
// a given-up notice, and stops the pass right after the first notice's transaction commits and
// before its acknowledgement, as a process that ends there. Once the durable's AckWait passes, a
// new process takes both again: each must be recorded exactly once, and the durable must hold
// nothing more. The stop must have happened, or the check is UNKNOWN.
func TestAKeptNoticeRecordedBeforeACrashIsRecordedOnceWhenDeliveredAgain(t *testing.T) {
	t.Parallel()
	run := newNoticeRun(t)
	run.apply(noticeOp{kind: "expire", arg: 0})
	run.apply(noticeOp{kind: "give-up", arg: 0})
	run.failAck.Store(1)
	run.apply(noticeOp{kind: "pass"})
	if got := run.failed.Load(); got != 1 {
		t.Fatalf("UNKNOWN: the process stopped before %d acknowledgements, want one", got)
	}
	if recorded := recordedExpiries(t, run.rig); len(recorded) != 1 {
		t.Fatalf("before the notices came again the store holds %d expiry records, want the first notice's one", len(recorded))
	}
	for _, op := range []string{"wait", "restart", "pass", "pass"} {
		run.apply(noticeOp{kind: op})
	}
	if err := exactlyOnce(run.expiries, recordedExpiries(t, run.rig)); err != nil {
		t.Errorf("the expiry notice delivered again: %v", err)
	}
	if err := exactlyOnce(run.notes, recordedNotes(t, run.rig)); err != nil {
		t.Errorf("the given-up notice delivered again: %v", err)
	}
	state, err := run.rig.client.CIConsumerInfoOn(context.Background(), topology.KeptNoticesStream, topology.KeptNoticesDurable)
	if err != nil || state.NumAckPending != 0 || state.NumPending != 0 {
		t.Fatalf("the durable after the second process = %+v, %v; want nothing pending or unacknowledged", state, err)
	}
}

// TestDispatchTakesNoticesFromAKeptNoticesStreamRecreatedEmpty records a notice, then loses the
// whole kept-notices stream. While the stream is missing a pass finds nothing to take: it reports
// neither a failure nor a full read, twice in a row, and records nothing. The
// topology Job then makes the stream again, empty, from its row - with its durable in one row and
// without it in the other, where Dispatch makes the durable from the row - and a listener stores a
// new notice. Dispatch must take it at the new stream's first message and record it, and must not
// record the first notice twice.
func TestDispatchTakesNoticesFromAKeptNoticesStreamRecreatedEmpty(t *testing.T) {
	t.Parallel()
	for _, withDurable := range []bool{true, false} {
		t.Run(fmt.Sprintf("the Job makes the durable: %v", withDurable), func(t *testing.T) {
			t.Parallel()
			run := newNoticeRun(t)
			run.apply(noticeOp{kind: "give-up", arg: 0})
			run.apply(noticeOp{kind: "pass"})
			js, err := run.rig.conn.JetStream()
			if err != nil {
				t.Fatal(err)
			}
			if err := js.DeleteStream(topology.KeptNoticesStream); err != nil {
				t.Fatalf("lose the kept-notices stream: %v", err)
			}
			recorded := len(recordedNotes(t, run.rig))
			for i := range 2 {
				if full, failed := run.outbox.passKeptExpiries(context.Background(), unfenced{}); full || failed {
					t.Fatalf("pass %d with no kept-notices stream reported full %t, failed %t; want neither: a missing stream holds nothing to take", i+1, full, failed)
				}
			}
			if got := len(recordedNotes(t, run.rig)); got != recorded {
				t.Fatalf("the passes with no kept-notices stream left %d notes recorded, want the %d before them", got, recorded)
			}
			config := run.rig.client.JS()
			for _, row := range topology.Declared() {
				if row.Name() != topology.KeptNoticesStream {
					continue
				}
				stream := row.Config()
				stream.Replicas, stream.MaxBytes = 1, 64<<20
				if _, err := config.AddStream(&stream); err != nil {
					t.Fatalf("make the stream again from its row: %v", err)
				}
				if withDurable {
					durable := row.Consumers[0].Config
					if _, err := config.AddConsumer(stream.Name, &durable); err != nil {
						t.Fatalf("make the durable again from its row: %v", err)
					}
				}
			}
			run.apply(noticeOp{kind: "give-up", arg: 1})
			if !withDurable {
				run.apply(noticeOp{kind: "pass"})
			}
			run.apply(noticeOp{kind: "pass"})
			if err := exactlyOnce(run.notes, recordedNotes(t, run.rig)); err != nil {
				t.Fatalf("after the stream was made again: %v", err)
			}
			state, err := run.rig.client.CIConsumerInfoOn(context.Background(), topology.KeptNoticesStream, topology.KeptNoticesDurable)
			if err != nil || !state.Exists || state.AckFloorStreamSeq != 1 {
				t.Fatalf("the durable after the new notice = %+v, %v; want it made and acknowledged through the new stream's first message", state, err)
			}
		})
	}
}

// lengthenKeptNoticesAckWait gives Dispatch's durable on the kept-notices stream an AckWait of an
// hour, so a notice it delivered comes again within a test only when a take gave it back.
func lengthenKeptNoticesAckWait(t *testing.T, rig *roleRig) {
	t.Helper()
	js, err := rig.conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	durable := topology.KeptNoticesDurableConfig()
	durable.AckWait = time.Hour
	if _, err := js.UpdateConsumer(topology.KeptNoticesStream, &durable); err != nil {
		t.Fatalf("lengthen the durable's ack wait for the test: %v", err)
	}
}

// requireExpiriesRecorded fails t unless the store holds one expiry record for each of keys and
// none other.
func requireExpiriesRecorded(t *testing.T, rig *roleRig, when string, keys ...expiredCopyKey) {
	t.Helper()
	want := make(map[expiredCopyKey]bool, len(keys))
	for _, key := range keys {
		want[key] = true
	}
	if err := exactlyOnce(want, recordedExpiries(t, rig)); err != nil {
		t.Fatalf("%s: %v", when, err)
	}
}

// takeTap hands each take of Dispatch's kept notices to the client and keeps the stream sequences
// each take answered. cut, when set, makes the next take in the client's place, once.
type takeTap struct {
	KeptLaneReader
	cut   func(ctx context.Context, max int) ([]bus.CIMessage, error)
	takes [][]uint64
}

func (w *takeTap) TakeKeptNotices(ctx context.Context, max int) ([]bus.CIMessage, error) {
	take := w.KeptLaneReader.TakeKeptNotices
	if w.cut != nil {
		take, w.cut = w.cut, nil
	}
	taken, err := take(ctx, max)
	sequences := make([]uint64, 0, len(taken))
	for _, message := range taken {
		sequences = append(sequences, message.StreamSeq)
	}
	w.takes = append(w.takes, sequences)
	return taken, err
}

// movedFence is a publisher hold whose deadline passes once it is moved.
type movedFence struct {
	unfenced
	moved atomic.Bool
}

func (f *movedFence) Deadline() time.Time {
	if f.moved.Load() {
		return passedDeadline
	}
	return openDeadline
}

const keptNoticeGiveBackAdvisory = "$JS.EVENT.ADVISORY.CONSUMER.MSG_NAKED." + topology.KeptNoticesStream + "." + topology.KeptNoticesDurable

// keptNoticeAnswers reads, on the test's own connection, each answer a client sends Dispatch's
// durable on the kept-notices stream - an acknowledgement or a give-back, by the notice's stream
// sequence - and the server's advisory of each give-back it applied.
type keptNoticeAnswers struct {
	conn      *natsgo.Conn
	answers   chan *natsgo.Msg
	advisory  chan *natsgo.Msg
	takenBack map[uint64]bool
}

func watchKeptNoticeAnswers(t *testing.T, conn *natsgo.Conn) *keptNoticeAnswers {
	t.Helper()
	w := &keptNoticeAnswers{conn: conn, answers: make(chan *natsgo.Msg, 1<<12), advisory: make(chan *natsgo.Msg, 1<<12), takenBack: map[uint64]bool{}}
	for subject, into := range map[string]chan *natsgo.Msg{"$JS.ACK.>": w.answers, keptNoticeGiveBackAdvisory: w.advisory} {
		subscription, err := conn.ChanSubscribe(subject, into)
		if err != nil {
			t.Fatalf("subscribe to %s: %v", subject, err)
		}
		t.Cleanup(func() { _ = subscription.Unsubscribe() })
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the readers of the kept notices' answers: %v", err)
	}
	return w
}

// sentBy answers the stream sequences client acknowledged and gave back since the last read. It
// flushes client's connection and then the watch's own: once the first flush returns the server
// has routed each answer client sent before it, and the watch's connection reads those before the
// second flush's answer, so no answer sent before the call is still on its way.
func (w *keptNoticeAnswers) sentBy(t *testing.T, client *bus.Client) (acked, givenBack []uint64) {
	t.Helper()
	for _, conn := range []*natsgo.Conn{client.ConnectedConn(), w.conn} {
		if conn == nil {
			t.Fatal("UNKNOWN: the outbox's client has no connection to flush its answers on")
		}
		if err := conn.Flush(); err != nil {
			t.Fatalf("flush the answers to the kept notices: %v", err)
		}
	}
	for {
		select {
		case message := <-w.answers:
			meta, err := (&natsgo.Msg{Reply: message.Subject, Sub: message.Sub}).Metadata()
			if err != nil || meta.Stream != topology.KeptNoticesStream || meta.Consumer != topology.KeptNoticesDurable {
				continue
			}
			switch answer := strings.TrimSpace(string(message.Data)); {
			case answer == "" || answer == "+ACK":
				acked = append(acked, meta.Sequence.Stream)
			case strings.HasPrefix(answer, "-NAK"):
				givenBack = append(givenBack, meta.Sequence.Stream)
			default:
				t.Fatalf("the kept notice at %d was answered %q, want an acknowledgement or a give-back", meta.Sequence.Stream, answer)
			}
		default:
			return acked, givenBack
		}
	}
}

// awaitTakenBack waits for the server's advisory of the give-back of each notice at sequences. The
// server sends it while it puts the notice back for delivery, under the durable's lock that a pull
// takes, so a take that starts after the advisory is delivered those notices first.
func (w *keptNoticeAnswers) awaitTakenBack(t *testing.T, sequences []uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the server's advisories of the give-backs of the kept notices at %v", sequences), func() ([]uint64, bool) {
		for drained := false; !drained; {
			select {
			case message := <-w.advisory:
				var advisory struct {
					StreamSeq uint64 `json:"stream_seq"`
				}
				if err := json.Unmarshal(message.Data, &advisory); err != nil {
					t.Fatalf("decode a give-back advisory: %v", err)
				}
				w.takenBack[advisory.StreamSeq] = true
			default:
				drained = true
			}
		}
		missing := slices.DeleteFunc(slices.Clone(sequences), func(sequence uint64) bool { return w.takenBack[sequence] })
		return missing, len(missing) == 0
	})
}

// TestAnExpiryReadThatRanOutOfTimeGoesOnFromWhereItStopped cuts a take of Dispatch's kept notices
// short in each row, and checks that the next take goes on from the first notice the cut one did
// not record:
//   - the take's context runs out of time once the durable delivered the first of two notices, as a
//     pull whose deadline passes between two deliveries ends (bus.Client.FetchCIFrom): the take is
//     answered that notice and the context's error;
//   - the publisher hold's deadline passes, or the take's context ends, once the first of two
//     notices is recorded;
//   - a full batch, keptNoticeBatch notices of keptNoticeBatch+1, leaves the last one.
//
// The durable's AckWait is an hour, so a notice comes again within the test only when a take gave
// it back. The cut take must acknowledge each notice it recorded and give back each one it took
// and did not record, as the client's answers on the wire show; the next take must take the notices
// left, from the first one the cut take did not record, and each notice must be recorded once. A
// cut that does not fall inside the batch is UNKNOWN.
func TestAnExpiryReadThatRanOutOfTimeGoesOnFromWhereItStopped(t *testing.T) {
	t.Parallel()
	type cutTake struct {
		rig       *roleRig
		tap       *takeTap
		beforeAck func()
	}
	rows := []struct {
		name                     string
		notices, taken, recorded int
		full, failed             bool
		cut                      func(t *testing.T, take *cutTake) (context.Context, fence)
	}{
		{
			name: "the take's context ran out of time between two deliveries", notices: 2, taken: 1, failed: true,
			cut: func(t *testing.T, take *cutTake) (context.Context, fence) {
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				t.Cleanup(cancel)
				take.tap.cut = func(ctx context.Context, _ int) ([]bus.CIMessage, error) {
					taken, err := take.rig.client.TakeKeptNotices(ctx, 1)
					if err != nil || len(taken) != 1 {
						t.Fatalf("UNKNOWN: before its deadline the take was delivered %d notices (%v), want the first", len(taken), err)
					}
					<-ctx.Done()
					if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
						t.Fatalf("UNKNOWN: the take's context ended with %v, want its deadline", ctx.Err())
					}
					return taken, ctx.Err()
				}
				return ctx, unfenced{}
			},
		},
		{
			name: "the publisher hold's deadline passed inside the batch", notices: 2, taken: 2, recorded: 1,
			cut: func(_ *testing.T, take *cutTake) (context.Context, fence) {
				hold := &movedFence{}
				take.beforeAck = func() { hold.moved.Store(true) }
				return context.Background(), hold
			},
		},
		{
			name: "the take's context ended inside the batch", notices: 2, taken: 2, recorded: 1,
			cut: func(t *testing.T, take *cutTake) (context.Context, fence) {
				ctx, cancel := context.WithCancel(context.Background())
				t.Cleanup(cancel)
				take.beforeAck = cancel
				return ctx, unfenced{}
			},
		},
		{
			name: "a full batch", notices: keptNoticeBatch + 1, taken: keptNoticeBatch, recorded: keptNoticeBatch, full: true,
			cut: func(*testing.T, *cutTake) (context.Context, fence) { return context.Background(), unfenced{} },
		},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			take := &cutTake{rig: newRoleRig(t)}
			rig := take.rig
			lengthenKeptNoticesAckWait(t, rig)
			take.tap = &takeTap{KeptLaneReader: rig.client}
			deps := rig.deps()
			deps.KeptLanes = take.tap
			setBeforeKeptNoticeAck(t, &deps, func(uint64) error {
				if cut := take.beforeAck; cut != nil {
					take.beforeAck = nil
					cut()
				}
				return nil
			})
			outbox := holding(t, deps)
			keys := make([]expiredCopyKey, 0, row.notices)
			sequences := make([]uint64, 0, row.notices)
			for i := range row.notices {
				role := fmt.Sprintf("expiry-cut-%d", i)
				keys = append(keys, expireRoutedCopy(t, rig, outbox, fmt.Sprintf("T-%d", i+1), role))
				notice, err := lastKeptNotice(context.Background(), rig.client, bus.KeptNoticeExpiredSubject(role))
				if err != nil {
					t.Fatalf("read back role %s's expiry notice: %v", role, err)
				}
				sequences = append(sequences, notice.Sequence)
			}
			if len(take.tap.takes) != 0 {
				t.Fatalf("UNKNOWN: the scans took the kept notices at %v before the first take", take.tap.takes)
			}
			answers := watchKeptNoticeAnswers(t, rig.conn)
			ctx, hold := row.cut(t, take)

			full, failed := outbox.takeKeptNotices(ctx, hold)
			acked, givenBack := answers.sentBy(t, rig.client)

			if len(take.tap.takes) != 1 || len(take.tap.takes[0]) != row.taken || take.beforeAck != nil {
				t.Fatalf("UNKNOWN: the first take took %v of the notices at %v, want the first %d with the cut made", take.tap.takes, sequences, row.taken)
			}
			if full != row.full || failed != row.failed {
				t.Errorf("the first take answered full %t, failed %t; want %t, %t", full, failed, row.full, row.failed)
			}
			if want := sequences[:row.recorded]; !slices.Equal(acked, want) {
				t.Errorf("the first take acknowledged the notices at %v, want the %d it recorded, %v", acked, row.recorded, want)
			}
			if want := sequences[row.recorded:row.taken]; !slices.Equal(givenBack, want) {
				t.Fatalf("the first take gave back the notices at %v, want each it took and did not record, %v: the durable delivers again a notice it was not given back only after its AckWait", givenBack, want)
			}
			requireExpiriesRecorded(t, rig, "after the first take", keys[:row.recorded]...)
			if len(givenBack) > 0 {
				answers.awaitTakenBack(t, givenBack)
			}

			full, failed = outbox.takeKeptNotices(context.Background(), unfenced{})

			if full || failed {
				t.Errorf("the next take answered full %t, failed %t; want it to reach the notices' end", full, failed)
			}
			if want := sequences[row.recorded:]; len(take.tap.takes) != 2 || !slices.Equal(take.tap.takes[1], want) {
				t.Errorf("the next take took %v, want the notices the first one did not record, from where it stopped: %v", take.tap.takes[1:], want)
			}
			requireExpiriesRecorded(t, rig, "after the next take", keys...)
			if floor := keptNoticesSettled(t, rig.client); floor != sequences[len(sequences)-1] {
				t.Errorf("after the next take the durable acknowledged through %d, want the last notice's %d", floor, sequences[len(sequences)-1])
			}
		})
	}
}

type expiryCopyReadFault struct {
	KeptLaneReader
	sequence uint64
}

func (r *expiryCopyReadFault) StoredMessageAt(ctx context.Context, subject string, sequence uint64) (bus.StoredMessage, error) {
	if r.sequence != 0 && sequence == r.sequence {
		return bus.StoredMessage{}, context.DeadlineExceeded
	}
	return r.KeptLaneReader.StoredMessageAt(ctx, subject, sequence)
}

func requireExpiryCopyReadError(t *testing.T, records []slog.Record, subject string) {
	t.Helper()
	for _, record := range records {
		if record.Level != slog.LevelError || record.Message != "dispatch outbox: record a kept notice" {
			continue
		}
		var named string
		var reason error
		record.Attrs(func(attr slog.Attr) bool {
			switch attr.Key {
			case "subject":
				named = attr.Value.String()
			case "error":
				reason, _ = attr.Value.Any().(error)
			}
			return true
		})
		if named == subject && errors.Is(reason, context.DeadlineExceeded) {
			return
		}
	}
	t.Fatalf("the copy-read failure did not log the subject %q and the read deadline: %+v", subject, records)
}

// TestAnUnreadableNewestNoticeHoldsBackNoOlderOne stores two expiry notices and damages the newer
// one's stored bytes on the server's disk (testnats.Server.FlipStored), so the server can load the
// older one and not the newer. A take must record and acknowledge the older notice and record
// nothing of the newer one; once its bytes are whole again, the next take records it. The newer
// notice must read back as unreadable and the older one as whole, or the check is UNKNOWN.
//
// The server's consumer passes over a stored message it cannot load, so the take is delivered the
// older notice alone and nothing in its answer names the newer one: unlike the read by subject the
// durable replaced (bus.ErrUnreadableSubject), the take does not report it, and the test holds the
// take's failure flag to nothing while the notice is unreadable. The newer notice comes again here
// because the flip back restarts the server and the durable takes up the position it stored, the
// older notice's; a later notice delivered while it is unreadable would move that position past it.
// After the notice is readable again, a timeout reading the copy it names must log the notice's
// subject and give the notice back. This test captures the default logger.
func TestAnUnreadableNewestNoticeHoldsBackNoOlderOne(t *testing.T) {
	ctx := context.Background()
	server, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	client, err := bus.Connect([]string{url})
	if err != nil {
		t.Fatalf("connect the outbox's client: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	rig := newRoleRigOn(t, url, client, testnats.Connect(t, url))
	lengthenKeptNoticesAckWait(t, rig)
	deps := rig.deps()
	reader := &expiryCopyReadFault{KeptLaneReader: deps.KeptLanes}
	deps.KeptLanes = reader
	outbox := holding(t, deps)
	const role, unread = "expiry-older", "expiry-unread"
	older := expireRoutedCopy(t, rig, outbox, "T-1", role)
	newer := expireRoutedCopy(t, rig, outbox, "T-2", unread)
	olderNotice, err := lastKeptNotice(ctx, client, bus.KeptNoticeExpiredSubject(role))
	if err != nil {
		t.Fatalf("read back role %s's expiry notice: %v", role, err)
	}
	notice, err := lastKeptNotice(ctx, client, bus.KeptNoticeExpiredSubject(unread))
	if err != nil {
		t.Fatalf("read back role %s's expiry notice: %v", unread, err)
	}
	if olderNotice.Sequence >= notice.Sequence {
		t.Fatalf("UNKNOWN: role %s's notice is at %d, not before role %s's at %d", role, olderNotice.Sequence, unread, notice.Sequence)
	}
	flipAndReconnect := func() {
		t.Helper()
		previous := client.Connection()
		before := previous.Stats().Reconnects
		server.FlipStored(t, topology.KeptNoticesStream, notice.Data)
		testwait.Until(t, "the outbox client to reconnect after the broker restart", func() (uint64, bool) {
			connected := client.ConnectedConn()
			reconnects := previous.Stats().Reconnects
			return reconnects, connected != nil && connected.IsConnected() &&
				(connected != previous || reconnects > before)
		})
	}
	readBack := func(stored bus.StoredMessage) error {
		_, err := client.JS().GetMsg(topology.KeptNoticesStream, stored.Sequence)
		return err
	}
	flipAndReconnect()
	if err := readBack(olderNotice); err != nil {
		t.Fatalf("UNKNOWN: with the newer notice damaged the older one at %d reads back %v, want it whole", olderNotice.Sequence, err)
	}
	api := bus.JetStreamAPI{Requests: client.ConnectedConn()}
	if _, err := bus.ReadSubject(testwait.Context(t), api, topology.KeptNoticesStream, notice.Subject, "outbox_test"); !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("UNKNOWN: reading the damaged notice at %d by subject answered %v, want bus.ErrUnreadableSubject", notice.Sequence, err)
	}

	for take := 1; take <= 2; take++ {
		full, failed := outbox.takeKeptNotices(ctx, unfenced{})
		t.Logf("take %d with the newer notice unreadable answered full %t, failed %t", take, full, failed)
		if full {
			t.Errorf("take %d with the newer notice unreadable answered full, want the notices' end", take)
		}
		requireExpiriesRecorded(t, rig, fmt.Sprintf("take %d with the newer notice unreadable", take), older)
	}
	if acked := keptNoticesAckedTo(t, client, olderNotice.Sequence); acked != olderNotice.Sequence {
		t.Fatalf("with the newer notice unreadable the durable acknowledged through %d, want the older notice's %d", acked, olderNotice.Sequence)
	}
	if state := keptNoticesState(t, client); state.NumAckPending != 0 {
		t.Errorf("with the newer notice unreadable the durable = %+v; want no notice delivered and unacknowledged", state)
	}

	flipAndReconnect()
	if err := readBack(notice); err != nil {
		t.Fatalf("UNKNOWN: the notice at %d, whole again, reads back %v", notice.Sequence, err)
	}

	reader.sequence = newer.sequence
	answers := watchKeptNoticeAnswers(t, testnats.Connect(t, url))
	var logged logtest.Recorder
	restore := logtest.Swap(t, &logged)
	full, failed := outbox.takeKeptNotices(ctx, unfenced{})
	restore()
	reader.sequence = 0
	if full || !failed {
		t.Fatalf("the take whose copy read timed out answered full %t, failed %t; want a failed take", full, failed)
	}
	requireExpiryCopyReadError(t, logged.Records(), notice.Subject)
	requireExpiriesRecorded(t, rig, "after the failed copy read", older)
	acked, givenBack := answers.sentBy(t, client)
	if len(acked) != 0 || !slices.Equal(givenBack, []uint64{notice.Sequence}) {
		t.Fatalf("the failed copy read acknowledged %v and gave back %v, want no acknowledgement and %d given back", acked, givenBack, notice.Sequence)
	}
	answers.awaitTakenBack(t, givenBack)
	if full, failed := outbox.takeKeptNotices(ctx, unfenced{}); full || failed {
		t.Fatalf("the take of the notice that is whole again answered full %t, failed %t; want it to reach the notices' end", full, failed)
	}
	requireExpiriesRecorded(t, rig, "once the newer notice was whole again", older, newer)
	if acked := keptNoticesAckedTo(t, client, notice.Sequence); acked != notice.Sequence {
		t.Fatalf("once the newer notice was whole again the durable acknowledged through %d, want its %d", acked, notice.Sequence)
	}
}

func TestDispatchExactReadRecoversAfterAnUnansweredReply(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	const subject = "notifications.team.dispatch-read-recovery"
	url := testnats.URL(t)
	conn := testnats.Connect(t, url)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{
		Name: bus.Stream, Subjects: []string{subject}, Storage: natsgo.MemoryStorage,
	}, natsgo.Context(ctx)); err != nil {
		t.Fatalf("create the notification stream: %v", err)
	}
	first, err := js.Publish(subject, []byte("first"), natsgo.Context(ctx))
	if err != nil {
		t.Fatalf("store the first copy: %v", err)
	}
	second, err := js.Publish(subject, []byte("second"), natsgo.Context(ctx))
	if err != nil {
		t.Fatalf("store the second copy: %v", err)
	}
	want, err := js.GetMsg(bus.Stream, second.Sequence, natsgo.Context(ctx))
	if err != nil {
		t.Fatalf("read the second copy directly before injecting the fault: %v", err)
	}

	const requestSubject = "$JS.API.STREAM.MSG.GET." + bus.Stream
	relay := testnats.StartUnansweredRelayOn(t, url, requestSubject)
	client, err := bus.Connect([]string{relay.URL()}, bus.WithRequestWait(250*time.Millisecond))
	if err != nil {
		t.Fatalf("connect Dispatch's bus client through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	var clk timerClock = clock.Real()
	reader := boundedKeptLanes{reader: client, clock: &clk}

	relay.Arm(20)
	firstCtx, cancelFirst := context.WithTimeout(ctx, 1500*time.Millisecond)
	firstTime, firstErr := storedTimeAt(firstCtx, reader, first.Sequence)
	cancelFirst()
	if firstTime != nil || !errors.Is(firstErr, context.DeadlineExceeded) || relay.Sent() == 0 {
		t.Fatalf("the unanswered read at %d returned %v, %v after %d sends; want a request and a deadline", first.Sequence, firstTime, firstErr, relay.Sent())
	}
	relay.Arm(0)
	got, err := storedTimeAt(ctx, reader, second.Sequence)
	if err != nil || got == nil || !got.Equal(want.Time) {
		t.Fatalf("second exact read after an unanswered reply returned %v, %v after %d sends; want store time %s", got, err, relay.Sent(), want.Time)
	}
	if relay.Sent() != 1 {
		t.Fatalf("the healthy read sent %d requests, want one exact read", relay.Sent())
	}
	if absent, err := storedTimeAt(ctx, reader, second.Sequence+1); absent != nil || err != nil {
		t.Fatalf("the store time past the stream end returned %v, %v; want a missing time", absent, err)
	}
}

// storeNotificationExpiry stores the expiry notice of role's kept copy stored on the notification
// stream alone, with the final reason reason, as the role service stores its notices there
// (internal/roleservice). An empty reason stores it with none, as a listener's notice is stored
// there beside its copy on the kept-notices stream. It answers the notice's sequence.
func storeNotificationExpiry(t *testing.T, rig *roleRig, role string, stored envoybustest.StoredMessage, reason string) uint64 {
	t.Helper()
	data, err := json.Marshal(struct {
		envoybustest.KeptCopyExpiry
		FinalReason string `json:"final_reason,omitempty"`
	}{expiryNoticeOf(t, role, stored), reason})
	if err != nil {
		t.Fatalf("encode the expiry notice of role %s's copy %d: %v", role, stored.Sequence, err)
	}
	ack, err := rig.client.JS().Publish(bus.KeptExpiredSubject(role), data, natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("store the expiry notice of role %s's copy %d on %s: %v", role, stored.Sequence, bus.KeptExpiredSubject(role), err)
	}
	return ack.Sequence
}

// keptExpiredSettledThrough waits until Dispatch's durable on the notification stream has
// acknowledged every notice through seq and holds none delivered and unacknowledged.
func keptExpiredSettledThrough(t *testing.T, client *bus.Client, seq uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("Dispatch's %s durable acknowledging the notices through %d", bus.DispatchKeptExpiredDurable, seq), func() (bus.CIConsumerState, bool) {
		state, err := client.CIConsumerInfoOn(context.Background(), bus.Stream, bus.DispatchKeptExpiredDurable)
		if err != nil {
			t.Fatalf("read Dispatch's %s durable: %v", bus.DispatchKeptExpiredDurable, err)
		}
		return state, state.Exists && state.AckFloorStreamSeq >= seq && state.NumAckPending == 0
	})
}

// TestTheRoleServicesExpiryNoticeIsRecordedOnceFromTheNotificationStream stores a notice as the
// role service does, on the notification stream alone and with a final reason, and runs two
// expiry passes: Dispatch's durable there hands it over, the pass records the copy's expiry once,
// and the durable holds nothing unacknowledged.
func TestTheRoleServicesExpiryNoticeIsRecordedOnceFromTheNotificationStream(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role = "expiry-role-service"
	outbox := holding(t, rig.deps())
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	outbox.scan(context.Background(), unfenced{})
	lane := keptLane(t, rig.client, role)
	if len(lane) == 0 {
		t.Fatalf("role %s's kept lane holds no copy after the scan", role)
	}
	kept := lane[len(lane)-1]
	seq := storeNotificationExpiry(t, rig, role, kept, "expired")

	passExpiries(t, outbox)
	passExpiries(t, outbox)

	keptExpiredSettledThrough(t, rig.client, seq)
	want := expiredCopyKey{event: event.ID, role: role, sequence: kept.Sequence}
	if got := recordedExpiries(t, rig); got[want] != 1 || len(got) != 1 {
		t.Fatalf("the recorded expiries are %v, want the role service's notice of %+v recorded once", got, want)
	}
}

// TestANotificationStreamNoticeWithNoFinalReasonIsAcknowledgedUnrecorded stores a listener's
// expiry notice (on both streams, with no final reason) and, for another copy, a notice on the
// notification stream alone with no final reason. The pass records the listener's notice from the
// kept-notices stream, records nothing of the other one, and both durables hold nothing
// unacknowledged.
func TestANotificationStreamNoticeWithNoFinalReasonIsAcknowledgedUnrecorded(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role = "expiry-no-final-reason"
	outbox := holding(t, rig.deps())
	unnoticed := rig.routedEvent(t, "T-2", role, model.Actor{Kind: "user", ID: "alice"})
	outbox.scan(context.Background(), unfenced{})
	lane := keptLane(t, rig.client, role)
	if len(lane) == 0 {
		t.Fatalf("role %s's kept lane holds no copy after the scan", role)
	}
	other := lane[len(lane)-1]
	seq := storeNotificationExpiry(t, rig, role, other, "")
	listener := expireRoutedCopy(t, rig, outbox, "T-1", role)

	passExpiries(t, outbox)
	passExpiries(t, outbox)

	keptExpiredSettledThrough(t, rig.client, seq)
	keptNoticesSettled(t, rig.client)
	got := recordedExpiries(t, rig)
	if got[listener] != 1 || len(got) != 1 {
		t.Fatalf("the recorded expiries are %v, want the listener's notice of %+v alone, and nothing of event %d's copy %d, whose notice carries no final reason",
			got, listener, unnoticed.ID, other.Sequence)
	}
}

type uncreatableKeptExpired struct {
	KeptLaneReader
	ensures *atomic.Int32
}

func (uncreatableKeptExpired) TakeKeptExpired(context.Context, int) ([]bus.CIMessage, error) {
	return nil, natsgo.ErrNoResponders
}

func (u uncreatableKeptExpired) EnsureKeptExpiredDurable(context.Context) error {
	u.ensures.Add(1)
	return fmt.Errorf("%w: %w", bus.ErrKeptExpiredDurableUncreatable, natsgo.ErrNoResponders)
}

// TestAKeptExpiredDurableDispatchCannotCreateFailsNoPassAndIsTriedOnEachOne takes the notification
// stream's expiry notices three times while Dispatch's durable there is missing and its create
// fails. No take fails, each one tries the create again, and each one logs the failure. It does not
// run in parallel, since it reads the process's default logger.
func TestAKeptExpiredDurableDispatchCannotCreateFailsNoPassAndIsTriedOnEachOne(t *testing.T) {
	logs := &lockedLog{}
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	rig := newRoleRig(t)
	deps := rig.deps()
	var ensures atomic.Int32
	deps.KeptLanes = uncreatableKeptExpired{KeptLaneReader: rig.client, ensures: &ensures}
	blind := holding(t, deps)
	for pass := range 3 {
		if _, failed := blind.takeKeptExpired(context.Background(), unfenced{}); failed {
			t.Fatalf("take %d of the notification stream's expiry notices failed while Dispatch's durable there cannot be created, want no failure", pass+1)
		}
	}
	if got, logged := ensures.Load(), strings.Count(logs.String(), "its create failed"); got != 3 || logged != 3 {
		t.Fatalf("three takes tried the create %d times and logged its failure %d times, want 3 and 3:\n%s", got, logged, logs.String())
	}
}
