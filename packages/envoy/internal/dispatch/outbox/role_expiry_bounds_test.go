package outbox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"testing"
	"time"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames/subjectnamestest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleresolution"
)

func TestTheExpiryThatRecordsAnEventUndeliveredSettlesItsEarlierOwedKeeps(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-bound-two-copies"
	outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
	event := expiredOnce(t, rig, outbox, role)
	outbox.passKeptExpiries(ctx, unfenced{})
	lane := keptLane(t, rig.client, role)
	if len(lane) != 2 {
		t.Fatalf("role %s's kept lane holds %d copies, want the copy kept again", role, len(lane))
	}
	taken := envelopeOf(t, lane[1])
	taken.DedupeKey = "agent.takeover.fedcba9876543210fedcba9876543210"
	if err := rig.client.PublishStoredAs(ctx, envoybustest.KeptRoleSubject(role), taken, "takeover-copy"); err != nil {
		t.Fatalf("store the takeover's copy: %v", err)
	}
	lane = keptLane(t, rig.client, role)
	expire(t, rig.client, role, lane[1])
	expire(t, rig.client, role, lane[2])

	outbox.passKeptExpiries(ctx, unfenced{})
	outbox.passKeptExpiries(ctx, unfenced{})

	if after := keptLane(t, rig.client, role); len(after) != 3 {
		t.Fatalf("role %s's kept lane holds %d copies, want the 3 it held when the event ended undelivered", role, len(after))
	}
	for _, row := range expiryRows(t, rig.database, event.ID, role) {
		if !row.settled {
			t.Fatalf("the expiry of attempt %d is still owed a keep after the event ended undelivered: %+v", row.attempt, row)
		}
	}
	if comments := undeliveredRecords(t, rig.database, "T-1"); len(comments) != 1 {
		t.Fatalf("T-1 holds the undelivered comments %+v, want one", comments)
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
	if cursor := keptNoticesAcked(t, rig.client); cursor != 0 {
		t.Fatalf("Dispatch's durable acknowledged the notices through %d after the other process's pass, want 0", cursor)
	}
	if lane := keptLane(t, rig.client, role); len(lane) != 1 {
		t.Fatalf("role %s's kept lane holds %d copies after the other process's pass, want 1", role, len(lane))
	}

	holder.passKeptExpiries(ctx, unfenced{})
	if lane := keptLane(t, rig.client, role); len(lane) != 2 {
		t.Fatalf("role %s's kept lane holds %d copies after the holder's pass, want the copy kept again", role, len(lane))
	}
	expire(t, rig.client, role, keptLane(t, rig.client, role)[1])
	holder.passKeptExpiries(ctx, unfenced{})
	expire(t, rig.client, role, keptLane(t, rig.client, role)[2])

	other.passKeptExpiries(ctx, unfenced{})
	if comments := undeliveredComments(t, rig.database); len(comments) != 0 {
		t.Fatalf("the process the hold does not name wrote %+v, want no comment", comments)
	}
	holder.passKeptExpiries(ctx, unfenced{})
	if comments := undeliveredRecords(t, rig.database, "T-1"); len(comments) != 1 {
		t.Fatalf("T-1 holds the undelivered comments %+v after the holder's pass, want one", comments)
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
// transaction that records the notice, and Dispatch's durable would deliver it again ahead of every
// role's later notices. A name of maxNoticedRoleBytes has each of its keeps handled, the last with
// its comment; a longer one is passed over; and either way the next role's notice is handled.
func TestANoticeOfARoleTooLongForItsRowsIsPassedOverAndHoldsNoOtherBack(t *testing.T) {
	for _, tc := range []struct {
		name    string
		bytes   int
		handled bool
	}{
		{"a name at the bound", maxNoticedRoleBytes, true},
		{"a name a byte past it", maxNoticedRoleBytes + 1, false},
		{"a name whose subject is the longest published_destinations takes", model.MaxRecordedSubjectBytes - len(subjectnamestest.RoleTopic("")), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			rig := newRoleRig(t)
			role := incompressibleRole(t, tc.bytes)
			rig.claimRegisteredAt(t, role, "ses_long_role_gone", roleresolution.GoneHorizon+time.Minute)
			event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
			outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
			outbox.scan(ctx, unfenced{})
			if tc.handled {
				expireUpTo(t, rig, outbox, unfenced{}, role, event.ID, maxRoleKeeps)
				if comments := undeliveredComments(t, rig.database); len(comments) != 1 {
					t.Errorf("the role's last expiry wrote %d comments, want one", len(comments))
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
			kept := keepDelivery(t, rig, role, post)
			queued := roleAttempt{
				attempt: 1, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, kept).EventID,
				state: model.DeliveryStateQueued, failure: sqlNull,
			}
			seedRoleAttempts(t, rig.database, post, role, queued)
			outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
			expire(t, rig.client, role, kept)
			passExpiries(t, outbox)
			if attempts := roleAttempts(t, rig.database, post); len(attempts) != 1 || attempts[0].state != model.DeliveryStateQueued {
				t.Errorf("the attempts read %+v, want the one still queued, its notice passed over", attempts)
			}
			requireNextNoticeHandled(t, rig, outbox)
		})
	}
}

// A given-up notice's row keys its role's name too (outbox_role_given_up_notes), and a drain gives
// up stretches of any role's kept lane, whose name no route bounds. A name of maxNoticedRoleBytes
// has its stretch recorded; a longer one is passed over and acknowledged, where a row too long for
// its key would fail the pass and give the notice back to Dispatch's durable ahead of every later
// notice; and either way the next role's notice of the same stretch is recorded.
func TestAGivenUpNoticeOfARoleTooLongForItsRowsIsPassedOverAndHoldsNoOtherBack(t *testing.T) {
	for _, tc := range []struct {
		name     string
		bytes    int
		recorded bool
	}{
		{"a name at the bound", maxNoticedRoleBytes, true},
		{"a name a byte past it", maxNoticedRoleBytes + 1, false},
		{"a name of 3,000 bytes, as long as a route keeps a lane for", 3000, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newRoleRig(t)
			outbox := holding(t, rig.deps())
			role := incompressibleRole(t, tc.bytes)
			stretch := storeGivenUp(t, rig, role, "", bus.KeptGivenUpMissing).notice
			passExpiries(t, outbox)
			want := 0
			if tc.recorded {
				want = 1
			}
			if got := recordedNotes(t, rig)[givenUpKey{role: role, from: stretch.From, through: stretch.Through}]; got != want {
				t.Errorf("the notice of the role of %d bytes recorded its stretch %d times, want %d", tc.bytes, got, want)
			}

			next := stretch
			next.Role = "the-next-role"
			if err := rig.client.PublishKeptLaneGivenUp(context.Background(), next); err != nil {
				t.Fatalf("store the next role's given-up notice: %v", err)
			}
			passExpiries(t, outbox)
			if got := recordedNotes(t, rig)[givenUpKey{role: next.Role, from: next.From, through: next.Through}]; got != 1 {
				t.Errorf("the next role's notice recorded its stretch %d times, want once", got)
			}
			keptNoticesSettled(t, rig.client)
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
	kept := keepDelivery(t, rig, role, post)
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
