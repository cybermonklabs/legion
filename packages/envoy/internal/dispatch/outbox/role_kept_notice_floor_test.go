package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/streamfloor"
)

// storedRead is a stored-message request of the notification stream as the server received it:
// the sequence it starts at and the subject it filters by, if any, or the subject whose last
// message it reads.
type storedRead struct {
	Seq  uint64 `json:"seq"`
	Next string `json:"next_by_subj"`
	Last string `json:"last_by_subj"`
}

// storedReadTap holds every stored-message request of the notification stream the test's server
// routed, read on a subscription of the stream's request subject beside the server's own.
type storedReadTap struct {
	conn  *natsgo.Conn
	reads chan *natsgo.Msg
}

func tapStoredReads(t *testing.T, conn *natsgo.Conn) *storedReadTap {
	t.Helper()
	tap := &storedReadTap{conn: conn, reads: make(chan *natsgo.Msg, 4096)}
	subscription, err := conn.ChanSubscribe("$JS.API.STREAM.MSG.GET."+bus.Stream, tap.reads)
	if err != nil {
		t.Fatalf("subscribe to the stream's stored-message requests: %v", err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the subscription to the stream's stored-message requests: %v", err)
	}
	return tap
}

// all is every stored-message request the server routed since the last call: the flush's round
// trip comes back after every request routed before it.
func (tap *storedReadTap) all(t *testing.T) []storedRead {
	t.Helper()
	if err := tap.conn.Flush(); err != nil {
		t.Fatalf("flush the tap of the stored-message requests: %v", err)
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

// next is every read by subject filter the server routed since the last call.
func (tap *storedReadTap) next(t *testing.T, filter string) []storedRead {
	t.Helper()
	return slices.DeleteFunc(tap.all(t), func(read storedRead) bool { return read.Next != filter })
}

func storeOn(t *testing.T, rig *roleRig, subject, body string) uint64 {
	t.Helper()
	ack, err := rig.client.JS().Publish(subject, []byte(body))
	if err != nil {
		t.Fatalf("store %q on %s: %v", body, subject, err)
	}
	return ack.Sequence
}

// TestTheNoticeReadsStartAtTheReadFloorAndTellTheHoldersWhatTheyPassed plants a reader's cursor,
// then stores a notice of a role past it, and two seconds later the stream's newest message, and
// runs the expiry pass with a read floor one second back from that message. The notice lies below
// the floor: the server must receive no read of the reader's subjects from below the floor, and
// one read from the floor itself (with no read at all the check is UNKNOWN); the pass must count
// the stretch it passed unread under its reader, and tell the role's live holder that Dispatch did
// not read those notices. The control is a second role a live session holds that has no notice of
// either kind: its holder must be told nothing. Each row is one of the outbox's two readers.
func TestTheNoticeReadsStartAtTheReadFloorAndTellTheHoldersWhatTheyPassed(t *testing.T) {
	for _, row := range []struct {
		reader, cursor, line string
		subject              func(role string) string
	}{
		{reader: "expiry", cursor: "outbox_kept_expiry_cursor", line: "Dispatch did not read Envoy's expiry notices", subject: bus.KeptExpiredSubject},
		{reader: "given_up", cursor: "outbox_kept_given_up_cursor", line: "Dispatch did not read Envoy's given-up notices", subject: bus.KeptGivenUpSubject},
	} {
		t.Run(row.reader, func(t *testing.T) {
			ctx := context.Background()
			rig := newRoleRig(t)
			const role, holder, quiet, quietHolder = "floor-passed", "ses_floor_passed", "floor-quiet", "ses_floor_quiet"
			filter := row.subject(">")
			rig.claim(t, role, holder, session.SessionEntry{SelfSubscribed: true})
			rig.claim(t, quiet, quietHolder, session.SessionEntry{SelfSubscribed: true})
			cursor := storeOn(t, rig, givenUpFiller, "{}")
			streamID, err := rig.client.StreamID(ctx)
			if err != nil {
				t.Fatalf("read the stream's identity: %v", err)
			}
			if _, err := rig.database.Pool.Exec(ctx, fmt.Sprintf(`insert into %s (id, sequence, stream_id) values (true, $1, $2)`, row.cursor),
				int64(cursor), streamID); err != nil {
				t.Fatalf("plant the %s reader's cursor at %d: %v", row.reader, cursor, err)
			}
			below := storeOn(t, rig, row.subject(role), "a notice below the read floor")
			time.Sleep(2 * time.Second)
			above := storeOn(t, rig, givenUpFiller, "{}")
			const floorAge, floorBytes = time.Second, uint64(1) << 40
			read, err := rig.client.ReadFloorNow(ctx, streamfloor.Bounds{Window: floorAge, Bytes: floorBytes})
			floor := read.Seq
			if err != nil || floor <= below || floor > above {
				t.Fatalf("setup: the read floor is %+v (%v), want past the notice at %d and at or below the message at %d", read, err, below, above)
			}

			deps := rig.withIssueMessages(t, rig.deps())
			registry := metrics.New()
			deps.KeptNoticesUnread = registry.NewCounter("envoy_dispatch_outbox_kept_notices_unread_total", "Stretches a read of the listeners' notices passed unread")
			deps.keptFloorAge, deps.keptFloorBytes = floorAge, floorBytes
			tap := tapStoredReads(t, rig.conn)
			holding(t, deps).passKeptExpiries(ctx, unfenced{})

			reads := tap.next(t, filter)
			t.Logf("the server got these reads of %s: %+v (cursor %d, notice %d, floor %d)", filter, reads, cursor, below, floor)
			if len(reads) == 0 {
				t.Fatalf("UNKNOWN: the server got no read of %s, so whether one started below the floor %d is not known", filter, floor)
			}
			if early := slices.IndexFunc(reads, func(read storedRead) bool { return read.Seq < floor }); early >= 0 {
				t.Fatalf("the server got a read of %s from %d, below the read floor %d", filter, reads[early].Seq, floor)
			}
			if !slices.ContainsFunc(reads, func(read storedRead) bool { return read.Seq == floor }) {
				t.Fatalf("the server got no read of %s from the read floor %d, want the read past the stretch to start there", filter, floor)
			}
			if body := failureReasons(t, registry); !strings.Contains(body, fmt.Sprintf(`envoy_dispatch_outbox_kept_notices_unread_total{reader=%q} 1`, row.reader)) {
				t.Fatalf("/metrics body = %q, want one stretch counted unread by the %s reader", body, row.reader)
			}
			told := directSystemMessages(t, rig.database, "session:"+holder)
			if len(told) != 1 || !strings.Contains(told[0].body, row.line) {
				t.Fatalf("role %s's holder got %+v, want one message that says %q", role, told, row.line)
			}
			t.Logf("the message to role %s's holder:\n%s", role, told[0].body)
			if quietTold := directSystemMessages(t, rig.database, "session:"+quietHolder); len(quietTold) != 0 {
				t.Fatalf("role %s's holder got %+v, want nothing: the stream holds no notice of the role", quiet, quietTold)
			}
		})
	}
}

// TestANoticeCursorTheStreamNoLongerStandsAtIsReadAgainFromTheStart stores a notice and a later
// message, then plants the reader's cursor at that message under the stream's own identity, as a
// pass left it, and runs the expiry pass. A stream restored under the same identity numbers its
// messages again from below where the cursor stands, so a cursor past the stream's last sequence,
// one whose message is stored at another time than the cursor recorded, or one whose message the
// stream no longer holds though it lies at or past the stream's first sequence, must be read again
// from the stream's start: the server must receive a read of the reader's subjects from at or below
// the notice. The control row's cursor stands, with its message's own store time: no read may start
// at or below the cursor. With no read at all the check is UNKNOWN. Each reader has each row.
func TestANoticeCursorTheStreamNoLongerStandsAtIsReadAgainFromTheStart(t *testing.T) {
	for _, reader := range []struct {
		name, cursor string
		subject      func(role string) string
	}{
		{name: "expiry", cursor: "outbox_kept_expiry_cursor", subject: bus.KeptExpiredSubject},
		{name: "given_up", cursor: "outbox_kept_given_up_cursor", subject: bus.KeptGivenUpSubject},
	} {
		for _, row := range []struct {
			name   string
			past   uint64
			later  time.Duration
			gone   bool
			stands bool
		}{
			{name: "control: the cursor stands", stands: true},
			{name: "the cursor lies past the stream's last sequence", past: 100},
			{name: "the cursor's message is stored at another time", later: time.Second},
			{name: "the cursor's message is gone from within the stream", gone: true},
		} {
			t.Run(reader.name+"/"+row.name, func(t *testing.T) {
				ctx := context.Background()
				rig := newRoleRig(t)
				const role = "cursor-restored"
				filter := reader.subject(">")
				notice := storeOn(t, rig, reader.subject(role), "a notice the stream holds below the cursor")
				at := storeOn(t, rig, givenUpFiller, "{}")
				stored, err := rig.client.StoredMessageAt(ctx, at)
				if err != nil {
					t.Fatalf("read back the message at %d: %v", at, err)
				}
				streamID, err := rig.client.StreamID(ctx)
				if err != nil {
					t.Fatalf("read the stream's identity: %v", err)
				}
				cursor := at + row.past
				if _, err := rig.database.Pool.Exec(ctx, fmt.Sprintf(
					`insert into %s (id, sequence, stream_id, stands_sequence, stands_at) values (true, $1, $2, $1, $3)`, reader.cursor),
					int64(cursor), streamID, stored.Time.Add(row.later)); err != nil {
					t.Fatalf("plant the %s reader's cursor at %d: %v", reader.name, cursor, err)
				}
				if row.gone {
					storeOn(t, rig, givenUpFiller, "{}")
					if err := rig.client.JS().DeleteMsg(bus.Stream, at); err != nil {
						t.Fatalf("remove the message at %d: %v", at, err)
					}
				}
				tap := tapStoredReads(t, rig.conn)
				holding(t, rig.deps()).passKeptExpiries(ctx, unfenced{})

				reads := tap.next(t, filter)
				t.Logf("the server got these reads of %s: %+v (notice %d, cursor %d)", filter, reads, notice, cursor)
				if len(reads) == 0 {
					t.Fatalf("UNKNOWN: the server got no read of %s, so where the read started is not known", filter)
				}
				again := slices.ContainsFunc(reads, func(read storedRead) bool { return read.Seq <= notice })
				if row.stands && slices.ContainsFunc(reads, func(read storedRead) bool { return read.Seq <= at }) {
					t.Fatalf("with the cursor standing at %d the server got a read of %s from at or below it: %+v", at, filter, reads)
				}
				if !row.stands && !again {
					t.Fatalf("the server got no read of %s from at or below the notice at %d, want the %s reader's cursor set back to the stream's start", filter, notice, reader.name)
				}
			})
		}
	}
}

// TestAStretchPassedUnreadNotesEveryListedRoleWithoutAReadOfEach stores a notice for each of 40
// roles past a planted cursor, and two seconds later the stream's newest message, and runs the
// expiry pass with a read floor one second back from it. The pass runs in the outbox's serve loop,
// so it must note the stretch for every listed role from the stream's per-subject index alone: the
// server must receive no read of a subject's last message during the pass, the pass must take
// under 4 s, and each of the 40 roles must hold one note of the stretch. The control reads one
// subject's last message through the same client before the pass, and the tap must see it.
func TestAStretchPassedUnreadNotesEveryListedRoleWithoutAReadOfEach(t *testing.T) {
	for _, reader := range []struct {
		name, cursor, kind string
		subject            func(role string) string
	}{
		{name: "expiry", cursor: "outbox_kept_expiry_cursor", kind: kindExpiryUnread, subject: bus.KeptExpiredSubject},
		{name: "given_up", cursor: "outbox_kept_given_up_cursor", kind: kindGivenUpUnread, subject: bus.KeptGivenUpSubject},
	} {
		t.Run(reader.name, func(t *testing.T) {
			ctx := context.Background()
			rig := newRoleRig(t)
			const roles = 40
			cursor := storeOn(t, rig, givenUpFiller, "{}")
			streamID, err := rig.client.StreamID(ctx)
			if err != nil {
				t.Fatalf("read the stream's identity: %v", err)
			}
			if _, err := rig.database.Pool.Exec(ctx, fmt.Sprintf(`insert into %s (id, sequence, stream_id) values (true, $1, $2)`, reader.cursor),
				int64(cursor), streamID); err != nil {
				t.Fatalf("plant the %s reader's cursor at %d: %v", reader.name, cursor, err)
			}
			for i := range roles {
				storeOn(t, rig, reader.subject(fmt.Sprintf("passed-%d", i)), "a notice below the read floor")
			}
			time.Sleep(2 * time.Second)
			storeOn(t, rig, givenUpFiller, "{}")
			deps := rig.deps()
			deps.keptFloorAge, deps.keptFloorBytes = time.Second, uint64(1)<<40
			tap := tapStoredReads(t, rig.conn)

			if _, err := rig.client.LastStoredSequence(ctx, reader.subject("passed-0")); err != nil {
				t.Fatalf("control: read one subject's last message: %v", err)
			}
			if control := slices.DeleteFunc(tap.all(t), func(read storedRead) bool { return read.Last == "" }); len(control) != 1 {
				t.Fatalf("control: the tap saw %d reads of a subject's last message for the one the test made, want 1: %+v", len(control), control)
			}
			began := time.Now()
			holding(t, deps).passKeptExpiries(ctx, unfenced{})
			took := time.Since(began)
			last := slices.DeleteFunc(tap.all(t), func(read storedRead) bool { return read.Last == "" })
			var noted int
			if err := rig.database.Pool.QueryRow(ctx, `
				select count(distinct role) from outbox_role_given_up_notes where kind = $1 and role like 'passed-%'
			`, reader.kind).Scan(&noted); err != nil {
				t.Fatalf("count the noted roles: %v", err)
			}
			t.Logf("the pass took %v, sent %d reads of a subject's last message and noted %d roles", took, len(last), noted)
			if len(last) != 0 {
				t.Fatalf("the pass sent %d reads of a subject's last message (%+v), want none: the roles come from the per-subject index", len(last), last)
			}
			if took >= 4*time.Second {
				t.Fatalf("the pass took %v, want under 4s: it runs in the outbox's serve loop", took)
			}
			if noted != roles {
				t.Fatalf("the pass noted the stretch for %d roles, want all %d the stream lists", noted, roles)
			}
		})
	}
}
