package outbox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"testing"
	"time"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames/subjectnamestest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleresolution"
)

func TestAnEventEndsOnceForAllItsCopies(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-bound-three-copies"
	outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
	event := expiredOnce(t, rig, outbox, role)
	owedExpiry(t, rig.database, event.ID, role, 1, 999991, nil)
	taken := envelopeOf(t, keptLane(t, rig.client, role)[0])
	taken.DedupeKey = "agent.takeover.fedcba9876543210fedcba9876543210"
	if err := rig.client.PublishStoredAs(ctx, envoybustest.KeptRoleSubject(role), taken, "takeover-copy"); err != nil {
		t.Fatalf("store the takeover's copy: %v", err)
	}
	lane := keptLane(t, rig.client, role)
	expire(t, rig.client, role, lane[1])

	outbox.passKeptExpiries(ctx, unfenced{})
	outbox.passKeptExpiries(ctx, unfenced{})

	if after := keptLane(t, rig.client, role); len(after) != 2 {
		t.Errorf("role %s's kept lane holds %d copies, want the 2 it held before", role, len(after))
	}
	rows := expiryRows(t, rig.database, event.ID, role)
	for _, row := range rows {
		if !row.settled {
			t.Errorf("the copy that an older build meant to keep again is still owed after the event ended: %+v", row)
		}
	}
	if len(rows) != 2 {
		t.Errorf("the outbox recorded %+v, want the older build's copy and the notice that ended the event", rows)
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
	if cursor := expiryCursor(t, rig.database); cursor != 0 {
		t.Fatalf("the expiry cursor is %d after the other process's pass, want 0", cursor)
	}
	if comments := undeliveredComments(t, rig.database); len(comments) != 0 {
		t.Fatalf("the process the hold does not name wrote %+v, want no comment", comments)
	}

	holder.passKeptExpiries(ctx, unfenced{})
	if comments := undeliveredRecords(t, rig.database, "T-1"); len(comments) != 1 {
		t.Fatalf("T-1 holds the undelivered comments %+v after the holder's pass, want one", comments)
	}
}

func incompressibleRole(t *testing.T, length int) string {
	t.Helper()
	raw := make([]byte, (length+1)/2)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(raw)[:length]
}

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
				expireCopy(t, rig, outbox, unfenced{}, role, event.ID)
				if comments := undeliveredComments(t, rig.database); len(comments) != 1 {
					t.Errorf("the role's expiry wrote %d comments, want one", len(comments))
				}
			} else {
				expire(t, rig.client, role, newestCopyOf(t, rig, role, event.ID))
				passExpiries(t, outbox)
				if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 0 {
					t.Errorf("the notice recorded the expiries %+v, want it passed over", rows)
				}
				if lane := keptLane(t, rig.client, role); len(lane) != 1 {
					t.Errorf("the role's lane holds %d copies, want the one that expired", len(lane))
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
