package outbox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestTheExpiryThatRecordsAnEventUndeliveredSettlesItsEarlierOwedKeeps(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-bound-two-copies"
	outbox := holding(t, rig.deps())
	event := expiredOnce(t, rig, outbox, role)
	outbox.passKeptExpiries(ctx, unfenced{})
	lane := keptLane(t, rig.client, role)
	if len(lane) != 2 {
		t.Fatalf("role %s's kept lane holds %d copies, want the copy kept again", role, len(lane))
	}
	taken := envelopeOf(t, lane[1])
	taken.DedupeKey = "agent.takeover.fedcba9876543210fedcba9876543210"
	if err := rig.client.PublishStoredAs(ctx, bus.KeptRoleSubject(role), taken, "takeover-copy"); err != nil {
		t.Fatalf("store the takeover's copy: %v", err)
	}
	lane = keptLane(t, rig.client, role)
	expire(t, rig.client, role, lane[1])
	expire(t, rig.client, role, lane[2])

	outbox.passKeptExpiries(ctx, unfenced{})
	outbox.passKeptExpiries(ctx, unfenced{})

	if after := keptLane(t, rig.client, role); len(after) != 3 {
		t.Fatalf("role %s's kept lane holds %d copies, want the 3 it held when the event was recorded undelivered", role, len(after))
	}
	for _, row := range expiryRows(t, rig.database, event.ID, role) {
		if !row.settled {
			t.Fatalf("the expiry of attempt %d is still owed a keep after the event was recorded undelivered: %+v", row.attempt, row)
		}
	}
	if records := undeliveredRecords(t, rig.database, "T-1"); len(records) != 1 {
		t.Fatalf("T-1 holds %d role.undelivered events, want one", len(records))
	}
}

func TestAWindowOfManyEventsMakesOneMessageTheBodyCheckTakes(t *testing.T) {
	window := undeliveredWindow{issueKey: "T-1", role: "busy-role", openedAt: fixtureTime}
	for event := range 1000 {
		window.notes = append(window.notes, undeliveredNote{
			eventID: int64(100000 + event), eventType: "message.created", keeps: maxRoleKeeps, reason: model.RoleUndeliveredExpired,
			itemRef: "dispatch://T-1/message/" + uuid.NewString(),
		})
	}
	body := undeliveredMessage(window)
	if err := itemblocks.Check("body", body); err != nil {
		t.Fatalf("the message of a window of 1000 events is refused by the body check: %v", err)
	}
	for _, note := range window.notes {
		if !strings.Contains(body, fmt.Sprintf("event %d (", note.eventID)) {
			t.Fatalf("the message does not name event %d", note.eventID)
		}
	}
}

func TestAWindowPostedAgainAfterItsMarkWasLostHoldsOneMessage(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "undelivered-mark-lost"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
	outbox.scan(ctx, unfenced{})
	expireToTheBound(t, rig, outbox, role, event.ID)
	endWindows(t, rig.database, role)
	outbox.passKeptExpiries(ctx, unfenced{})
	if posted := systemMessages(t, rig.database, "T-1"); len(posted) != 1 {
		t.Fatalf("T-1 holds %d system messages once the window ended, want one", len(posted))
	}
	if _, err := rig.database.Pool.Exec(ctx, `
		update outbox_role_undelivered_notes set posted_at = null, message_id = null where role = $1
	`, role); err != nil {
		t.Fatalf("undo the window's mark: %v", err)
	}

	outbox.passKeptExpiries(ctx, unfenced{})

	if posted := systemMessages(t, rig.database, "T-1"); len(posted) != 1 {
		t.Fatalf("T-1 holds %d system messages after the window was posted again, want the one", len(posted))
	}
	var unposted int
	if err := rig.database.Pool.QueryRow(ctx, `
		select count(*) from outbox_role_undelivered_notes where role = $1 and posted_at is null
	`, role).Scan(&unposted); err != nil || unposted != 0 {
		t.Fatalf("%d notes of the window are unposted after the second post (%v), want none", unposted, err)
	}
}

func TestAnOutboxTheHoldDoesNotNameWritesNothingOfTheExpiries(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-not-the-holder"
	deps := rig.withIssueMessages(t, rig.deps())
	holder := holding(t, deps)
	other := New(deps)
	event := expiredOnce(t, rig, holder, role)

	other.passKeptExpiries(ctx, unfenced{})

	if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 0 {
		t.Fatalf("the process the hold does not name recorded %+v, want nothing", rows)
	}
	if cursor := expiryCursor(t, rig.database); cursor != 0 {
		t.Fatalf("the expiry cursor is %d after the other process's pass, want 0", cursor)
	}
	if lane := keptLane(t, rig.client, role); len(lane) != 1 {
		t.Fatalf("role %s's kept lane holds %d copies after the other process's pass, want 1", role, len(lane))
	}

	holder.passKeptExpiries(ctx, unfenced{})
	if lane := keptLane(t, rig.client, role); len(lane) != 2 {
		t.Fatalf("role %s's kept lane holds %d copies after the holder's pass, want the copy kept again", role, len(lane))
	}
	if _, err := rig.database.Pool.Exec(ctx, `update outbox_role_copy_expiries set next_attempt_at = null`); err != nil {
		t.Fatal(err)
	}
	expire(t, rig.client, role, keptLane(t, rig.client, role)[1])
	holder.passKeptExpiries(ctx, unfenced{})
	expire(t, rig.client, role, keptLane(t, rig.client, role)[2])
	holder.passKeptExpiries(ctx, unfenced{})
	endWindows(t, rig.database, role)
	other.passKeptExpiries(ctx, unfenced{})
	if posted := systemMessages(t, rig.database, "T-1"); len(posted) != 0 {
		t.Fatalf("the process the hold does not name posted %d messages, want none", len(posted))
	}
	holder.passKeptExpiries(ctx, unfenced{})
	if posted := systemMessages(t, rig.database, "T-1"); len(posted) != 1 {
		t.Fatalf("T-1 holds %d system messages after the holder's pass, want one", len(posted))
	}
}

// incompressibleRole is a role's name of length bytes that Postgres stores no shorter, so an index
// entry that holds it takes them all.
func incompressibleRole(t *testing.T, length int) string {
	t.Helper()
	raw := make([]byte, (length+1)/2)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(raw)[:length]
}

// A notice's rows key its role's name, and a name too long for one of those keys would fail the
// transaction that moves the notices' cursor, which stops every role's notices behind it. A name of
// maxNoticedRoleBytes has each of its keeps handled, the last with its note, on an issue whose key
// is as long as the notes' key makes room for in practice; a longer one is passed over; and either
// way the next role's notice is handled.
func TestANoticeOfARoleTooLongForItsRowsIsPassedOverAndHoldsNoOtherBack(t *testing.T) {
	const issue = "TT-1234567890"
	for _, tc := range []struct {
		name    string
		bytes   int
		handled bool
	}{
		{"a name at the bound", maxNoticedRoleBytes, true},
		{"a name a byte past it", maxNoticedRoleBytes + 1, false},
		{"a name whose subject is the longest published_destinations takes", model.MaxRoleSubjectBytes - len(contracts.RoleTopicPrefix), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			rig := newRoleRig(t)
			role := incompressibleRole(t, tc.bytes)
			event := rig.routedEvent(t, issue, role, model.Actor{Kind: "user", ID: "alice"})
			outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
			outbox.scan(ctx, unfenced{})
			if tc.handled {
				expireToTheBound(t, rig, outbox, role, event.ID)
				var notes int
				if err := rig.database.Pool.QueryRow(ctx, `select count(*) from outbox_role_undelivered_notes where role = $1`, role).Scan(&notes); err != nil {
					t.Fatalf("count the role's notes: %v", err)
				}
				if notes != 1 {
					t.Errorf("the role's last expiry wrote %d notes, want one", notes)
				}
			} else {
				expire(t, rig.client, role, newestCopyOf(t, rig, role, event.ID))
				passExpiries(t, outbox)
				if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 0 {
					t.Errorf("the notice recorded the expiries %+v, want it passed over", rows)
				}
				if lane := keptLane(t, rig.client, role); len(lane) != 1 {
					t.Errorf("the role's lane holds %d copies, want the one that expired and none kept again", len(lane))
				}
			}
			requireNextNoticeHandled(t, rig, outbox)
		})
	}

	for _, kind := range keptDeliveryKinds {
		t.Run("a "+kind.post+" to a longer name", func(t *testing.T) {
			rig := newRoleRig(t)
			role := incompressibleRole(t, 2640)
			seedIssue(t, rig.database, "T-1", nil)
			post := seedRolePost(t, rig.database, kind.post, role)
			kept := keepDelivery(t, rig.client, role, post)
			queued := roleAttempt{
				attempt: 1, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, kept).EventID,
				state: model.DeliveryStateQueued, failure: sqlNull,
			}
			seedRoleAttempts(t, rig.database, post, role, queued)
			outbox := holding(t, rig.deps())
			expire(t, rig.client, role, kept)
			passExpiries(t, outbox)
			if attempts := roleAttempts(t, rig.database, post); len(attempts) != 1 || attempts[0].state != model.DeliveryStateQueued {
				t.Errorf("the attempts read %+v, want the one still queued, its notice passed over", attempts)
			}
			requireNextNoticeHandled(t, rig, outbox)
		})
	}
}

// requireNextNoticeHandled keeps a mention for a role of an ordinary name, expires its copy and
// holds the next pass to settling it.
func requireNextNoticeHandled(t *testing.T, rig *roleRig, outbox *Outbox) {
	t.Helper()
	const role = "the-next-role"
	var issue string
	if err := rig.database.Pool.QueryRow(t.Context(), `select key from issues limit 1`).Scan(&issue); err != nil {
		t.Fatalf("read the rig's issue: %v", err)
	}
	post := listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment,
		ID: seedComment(t, rig.database, issue, model.Actor{Kind: "user", ID: "alice"}, "For the next role.", nil)}
	kept := keepDelivery(t, rig.client, role, post)
	seedRoleAttempts(t, rig.database, post, role, roleAttempt{
		attempt: 1, delivery: "aside", session: keptDeliveryKinds[0].unpinned, envelope: envelopeOf(t, kept).EventID,
		state: model.DeliveryStateQueued, failure: sqlNull,
	})
	expire(t, rig.client, role, kept)
	passExpiries(t, outbox)
	if attempts := roleAttempts(t, rig.database, post); len(attempts) != 1 || attempts[0].state != model.DeliveryStateFailed {
		t.Errorf("the next role's attempts read %+v, want the one its notice settled failed", attempts)
	}
}
