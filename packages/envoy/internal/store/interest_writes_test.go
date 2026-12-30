package store

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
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
