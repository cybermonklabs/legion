package store

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestUpsertPlannedPreservesItsPreliminaryReadErrorAndWritesNothing(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	reg := openRegistry(t, conn)

	const (
		sessionID = "ses_upsert_planned_read_error"
		initial   = "notifications.dispatch.issue.KEY-1.>"
		added     = "notifications.dispatch.issue.KEY-2.>"
	)
	own := contracts.LegacyAgentSubject(sessionID)
	live := t.Context()

	seedPlan, err := reg.PlanInterest(live, sessionID, []string{own, initial})
	if err != nil {
		t.Fatalf("plan the initial registration: %v", err)
	}
	seeded, _, err := reg.UpsertPlanned(live, Interest{SessionID: sessionID, MachineID: "m1", Dir: "/work/seed"}, seedPlan, nil)
	if err != nil {
		t.Fatalf("seed the stored interest: %v", err)
	}

	before, beforeRev, err := reg.RefreshAt(live, sessionID)
	if err != nil {
		t.Fatalf("read seeded interest: %v", err)
	}
	if beforeRev == 0 {
		t.Fatalf("seeded interest revision = 0, want nonzero")
	}
	if !slices.Equal(before.Topics, seeded.Topics) {
		t.Fatalf("seeded stored topics = %v, want %v", before.Topics, seeded.Topics)
	}

	plan, err := reg.PlanInterest(live, sessionID, []string{own, added})
	if err != nil {
		t.Fatalf("plan the update: %v", err)
	}
	if plan.Revision != beforeRev {
		t.Fatalf("plan.Revision = %d, want seeded revision %d", plan.Revision, beforeRev)
	}
	if !slices.Contains(plan.Topics, added) {
		t.Fatalf("planned topics = %v, want new topic %s", plan.Topics, added)
	}

	canceled, cancel := context.WithCancel(live)
	cancel()

	_, _, err = reg.UpsertPlanned(canceled, Interest{SessionID: sessionID, MachineID: "m2", Dir: "/work/updated"}, plan, nil)
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrInterestPlanConflict) {
		t.Fatalf("UpsertPlanned answered %v after its preliminary read failed, want context.Canceled and not ErrInterestPlanConflict", err)
	}

	after, afterRev, err := reg.RefreshAt(live, sessionID)
	if err != nil {
		t.Fatalf("read stored interest after failed UpsertPlanned: %v", err)
	}
	if afterRev != beforeRev || !reflect.DeepEqual(after, before) {
		t.Fatalf("stored interest after failed UpsertPlanned = %+v at revision %d, want unchanged %+v at revision %d", after, afterRev, before, beforeRev)
	}
}

func requireRowWithNoTopics(t *testing.T, kv natsgo.KeyValue, sessionID, machineID, after string) {
	t.Helper()
	entry, err := kv.Get(sessionID)
	if err != nil {
		t.Fatalf("after %s the bucket's read of %s answered %v, want the session's row with no topics", after, sessionID, err)
	}
	var row struct {
		SessionID string          `json:"session_id"`
		MachineID string          `json:"machine_id"`
		Topics    json.RawMessage `json:"topics"`
		Stopped   bool            `json:"stopped"`
	}
	if err := json.Unmarshal(entry.Value(), &row); err != nil {
		t.Fatalf("after %s %s's key holds %q, want a row: %v", after, sessionID, entry.Value(), err)
	}
	if row.SessionID != sessionID || row.MachineID != machineID || string(row.Topics) != "[]" || row.Stopped {
		t.Fatalf("after %s %s's key holds %s, want the session's row on %s with topics []", after, sessionID, entry.Value(), machineID)
	}
}

// A removal that takes the last topic of a session's row stores the row with no topics rather than
// deleting it: an unsubscribe of the last topic, an unsubscribe naming every topic, a
// deregistration, and a role claim that takes the former holder's last topic, its role's lane.
// The row a bucket read answers is the session's, with no topics, so a reader that finds a row
// absent while its session stands can take that absence for a lost row.
func TestARemovalThatEmptiesARowStoresTheRowWithNoTopics(t *testing.T) {
	t.Parallel()
	const (
		machine = "m1"
		role    = "reviewer"
		first   = "notifications.dispatch.issue.EMPTY-1.>"
		second  = "notifications.dispatch.issue.EMPTY-2.>"
	)
	subscribe := func(t *testing.T, reg *Registry, sessionID string, topics ...string) {
		t.Helper()
		if _, err := reg.Upsert(Interest{SessionID: sessionID, MachineID: machine}, topics); err != nil {
			t.Fatalf("subscribe %s to %v: %v", sessionID, topics, err)
		}
	}
	for _, tc := range []struct {
		name  string
		empty func(t *testing.T, reg *Registry, sessionID string)
	}{
		{"an unsubscribe of the last topic", func(t *testing.T, reg *Registry, sessionID string) {
			subscribe(t, reg, sessionID, first, second)
			for _, topic := range []string{first, second} {
				if _, err := reg.Remove(t.Context(), sessionID, []string{topic}, RoleReleaseAuthority{}, nil); err != nil {
					t.Fatalf("unsubscribe %s from %s: %v", sessionID, topic, err)
				}
			}
		}},
		{"an unsubscribe naming every topic", func(t *testing.T, reg *Registry, sessionID string) {
			subscribe(t, reg, sessionID, first, second)
			if _, err := reg.Remove(t.Context(), sessionID, []string{first, second}, RoleReleaseAuthority{}, nil); err != nil {
				t.Fatalf("unsubscribe %s from every topic: %v", sessionID, err)
			}
		}},
		{"a deregistration", func(t *testing.T, reg *Registry, sessionID string) {
			subscribe(t, reg, sessionID, first, second)
			if _, err := reg.Remove(t.Context(), sessionID, nil, RoleReleaseAuthority{Force: true}, nil); err != nil {
				t.Fatalf("deregister %s: %v", sessionID, err)
			}
		}},
		{"a role claim taking the former holder's last topic", func(t *testing.T, reg *Registry, sessionID string) {
			subscribe(t, reg, sessionID, contracts.RoleTopicPrefix+role)
			claimRoleAs(t, reg, sessionID, machine, role, roleClaimInstance)
			assertInterestTopicsForSession(t, reg, sessionID, contracts.RoleTopicPrefix+role)
			passHolderEpoch(t, reg, role)
			if _, _, err := reg.SetRole("ses_successor", machine, role, false); err != nil {
				t.Fatalf("ses_successor claims %s from %s: %v", role, sessionID, err)
			}
			assertRoleHolder(t, reg, role, "ses_successor")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			conn, cleanup := connectNATS(t)
			t.Cleanup(cleanup)
			reg, kv := coldRegistry(t, conn)
			const sessionID = "ses_emptied"
			tc.empty(t, reg, sessionID)
			requireRowWithNoTopics(t, kv, sessionID, machine, tc.name)
			row, _, err := reg.RefreshAt(t.Context(), sessionID)
			if err != nil || row.SessionID != sessionID || len(row.Topics) != 0 {
				t.Fatalf("after %s a bucket read of %s answered %+v, %v; want its row with no topics", tc.name, sessionID, row, err)
			}
		})
	}
}

// A removal from a session whose key holds no row stores none, whether the key never held one or
// a delete ended the row it held: an unsubscribe and a deregistration alike answer nothing removed
// and no error, and the key still holds no row.
func TestARemovalFromASessionWithNoRowStoresNone(t *testing.T) {
	t.Parallel()
	const topic = "notifications.dispatch.issue.NONE-1.>"
	removals := map[string][]string{"an unsubscribe": {topic}, "a deregistration": nil}
	for _, key := range []string{"never stored", "deleted"} {
		for removal, topics := range removals {
			t.Run(key+"/"+removal, func(t *testing.T) {
				t.Parallel()
				conn, cleanup := connectNATS(t)
				t.Cleanup(cleanup)
				reg, kv := coldRegistry(t, conn)
				const sessionID = "ses_no_row"
				if key == "deleted" {
					putInterest(t, kv, Interest{SessionID: sessionID, MachineID: "m1", Topics: []string{topic}}, reg.now)
					if err := kv.Delete(sessionID); err != nil {
						t.Fatalf("delete %s's row: %v", sessionID, err)
					}
				}
				removed, err := reg.Remove(t.Context(), sessionID, topics, RoleReleaseAuthority{Force: true}, nil)
				if err != nil || removed.Removed != nil || removed.Superseded != nil {
					t.Fatalf("%s of %s, whose key is %s, answered %v, %v; want nothing removed and no error", removal, sessionID, key, removed, err)
				}
				if entry, err := kv.Get(sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) {
					t.Fatalf("after %s the bucket's read of %s answered %v, %v; want no row", removal, sessionID, entry, err)
				}
			})
		}
	}
}

type failingRowReads struct {
	*countedKeyValue
	leader bus.KeyValue
}

func (kv failingRowReads) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	if kv.failGets.Load() {
		return nil, errClaimReadFailed
	}
	return kv.leader.NewestFromLeader(ctx, key)
}

// An unsubscribe that names its topics and carries an interest order judges that order on a read
// of its session's row from the bucket stream's leader before it releases any role claim, so a
// read that fails stops it with that read's failure and the claim it names stands, not handed
// back. Control: with the read answering, the same unsubscribe above the order the row stores
// frees the claim.
func TestAnOrderedUnsubscribeWhoseRowReadFailsFreesNoClaim(t *testing.T) {
	t.Parallel()
	const (
		role   = "held-unsubscribe-role"
		holder = "ses_unsubscribe_held_on_failed_read"
	)
	lane := contracts.RoleTopicPrefix + role
	for _, tc := range []struct {
		name  string
		fails bool
		order uint64
	}{
		{name: "the row read fails, at order 4 below the row's 5", fails: true, order: 4},
		{name: "control: the row read answers, at order 6 above the row's 5", order: 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newRepairRig(t, nil)
			if _, err := rig.reg.Upsert(Interest{SessionID: holder, MachineID: "m1", InterestOrder: 5}, []string{releaseKeptTopic}); err != nil {
				t.Fatalf("register %s at order 5: %v", holder, err)
			}
			claimRoleAs(t, rig.reg, holder, "m1", role, roleClaimInstance)
			claimed := storedRoleClaim(t, rig.reg, role)
			interests := &countedKeyValue{KeyValue: rig.reg.watcher.KV().Legacy()}
			useKV(t, rig.reg, failingRowReads{countedKeyValue: interests, leader: rig.reg.watcher.KV()})
			interests.failGets.Store(tc.fails)

			_, err := rig.reg.RemoveOrdered(t.Context(), holder, []string{lane}, tc.order, releasedByItsProcess, nil)
			interests.failGets.Store(false)
			stored := storedRoleClaim(t, rig.reg, role)
			if !tc.fails {
				if err != nil || stored.Revision != 0 {
					t.Fatalf("with the row read answering, the unsubscribe of %s at order %d answered %v and left the claim %+v; want no error and the claim released", lane, tc.order, err, stored)
				}
				assertInterestTopicsForSession(t, rig.reg, holder, releaseKeptTopic)
				return
			}
			if !errors.Is(err, errClaimReadFailed) || !reflect.DeepEqual(stored, claimed) {
				t.Fatalf("the unsubscribe of %s at order %d whose read of %s's row failed answered %v and left the claim %+v; want the read's failure (%v) and the claim as it stood, %+v",
					lane, tc.order, holder, err, stored, errClaimReadFailed, claimed)
			}
			assertInterestTopicsForSession(t, rig.reg, holder, releaseKeptTopic, lane)
		})
	}
}

// An unsubscribe that names a role's lane and carries an interest order judges that order on a
// read of its session's row from the bucket stream's leader before it releases any role claim. A
// copy one write behind the leader, whose direct get answers the row from before a newer subscribe
// raised its order, does not let an unsubscribe below the leader's order free the claim. Controls:
// through a current copy the same unsubscribe frees no claim, and through the copy behind an
// unsubscribe above the leader's order frees it.
func TestAStaleUnsubscribeFreesNoClaimThroughACopyOneWriteBehindTheLeader(t *testing.T) {
	t.Parallel()
	const (
		role   = "copy-behind-unsubscribe-role"
		holder = "ses_unsubscribe_through_a_copy_behind"
	)
	lane := contracts.RoleTopicPrefix + role
	orderOf := func(t *testing.T, entry natsgo.KeyValueEntry) uint64 {
		t.Helper()
		var row struct {
			InterestOrder uint64 `json:"interest_order"`
		}
		if err := json.Unmarshal(entry.Value(), &row); err != nil {
			t.Fatalf("decode %s's row at revision %d: %v", holder, entry.Revision(), err)
		}
		return row.InterestOrder
	}
	for _, tc := range []struct {
		name    string
		current bool
		order   uint64
		frees   bool
	}{
		{name: "a copy one write behind answers order 5 while the leader holds 7, at order 6", order: 6},
		{name: "control: a current copy answers the leader's 7, at order 6", current: true, order: 6},
		{name: "control: a copy one write behind answers order 5, at order 8 above the leader's 7", order: 8, frees: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newRepairRig(t, nil)
			if _, err := rig.reg.Upsert(Interest{SessionID: holder, MachineID: "m1", InterestOrder: 5}, []string{releaseKeptTopic}); err != nil {
				t.Fatalf("register %s at order 5: %v", holder, err)
			}
			claimRoleAs(t, rig.reg, holder, "m1", role, roleClaimInstance)
			behind, err := rig.interests.Get(holder)
			if err != nil || orderOf(t, behind) != 5 {
				t.Fatalf("read %s's row after the claim = %v (%v), want it at order 5", holder, behind, err)
			}
			if _, err := rig.reg.Upsert(Interest{SessionID: holder, MachineID: "m1", InterestOrder: 7}, []string{releaseKeptTopic, lane}); err != nil {
				t.Fatalf("subscribe %s again at order 7: %v", holder, err)
			}
			latest, err := rig.interests.Get(holder)
			if err != nil || latest.Revision() <= behind.Revision() || orderOf(t, latest) != 7 {
				t.Fatalf("read %s's latest row = %v (%v), want it at order 7 at a revision past %d", holder, latest, err, behind.Revision())
			}
			assertInterestTopicsForSession(t, rig.reg, holder, releaseKeptTopic, lane)
			answered := behind
			if tc.current {
				answered = latest
			}
			useKV(t, rig.reg, interestCopyBehindKV{KeyValue: rig.reg.watcher.KV().Legacy(), key: holder, older: answered})
			if read, err := rig.reg.watcher.KV().Get(holder); err != nil || read.Revision() != answered.Revision() {
				t.Fatalf("a direct get of %s through the copy = %v (%v), want revision %d: the copy is not as the row needs it", holder, read, err, answered.Revision())
			}
			claimed := storedRoleClaim(t, rig.reg, role)

			_, err = rig.reg.RemoveOrdered(t.Context(), holder, []string{lane}, tc.order, releasedByItsProcess, nil)
			stored := storedRoleClaim(t, rig.reg, role)
			if tc.frees {
				if err != nil || stored.Revision != 0 {
					t.Fatalf("the unsubscribe of %s at order %d answered %v and left the claim %+v; want no error and the claim released", lane, tc.order, err, stored)
				}
				assertInterestTopicsForSession(t, rig.reg, holder, releaseKeptTopic)
				return
			}
			var superseded *InterestOrderSuperseded
			if !errors.As(err, &superseded) || superseded.Stored != 7 || !reflect.DeepEqual(stored, claimed) {
				t.Fatalf("the unsubscribe of %s at order %d, below the leader's 7, answered %v and left the claim %+v; want the refusal at stored order 7 and the claim as it stood, %+v",
					lane, tc.order, err, stored, claimed)
			}
			assertInterestTopicsForSession(t, rig.reg, holder, releaseKeptTopic, lane)
		})
	}
}

func rowWithASupersededLane(t *testing.T, reg *Registry, holder, role string, order uint64, topics ...string) RoleReleaseAuthority {
	t.Helper()
	if _, err := reg.Upsert(Interest{SessionID: holder, MachineID: "m1", InterestOrder: order}, topics); err != nil {
		t.Fatalf("register %s at order %d: %v", holder, order, err)
	}
	claimRoleAs(t, reg, holder, "m1", role, roleClaimInstance)
	lost := storedRoleClaim(t, reg, role)
	claimRoleAs(t, reg, "ses_held_the_role_between", "m1", role, roleClaimSecondInstance)
	claimRoleAs(t, reg, holder, "m1", role, roleClaimInstance)
	return RoleReleaseAuthority{ClientInstanceID: roleClaimInstance, Stated: NewHolderStatement(HolderEpochs{role: lost.HolderEpoch()}, nil)}
}

// A numbered removal that takes no topic off its session's row still stores its interest order, in
// one compare-and-swap that raises the row's order and keeps its topics: a hand-back of a held
// role's lane, which keeps the lane, and a deregistration of a row whose one topic is the lane of a
// role whose claim the deregistration states an earlier holder epoch of, so the lane stays.
// Control: the same hand-back with no order writes nothing.
func TestANumberedRemovalThatTakesNoTopicStoresItsOrder(t *testing.T) {
	t.Parallel()
	const (
		role   = "no-op-removal-role"
		holder = "ses_no_op_numbered_removal"
	)
	lane := contracts.RoleTopicPrefix + role
	handBack := func(t *testing.T, reg *Registry) ([]string, RoleReleaseAuthority) {
		t.Helper()
		if _, err := reg.Upsert(Interest{SessionID: holder, MachineID: "m1", InterestOrder: 5}, []string{releaseKeptTopic}); err != nil {
			t.Fatalf("register %s at order 5: %v", holder, err)
		}
		claimRoleAs(t, reg, holder, "m1", role, roleClaimInstance)
		return []string{lane}, RoleReleaseAuthority{}
	}
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, reg *Registry) ([]string, RoleReleaseAuthority)
		order uint64
		want  uint64
	}{
		{name: "a hand-back of a held role's lane, at order 6 above the row's 5", setup: handBack, order: 6, want: 6},
		{name: "a deregistration that keeps the row's one topic, a superseded role's lane, at order 6 above the row's 5",
			setup: func(t *testing.T, reg *Registry) ([]string, RoleReleaseAuthority) {
				t.Helper()
				return nil, rowWithASupersededLane(t, reg, holder, role, 5)
			}, order: 6, want: 6},
		{name: "control: a hand-back of a held role's lane with no order", setup: handBack, want: 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newRepairRig(t, nil)
			removes, release := tc.setup(t, rig.reg)
			before, beforeRevision, err := rig.reg.FromLeader(t.Context(), holder)
			if err != nil {
				t.Fatalf("read %s's row from the leader: %v", holder, err)
			}
			rig.clock.Set(rig.clock.Now().Add(time.Minute))
			if _, err := rig.reg.RemoveOrdered(t.Context(), holder, removes, tc.order, release, nil); err != nil {
				t.Fatalf("%s answered %v, want no error", tc.name, err)
			}
			after, afterRevision, err := rig.reg.FromLeader(t.Context(), holder)
			if err != nil || after.InterestOrder != tc.want || !slices.Equal(after.Topics, before.Topics) {
				t.Fatalf("after %s the leader holds %s's row at order %d with topics %v (%v); want order %d and the topics %v",
					tc.name, holder, after.InterestOrder, after.Topics, err, tc.want, before.Topics)
			}
			if after.UpdatedAt != before.UpdatedAt {
				t.Fatalf("%s moved %s's updated_at from %d to %d; want it kept, since the write changes the order alone", tc.name, holder, before.UpdatedAt, after.UpdatedAt)
			}
			if tc.order == 0 && afterRevision != beforeRevision {
				t.Fatalf("%s rewrote %s's row from revision %d to %d; want no write", tc.name, holder, beforeRevision, afterRevision)
			}
		})
	}
}

// A numbered unsubscribe stores no order in a row the bucket stream's leader cannot decode, here a
// chunked row that lost its chunks while the registry's copy, whose watch has stopped, still holds
// it whole at the same head revision: the removal of a topic, and the order-only write of a
// hand-back of a held role's lane, read the leader first and leave the row as it is.
func TestANumberedUnsubscribeStoresNoOrderInARowTheLeaderCannotDecode(t *testing.T) {
	t.Parallel()
	const (
		role   = "damaged-row-role"
		holder = "ses_unsubscribe_over_a_damaged_row"
	)
	lane := contracts.RoleTopicPrefix + role
	topics := kvchunktest.Topics("damaged", 400)
	for _, tc := range []struct {
		name    string
		removes []string
	}{
		{name: "the unsubscribe of one of its topics", removes: topics[:1]},
		{name: "a hand-back of a held role's lane", removes: []string{lane}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			conn := kvchunktest.SmallPayloadNATS(t)
			reg := openRegistry(t, conn)
			if _, err := reg.Upsert(Interest{SessionID: holder, MachineID: "m1", InterestOrder: 5}, topics); err != nil {
				t.Fatalf("register %s at order 5: %v", holder, err)
			}
			claimRoleAs(t, reg, holder, "m1", role, roleClaimInstance)
			if cached, _ := reg.Cached(holder); !slices.Contains(cached.Topics, lane) {
				t.Fatalf("UNKNOWN: the registry's copy of %s's row holds %d topics without %s once the role is claimed, so the row tests no hand-back", holder, len(cached.Topics), lane)
			}
			kv := rawInterests(t, conn)
			chunks := kvchunktest.LiveChunkKeys(t, kv)
			if len(chunks) == 0 {
				t.Fatalf("UNKNOWN: %s's row of %d topics was stored with no chunk, so the row tests no damaged record", holder, len(topics))
			}
			stopInterestCache(reg)
			for _, chunk := range chunks {
				if err := kv.Delete(chunk); err != nil {
					t.Fatalf("delete the chunk %s of %s's row: %v", chunk, holder, err)
				}
			}
			if _, _, err := reg.FromLeader(t.Context(), holder); !errors.Is(err, ErrMalformedInterest) {
				t.Fatalf("UNKNOWN: the leader's read of %s after its chunks were deleted answered %v, want ErrMalformedInterest", holder, err)
			}
			if _, err := reg.RemoveOrdered(t.Context(), holder, tc.removes, 6, RoleReleaseAuthority{}, nil); err != nil {
				t.Fatalf("%s at order 6 answered %v, want no error", tc.name, err)
			}
			if row, _, err := reg.FromLeader(t.Context(), holder); !errors.Is(err, ErrMalformedInterest) {
				t.Fatalf("after %s at order 6 the leader holds %s's row at order %d with %d topics (%v); want the damaged row left as it was", tc.name, holder, row.InterestOrder, len(row.Topics), err)
			}
		})
	}
}

// A deregistration with no order that keeps a superseded role's lane and takes the row's other
// topic writes the row with the order it stored, so a registration below that order is still
// refused.
func TestAnUnnumberedDeregistrationThatKeepsALaneKeepsTheStoredOrder(t *testing.T) {
	t.Parallel()
	const (
		role   = "unnumbered-kept-lane-role"
		holder = "ses_unnumbered_deregistration_keeps_its_order"
	)
	lane := contracts.RoleTopicPrefix + role
	rig := newRepairRig(t, nil)
	release := rowWithASupersededLane(t, rig.reg, holder, role, 5, releaseKeptTopic)
	if _, err := rig.reg.Remove(t.Context(), holder, nil, release, nil); err != nil {
		t.Fatalf("deregister %s with no order: %v", holder, err)
	}
	row, _, err := rig.reg.FromLeader(t.Context(), holder)
	if err != nil || row.InterestOrder != 5 || !slices.Equal(row.Topics, []string{lane}) {
		t.Fatalf("after the deregistration the leader holds %s's row at order %d with topics %v (%v); want order 5 and the topics [%s]", holder, row.InterestOrder, row.Topics, err, lane)
	}
	plan, err := rig.reg.PlanOrderedInterest(t.Context(), holder, []string{releaseKeptTopic}, 4)
	if err != nil {
		t.Fatalf("plan a registration of %s at order 4: %v", holder, err)
	}
	var superseded *InterestOrderSuperseded
	if !errors.As(SupersededOrder(holder, plan.Order, 4), &superseded) || superseded.Stored != 5 {
		t.Fatalf("a registration of %s at order 4 is judged against order %d, want a refusal at the stored 5", holder, plan.Order)
	}
}

// A numbered registration whose order is below the order the bucket stream's leader stores is not
// applied through a registry whose copy and direct get both stand one write behind that leader: a
// second registry writes the unsubscribe, and the first registry's copy is then put back to the row
// before it. The test makes the calls the listener's full path makes for a registration
// (PlanOrderedInterest, SupersededOrder, UpsertPlanned, and on a plan conflict
// PlanInterestAfterConflict) and wants the refusal at the leader's order 11. Controls: with a copy
// that holds the newer row, and with a copy that lags over a current direct get, the same
// registration is refused.
func TestANumberedRegistrationBelowTheLeadersOrderIsNotAppliedThroughALaggingCopy(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_registration_through_a_lagging_copy"
		removed   = "notifications.team.lagging-copy-removed"
		kept      = "notifications.team.lagging-copy-kept"
	)
	for _, tc := range []struct {
		name       string
		cacheLags  bool
		copyBehind bool
	}{
		{name: "the copy and a direct get stand one write behind the leader's unsubscribe at 11", cacheLags: true, copyBehind: true},
		{name: "control: the copy holds the unsubscribe at 11", cacheLags: false},
		{name: "control: the copy lags but a direct get answers the leader's row", cacheLags: true, copyBehind: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newRepairRig(t, nil)
			ctx := t.Context()
			if _, err := rig.reg.Upsert(Interest{SessionID: sessionID, MachineID: "m1", InterestOrder: 10}, []string{removed, kept}); err != nil {
				t.Fatalf("register %s at order 10: %v", sessionID, err)
			}
			behind, err := rig.interests.Get(sessionID)
			if err != nil {
				t.Fatalf("read %s's row at order 10: %v", sessionID, err)
			}
			stale, staleAt, err := rig.reg.readRow(ctx, sessionID, readCache)
			if err != nil || staleAt != behind.Revision() {
				t.Fatalf("the copy's row of %s at order 10 = revision %d (%v), want %d", sessionID, staleAt, err, behind.Revision())
			}
			writer := openRegistry(t, rig.conn, WithClock(rig.clock.Now))
			if _, err := writer.RemoveOrdered(ctx, sessionID, []string{removed}, 11, RoleReleaseAuthority{}, nil); err != nil {
				t.Fatalf("unsubscribe %s from %s at order 11 through a second registry: %v", sessionID, removed, err)
			}
			testwait.Until(t, "the first registry's copy to apply the unsubscribe at 11", func() (uint64, bool) {
				_, at, err := rig.reg.readRow(ctx, sessionID, readCache)
				return at, err == nil && at > behind.Revision()
			})
			if leader, revision, err := rig.reg.getWithRevision(ctx, sessionID, readLeader); err != nil || leader.InterestOrder != 11 || slices.Contains(leader.Topics, removed) || revision <= behind.Revision() {
				t.Fatalf("the leader's row of %s = %+v at %d (%v), want order 11 without %s past revision %d", sessionID, leader, revision, err, removed, behind.Revision())
			}
			if tc.cacheLags {
				rig.reg.mu.Lock()
				_, epoch := rig.reg.watcher.Handle()
				rig.reg.cache.Forget(sessionID)
				put := rig.reg.cache.Put(rig.reg.watcher, epoch, sessionID, stale, staleAt)
				rig.reg.mu.Unlock()
				if put != kvwatch.Applied {
					t.Fatalf("putting %s's row at order 10 back into the first registry's copy answered %v, want applied", sessionID, put)
				}
			}
			cached, cachedAt, _ := rig.reg.getWithRevision(ctx, sessionID, readCache)
			if tc.cacheLags != (cached.InterestOrder == 10 && cachedAt == behind.Revision()) {
				t.Fatalf("the copy answers %s at order %d, revision %d; the case wants it lagging %t at revision %d", sessionID, cached.InterestOrder, cachedAt, tc.cacheLags, behind.Revision())
			}
			if tc.copyBehind {
				base := rig.reg.watcher.KV()
				copyKV := bus.NewKeyValue(interestCopyBehindKV{KeyValue: base.Legacy(), key: sessionID, older: behind}, base.WatchHandle(), base.Streams())
				rig.reg.interestReadKV.Store(&copyKV)
				if _, read, err := rig.reg.getWithRevision(ctx, sessionID, readBucket); err != nil || read != behind.Revision() {
					t.Fatalf("a direct get of %s through the copy answers revision %d (%v), want %d: the copy is not as the row needs it", sessionID, read, err, behind.Revision())
				}
			}

			var answered Interest
			for attempt := 1; attempt <= 3; attempt++ {
				var plan InterestPlan
				if attempt == 1 {
					plan, err = rig.reg.PlanOrderedInterest(ctx, sessionID, []string{removed, kept}, 10)
				} else {
					plan, err = rig.reg.PlanInterestAfterConflict(ctx, sessionID, []string{removed, kept})
				}
				if err == nil {
					err = SupersededOrder(sessionID, plan.Order, 10)
				}
				if err == nil {
					answered, _, err = rig.reg.UpsertPlanned(ctx, Interest{SessionID: sessionID, MachineID: "m1", InterestOrder: 10}, plan, nil)
				}
				if !errors.Is(err, ErrInterestPlanConflict) {
					break
				}
			}
			var superseded *InterestOrderSuperseded
			if !errors.As(err, &superseded) || superseded.Stored != 11 {
				t.Fatalf("the registration at order 10 naming %s, below the leader's 11, answered %v with the row %+v; want the refusal at stored order 11", removed, err, answered)
			}
		})
	}
}

// A numbered unsubscribe of a session whose row the bucket lost, or holds in a form this build
// cannot decode, is applied though the registry's copy, whose watch has stopped, still holds the row
// from before at a higher order: a key that holds no row, and a row this build cannot decode, store
// no order and refuse nothing, and the role claim the unsubscribe releases is released.
func TestANumberedUnsubscribeIsAppliedWhereOnlyAStaleCopyHoldsAHigherOrder(t *testing.T) {
	t.Parallel()
	const (
		role   = "lost-row-unsubscribe-role"
		holder = "ses_unsubscribe_over_a_lost_row"
	)
	lane := contracts.RoleTopicPrefix + role
	for _, tc := range []struct {
		name string
		lose func(t *testing.T, kv natsgo.KeyValue)
	}{
		{"the bucket lost the row", func(t *testing.T, kv natsgo.KeyValue) {
			if err := kv.Delete(holder); err != nil {
				t.Fatalf("delete %s's row: %v", holder, err)
			}
		}},
		{"the bucket holds a row this build cannot decode", func(t *testing.T, kv natsgo.KeyValue) {
			if _, err := kv.Put(holder, []byte("{")); err != nil {
				t.Fatalf("store an undecodable row of %s: %v", holder, err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newRepairRig(t, nil)
			if _, err := rig.reg.Upsert(Interest{SessionID: holder, MachineID: "m1", InterestOrder: 5}, []string{releaseKeptTopic}); err != nil {
				t.Fatalf("register %s at order 5: %v", holder, err)
			}
			claimRoleAs(t, rig.reg, holder, "m1", role, roleClaimInstance)
			stopInterestCache(rig.reg)
			tc.lose(t, rig.interests)
			if cached, ok := rig.reg.Cached(holder); !ok || cached.InterestOrder != 5 {
				t.Fatalf("UNKNOWN: the stopped copy holds %s's row as %+v (held %t), want it at order 5", holder, cached, ok)
			}
			if _, err := rig.reg.RemoveOrdered(t.Context(), holder, []string{lane}, 4, releasedByItsProcess, nil); err != nil {
				t.Fatalf("the unsubscribe of %s at order 4, where %s, answered %v; want it applied", lane, tc.name, err)
			}
			if claim := storedRoleClaim(t, rig.reg, role); claim.Revision != 0 {
				t.Fatalf("after the unsubscribe of %s the claim of %s is %+v; want it released", lane, role, claim)
			}
		})
	}
}

// A role claim merges its lane topic only into an interest row of the claimant the bucket holds
// and this build can decode: a claimant whose key holds no row, or a row this build cannot decode,
// keeps that key as it was, logged at WARN naming the session and which of the two it is, and the
// claim itself lands. Only a registration writes such a row; a row of the role topic alone would
// read as the session's row to cmd/listener's rebuild of its consumer filter. Control: a claimant
// with a row gets the lane topic merged in.
func TestARoleClaimMergesItsTopicOnlyIntoARowTheClaimantRegistered(t *testing.T) {
	t.Parallel()
	const (
		role       = "reviewer"
		own        = "notifications.team.claimant"
		undecoded  = "not a json interest record"
		claimantID = "ses_claimant"
	)
	lane := contracts.RoleTopicPrefix + role
	for _, tc := range []struct {
		name string
		seed func(t *testing.T, reg *Registry, kv natsgo.KeyValue)
		row  string
	}{
		{name: "no row", row: "absent"},
		{name: "an undecodable row", row: "undecodable", seed: func(t *testing.T, _ *Registry, kv natsgo.KeyValue) {
			if _, err := kv.Put(claimantID, []byte(undecoded)); err != nil {
				t.Fatalf("store %s's undecodable row: %v", claimantID, err)
			}
		}},
		{name: "control: a registered row", seed: func(t *testing.T, reg *Registry, _ natsgo.KeyValue) {
			if _, err := reg.Upsert(Interest{SessionID: claimantID, MachineID: "m1"}, []string{own}); err != nil {
				t.Fatalf("register %s: %v", claimantID, err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			conn, cleanup := connectNATS(t)
			t.Cleanup(cleanup)
			reg, kv := coldRegistry(t, conn)
			logs, logger := ownLogs()
			reg.log = logger
			if tc.seed != nil {
				tc.seed(t, reg, kv)
			}
			answered, _, err := reg.SetRoleWithPrevious(t.Context(), RoleClaimRequest{SessionID: claimantID, MachineID: "m1", Role: role, ClientInstanceID: roleClaimInstance})
			if err != nil {
				t.Fatalf("%s claims %s: %v", claimantID, role, err)
			}
			assertRoleHolder(t, reg, role, claimantID)
			entry, readErr := kv.Get(claimantID)
			switch tc.row {
			case "absent":
				if !errors.Is(readErr, natsgo.ErrKeyNotFound) {
					t.Fatalf("after the claim the bucket's read of %s answered %v, %v; want no row", claimantID, entry, readErr)
				}
			case "undecodable":
				if readErr != nil || string(entry.Value()) != undecoded {
					t.Fatalf("after the claim the bucket's read of %s answered %v, %v; want the undecodable row as it was", claimantID, entry, readErr)
				}
			default:
				assertInterestTopicsForSession(t, reg, claimantID, own, lane)
				if strings.Contains(logs.String(), "row=") {
					t.Fatalf("the claim over a registered row logged a skipped merge:\n%s", logs.String())
				}
				return
			}
			if answered.SessionID != claimantID || answered.Topics == nil || len(answered.Topics) != 0 {
				t.Fatalf("the claim answered %+v, want %s with an empty topic list", answered, claimantID)
			}
			for _, want := range []string{"level=WARN", "session_id=" + claimantID, "row=" + tc.row} {
				if !strings.Contains(logs.String(), want) {
					t.Fatalf("the registry logged %q, want a line carrying %q", logs.String(), want)
				}
			}
		})
	}
}
