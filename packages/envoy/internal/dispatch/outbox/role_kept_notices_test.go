package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/session"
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
	stored, err := rig.client.StoredMessageAt(context.Background(), ack.Sequence)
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
	run.deps.beforeKeptNoticeAck = func(uint64) error {
		if run.failAck.Add(-1) >= 0 {
			run.failed.Add(1)
			return errors.New("the process stopped after the notice's transaction and before its ack")
		}
		return nil
	}
	run.outbox = holding(t, run.deps)
	run.tap = tapStoredReads(t, rig.conn)
	if _, err := bustest.NextStored(context.Background(), rig.client, bus.KeptTopicPrefix+"given-up.>", 1); err != nil && !errors.Is(err, natsgo.ErrMsgNotFound) {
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
		r.rig.claim(r.t, role, holder, session.SessionEntry{SelfSubscribed: true})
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
// whole kept-notices stream. While the stream is missing a pass fails and records nothing. The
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
			if _, failed := run.outbox.passKeptExpiries(context.Background(), unfenced{}); !failed {
				t.Fatal("a pass with no kept-notices stream reported no failure")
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
