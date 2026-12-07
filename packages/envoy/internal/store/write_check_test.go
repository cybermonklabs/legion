// A write whose standing rests on another bucket's record is checked once it landed (WriteCheck),
// and one its check refuses is written back at the revision it landed at: an unsubscribe's
// interest row (RemoveChecked) and a role claim's record (RoleClaimRequest.AfterWrite). These cases
// hold the undo, a write another writer landed over the refused one, and a check that passes.

package store

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"
)

// errCheckRefused is the refusal the checks of these cases answer.
var errCheckRefused = errors.New("the check refuses the write")

// refuse is a WriteCheck that refuses every write, after running between, a write of another
// writer that lands over the checked one first, where it is not nil.
func refuse(between func()) WriteCheck {
	return func(context.Context) error {
		if between != nil {
			between()
		}
		return errCheckRefused
	}
}

// bucketTopics is sessionID's interest row's topics as the bucket holds them, and false where it
// holds no row.
func bucketTopics(t *testing.T, reg *Registry, sessionID string) ([]string, bool) {
	t.Helper()
	item, _, err := reg.RefreshAt(context.Background(), sessionID)
	if errors.Is(err, natsgo.ErrKeyNotFound) {
		return nil, false
	}
	if err != nil {
		t.Fatalf("read %s's interest row from the bucket: %v", sessionID, err)
	}
	return item.Topics, true
}

// A deregistration and a removal of one topic, each refused by its check once its write landed,
// leave the session's row as they found it: the deregistration's row, written empty before its
// delete, gets its topics back, and the removal's the topic it took.
func TestARemovalItsCheckRefusesWritesTheRowBack(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	reg := openRegistry(t, conn)
	const sessionID = "ses_check_refuses_removal"
	topics := []string{"notifications.dispatch.issue.ACME.ACME-1.>", "notifications.dispatch.issue.ACME.ACME-2.>"}
	if _, err := reg.Upsert(Interest{SessionID: sessionID, MachineID: "example-host"}, topics); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	before, _ := bucketTopics(t, reg, sessionID)
	for _, removal := range []struct {
		what   string
		topics []string
	}{
		{what: "a deregistration", topics: nil},
		{what: "a removal of " + topics[0], topics: topics[:1]},
	} {
		if _, err := reg.RemoveChecked(context.Background(), sessionID, removal.topics, RoleReleaseAuthority{}, refuse(nil)); !errors.Is(err, errCheckRefused) {
			t.Fatalf("%s its check refused answered %v, want the check's refusal", removal.what, err)
		}
		after, found := bucketTopics(t, reg, sessionID)
		if !found || !slices.Equal(after, before) {
			t.Errorf("after %s its check refused %s's row holds %v (found %v), want %v as it stood", removal.what, sessionID, after, found, before)
		}
	}
}

// A refused removal whose row another writer wrote over before the write back keeps that writer's
// row: the write back is conditional on the revision the removal wrote.
func TestARefusedRemovalKeepsARowWrittenOverIt(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	reg := openRegistry(t, conn)
	const (
		sessionID = "ses_check_refuses_overwritten"
		theirs    = "notifications.dispatch.issue.ACME.ACME-9.>"
	)
	if _, err := reg.Upsert(Interest{SessionID: sessionID, MachineID: "example-host"}, []string{"notifications.dispatch.issue.ACME.ACME-1.>"}); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	overwrite := func() {
		if _, err := reg.Upsert(Interest{SessionID: sessionID, MachineID: "example-host-b"}, []string{theirs}); err != nil {
			t.Errorf("another writer's row of %s: %v", sessionID, err)
		}
	}
	if _, err := reg.RemoveChecked(context.Background(), sessionID, nil, RoleReleaseAuthority{}, refuse(overwrite)); !errors.Is(err, errCheckRefused) {
		t.Fatalf("a deregistration its check refused answered %v, want the check's refusal", err)
	}
	if after, found := bucketTopics(t, reg, sessionID); !found || !slices.Equal(after, []string{theirs}) {
		t.Errorf("after a refused deregistration %s's row holds %v (found %v), want the other writer's [%s]", sessionID, after, found, theirs)
	}
}

// A deregistration its check passes deletes the row it wrote empty.
func TestARemovalItsCheckPassesStands(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	reg := openRegistry(t, conn)
	const sessionID = "ses_check_passes_removal"
	if _, err := reg.Upsert(Interest{SessionID: sessionID, MachineID: "example-host"}, []string{"notifications.dispatch.issue.ACME.ACME-1.>"}); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	checked := 0
	pass := func(context.Context) error { checked++; return nil }
	if _, err := reg.RemoveChecked(context.Background(), sessionID, nil, RoleReleaseAuthority{}, pass); err != nil {
		t.Fatalf("a deregistration its check passed: %v", err)
	}
	if checked != 1 {
		t.Errorf("the deregistration ran its check %d times, want once", checked)
	}
	if after, found := bucketTopics(t, reg, sessionID); found {
		t.Errorf("after a deregistration its check passed %s's row holds %v, want no row", sessionID, after)
	}
}

// A role claim its check refuses once its write landed leaves the role's record as the claim found
// it, byte for byte, and takes the role's topic back off the claimant's row; a role no claim held
// is left with no claim.
func TestARoleClaimItsCheckRefusesWritesTheRecordBack(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	reg := openRegistry(t, conn)
	const (
		held      = "check-refuses-held-role"
		unheld    = "check-refuses-unheld-role"
		holder    = "ses_check_holder"
		claimant  = "ses_check_claimant"
		machineID = "example-host"
	)
	if _, err := reg.SetRole(holder, machineID, held, false); err != nil {
		t.Fatalf("seed %s's claim of %s: %v", holder, held, err)
	}
	if _, err := reg.Upsert(Interest{SessionID: claimant, MachineID: machineID}, []string{"notifications.dispatch.issue.ACME.ACME-1.>"}); err != nil {
		t.Fatalf("register %s: %v", claimant, err)
	}
	before, err := reg.roleKV.Legacy().Get(held)
	if err != nil {
		t.Fatalf("read %s's claim: %v", held, err)
	}
	for _, role := range []string{held, unheld} {
		_, err := reg.SetRoleWithPrevious(context.Background(), RoleClaimRequest{
			SessionID: claimant, MachineID: machineID, ClientInstanceID: roleClaimInstance, Role: role, AfterWrite: refuse(nil),
		})
		if !errors.Is(err, errCheckRefused) {
			t.Fatalf("a claim of %s its check refused answered %v, want the check's refusal", role, err)
		}
		if holdsTopic(t, reg, claimant, role) {
			t.Errorf("the refused claimant %s kept role %s's topic", claimant, role)
		}
	}
	after, err := reg.roleKV.Legacy().Get(held)
	if err != nil {
		t.Fatalf("read %s's claim after the refused claim: %v", held, err)
	}
	if !bytes.Equal(after.Value(), before.Value()) {
		t.Errorf("after the refused claim %s's claim reads %s, want %s as %s's claim wrote it", held, after.Value(), before.Value(), holder)
	}
	assertRoleHolder(t, reg, unheld, "")
}

// A refused role claim whose record another claim wrote over before the write back keeps that
// claim: the write back is conditional on the revision the refused claim wrote.
func TestARefusedRoleClaimKeepsAClaimWrittenOverIt(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	reg := openRegistry(t, conn)
	const (
		role      = "check-refuses-overwritten-role"
		claimant  = "ses_check_overwritten_claimant"
		winner    = "ses_check_overwritten_winner"
		machineID = "example-host"
	)
	overwrite := func() {
		if _, err := reg.SetRole(winner, machineID, role, false); err != nil {
			t.Errorf("the claim that lands over the refused one: %v", err)
		}
	}
	_, err := reg.SetRoleWithPrevious(context.Background(), RoleClaimRequest{
		SessionID: claimant, MachineID: machineID, ClientInstanceID: roleClaimInstance, Role: role, AfterWrite: refuse(overwrite),
	})
	if !errors.Is(err, errCheckRefused) {
		t.Fatalf("a claim of %s its check refused answered %v, want the check's refusal", role, err)
	}
	assertRoleHolder(t, reg, role, winner)
}
