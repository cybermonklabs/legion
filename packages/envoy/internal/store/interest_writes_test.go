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

	"github.com/sjawhar/envoy/internal/contracts"
)

// UpsertPlanned returns the failure of its preliminary bucket read rather than comparing the
// unread row's zero revision against the plan's revision and reporting ErrInterestPlanConflict,
// and it leaves the stored row unchanged.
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

// requireRowWithNoTopics fails t unless the bucket holds, under sessionID, the session's own row on
// machineID with no topics: a stored row, not the absence a delete leaves, whose topics encode as
// an empty list rather than null, since envoy-client's parse of an interest refuses a null list.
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
			// The successor's claim is a change of holder, which waits for the clock to pass the
			// standing claim's epoch.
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
