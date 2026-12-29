package outbox

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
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
