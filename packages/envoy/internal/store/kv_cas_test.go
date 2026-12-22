package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// podRegistries opens the interest registry twice on one pair of buckets, each over its own NATS
// connection, as two listener pods of one machine do, and returns both once their caches are warm.
func podRegistries(t *testing.T) (a, b *Registry) {
	t.Helper()
	open := func(name string) *Registry {
		t.Helper()
		conn, cleanup := connectNATS(t)
		t.Cleanup(cleanup)
		reg, err := openOnScanClock(t, t.Context(), conn, WithReplicas(1))
		if err != nil {
			t.Fatalf("open pod %s's registry: %v", name, err)
		}
		if err := reg.WaitForCacheReady(testwait.Context(t)); err != nil {
			t.Fatalf("warm pod %s's cache: %v", name, err)
		}
		return reg
	}
	return open("a"), open("b")
}

// storedJSON reads key from kv itself, as raw JSON keys.
func storedJSON(t *testing.T, kv natsgo.KeyValue, key string) map[string]json.RawMessage {
	t.Helper()
	entry, err := kv.Get(key)
	if err != nil {
		t.Fatalf("read %s from %s: %v", key, kv.Bucket(), err)
	}
	var stored map[string]json.RawMessage
	if err := json.Unmarshal(entry.Value(), &stored); err != nil {
		t.Fatalf("decode %s's stored value %s: %v", key, entry.Value(), err)
	}
	return stored
}

func storedTopics(t *testing.T, reg *Registry, sessionID string) []string {
	t.Helper()
	var topics []string
	if err := json.Unmarshal(storedJSON(t, reg.interests().Legacy(), sessionID)["topics"], &topics); err != nil {
		t.Fatalf("decode %s's stored topics: %v", sessionID, err)
	}
	slices.Sort(topics)
	return topics
}

// A topic one pod adds is kept by a heartbeat or an unsubscribe on a pod whose cache trails the
// bucket. Pod B's heartbeat names a topic the row lacks, so it writes rather than taking the
// heartbeat skip (interestRow), and the row that lands holds pod A's topic beside its own: it was
// merged onto the row the bucket holds, not onto pod B's trailing cache (UpsertWithin). A
// heartbeat naming only topics pod B's cache holds would take the skip on a merge made from that
// cache too, and write nothing to check. Pod B's unsubscribe reads its cache first
// (removeInterestTopics), so the delete it plans is fenced on the revision that copy holds, is
// refused, and is built again onto what pod A stored.
func TestATopicAddedOnOnePodSurvivesAWriteOnAPodWhoseCacheTrails(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_two_pods"
	agent := "notifications.agent." + sessionID
	t.Run("heartbeat", func(t *testing.T) {
		t.Parallel()
		a, b := podRegistries(t)
		if _, err := b.Upsert(Interest{SessionID: sessionID, MachineID: "box-a"}, []string{agent}); err != nil {
			t.Fatalf("subscribe through pod B: %v", err)
		}
		b.StopWatch()
		if _, err := a.Upsert(Interest{SessionID: sessionID, MachineID: "box-a"}, []string{"notifications.team.added"}); err != nil {
			t.Fatalf("add a topic through pod A: %v", err)
		}
		if _, err := b.Upsert(Interest{SessionID: sessionID, MachineID: "box-a"}, []string{agent, "notifications.team.heartbeat"}); err != nil {
			t.Fatalf("heartbeat through pod B: %v", err)
		}
		want := []string{agent, "notifications.team.added", "notifications.team.heartbeat"}
		if got := storedTopics(t, a, sessionID); !slices.Equal(got, want) {
			t.Fatalf("stored topics after pod B's stale heartbeat = %v, want %v", got, want)
		}
	})
	t.Run("unsubscribe", func(t *testing.T) {
		t.Parallel()
		a, b := podRegistries(t)
		if _, err := b.Upsert(Interest{SessionID: sessionID, MachineID: "box-a"}, []string{agent, "notifications.team.leaving"}); err != nil {
			t.Fatalf("subscribe through pod B: %v", err)
		}
		b.StopWatch()
		if _, err := a.Upsert(Interest{SessionID: sessionID, MachineID: "box-a"}, []string{"notifications.team.added"}); err != nil {
			t.Fatalf("add a topic through pod A: %v", err)
		}
		if _, err := b.Remove(context.Background(), sessionID, []string{agent, "notifications.team.leaving"}, releasedByItsProcess, nil); err != nil {
			t.Fatalf("unsubscribe through pod B: %v", err)
		}
		if got, want := storedTopics(t, a, sessionID), []string{"notifications.team.added"}; !slices.Equal(got, want) {
			t.Fatalf("stored topics after pod B's stale unsubscribe = %v, want %v", got, want)
		}
	})
}

// conflictingInterestKV is an interest bucket another writer races on every write: before each
// Update, the call every interest write sends (putInterestAt), it writes the key itself, a row of
// the session as another listener's registration stores one, so the expected revision is stale.
// Create is raced the same way, so either write call meets the race.
type conflictingInterestKV struct {
	natsgo.KeyValue
	writes int
}

func (kv *conflictingInterestKV) race(key string) {
	_, _ = kv.KeyValue.Put(key, []byte(`{"session_id":"`+key+`","machine_id":"box-b","topics":["notifications.team.racer"],"updated_at":`+liveRowUpdatedAt+`}`))
}

func (kv *conflictingInterestKV) Create(key string, value []byte) (uint64, error) {
	kv.writes++
	kv.race(key)
	return kv.KeyValue.Create(key, value)
}

func (kv *conflictingInterestKV) Update(key string, value []byte, last uint64) (uint64, error) {
	kv.writes++
	kv.race(key)
	return kv.KeyValue.Update(key, value, last)
}

// A role claim's merge of its topic into the claimant's interest row (mergeStoredRow) that finds
// the stored revision moved under it every time gives up after interestWriteAttempts tries with
// ErrInterestTopicsNotMerged, which the listener answers as a 503 with Retry-After (writeNATSError,
// cmd/listener/api.go). The count is read from the constant rather than written here, so a change
// to the writer's bound moves this row with it.
func TestAnInterestWriteThatLosesEveryRaceIsAConflict(t *testing.T) {
	t.Parallel()
	a, _ := podRegistries(t)
	const sessionID = "ses_raced"
	if _, err := a.Upsert(Interest{SessionID: sessionID, MachineID: "box-a"}, []string{"notifications.agent.ses_raced"}); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	racing := &conflictingInterestKV{KeyValue: a.interests().Legacy()}
	useKV(t, a, racing)
	_, err := a.mergeStoredRow(context.Background(), Interest{SessionID: sessionID, MachineID: "box-a"}, []string{contracts.RoleTopicPrefix + "raced"}, nil)
	if !errors.Is(err, ErrInterestTopicsNotMerged) {
		t.Fatalf("the claim's merge while every write races = %v, want ErrInterestTopicsNotMerged", err)
	}
	if racing.writes != interestWriteAttempts {
		t.Fatalf("the claim's merge made %d write attempts, want %d", racing.writes, interestWriteAttempts)
	}
}

// errLeaderUnread is a read the bucket stream's leader did not answer.
var errLeaderUnread = errors.New("the stream's leader did not answer the read")

// leaderUnreadKV is conflictingInterestKV whose reads from the stream's leader (bus.LeaderReads)
// fail with errLeaderUnread.
type leaderUnreadKV struct {
	*conflictingInterestKV
}

func (leaderUnreadKV) NewestFromLeader(context.Context, string) (natsgo.KeyValueEntry, error) {
	return nil, errLeaderUnread
}

// An Upsert whose write the bucket refused, and whose plan made again from the stream's leader
// (PlanInterestAfterConflict) cannot read the row, fails with that read's error after its one
// write, rather than writing again on a plan it never made.
func TestAnUpsertWhoseLeaderReadAfterAConflictFailsWritesNoMore(t *testing.T) {
	t.Parallel()
	a, _ := podRegistries(t)
	const sessionID = "ses_replan_unread"
	if _, err := a.Upsert(Interest{SessionID: sessionID, MachineID: "box-a"}, []string{"notifications.agent." + sessionID}); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	racing := &conflictingInterestKV{KeyValue: a.interests().Legacy()}
	useKV(t, a, leaderUnreadKV{racing})
	_, err := a.Upsert(Interest{SessionID: sessionID, MachineID: "box-a"}, []string{"notifications.team.more"})
	if !errors.Is(err, errLeaderUnread) {
		t.Fatalf("the Upsert whose leader read fails after a conflict = %v, want errLeaderUnread", err)
	}
	if racing.writes != 1 {
		t.Fatalf("the Upsert made %d write attempts, want 1", racing.writes)
	}
}

// An interest and a role claim carry the fields their build knows; a newer build's field, stored by
// a pod of that build, is kept across a heartbeat, an unsubscribe, a role claim, the claim's renewal
// and its hand-back through this one.
func TestInterestAndClaimWritesKeepFieldsThisBuildDoesNotKnow(t *testing.T) {
	t.Parallel()
	a, _ := podRegistries(t)
	const sessionID = "ses_newer_build"
	interests, roles := a.interests().Legacy(), a.roles().Legacy()
	// The row names its key, a machine and an update time, as every row the registry writes does
	// (boundInterest), so every reader takes it as the session's row.
	if _, err := interests.Put(sessionID, []byte(`{"session_id":"ses_newer_build","machine_id":"box-a","topics":["notifications.agent.ses_newer_build","notifications.team.gone"],"updated_at":`+liveRowUpdatedAt+`,"future_field":[1,2]}`)); err != nil {
		t.Fatalf("store a newer build's interest: %v", err)
	}
	if _, err := roles.Put("keeper", []byte(`{"holder_session_id":"ses_before","claimed_at":1,"future_claim_field":"kept"}`)); err != nil {
		t.Fatalf("store a newer build's claim: %v", err)
	}
	waitForMatches(t, a, "the watcher to deliver the newer build's interest", "box-a", "notifications.team.gone", 1)

	if _, err := a.Upsert(Interest{SessionID: sessionID, MachineID: "box-a"}, []string{"notifications.team.new"}); err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	if got := string(storedJSON(t, interests, sessionID)["future_field"]); got != "[1,2]" {
		t.Fatalf("interest future_field after a heartbeat = %q, want [1,2]", got)
	}
	if _, err := a.Remove(context.Background(), sessionID, []string{"notifications.team.gone"}, releasedByItsProcess, nil); err != nil {
		t.Fatalf("unsubscribe: %v", err)
	}
	if got := string(storedJSON(t, interests, sessionID)["future_field"]); got != "[1,2]" {
		t.Fatalf("interest future_field after an unsubscribe = %q, want [1,2]", got)
	}
	if _, _, err := a.SetRole(sessionID, "box-a", "keeper", false); err != nil {
		t.Fatalf("claim keeper: %v", err)
	}
	if got := string(storedJSON(t, interests, sessionID)["future_field"]); got != "[1,2]" {
		t.Fatalf("interest future_field after a role claim = %q, want [1,2]", got)
	}
	claim := storedJSON(t, roles, "keeper")
	if got := string(claim["future_claim_field"]); got != `"kept"` {
		t.Fatalf("claim future_claim_field after a role claim = %q, want \"kept\"; stored %v", got, claim)
	}
	if got := string(claim["holder_session_id"]); got != `"`+sessionID+`"` {
		t.Fatalf("claim holder after a role claim = %s, want %s", got, sessionID)
	}

	// The registration's renewal adopts the claim, which names no process, for the registering
	// one: a write of the claim, which must carry the newer build's field over.
	if _, err := renewRoleClaims(t, a, sessionID, roleClaimInstance); err != nil {
		t.Fatalf("renew keeper: %v", err)
	}
	claim = storedJSON(t, roles, "keeper")
	if got := string(claim["client_instance_id"]); got != `"`+roleClaimInstance+`"` {
		t.Fatalf("claim client_instance_id after a renewal = %s, want %q: the renewal wrote nothing; stored %v", got, roleClaimInstance, claim)
	}
	if got := string(claim["future_claim_field"]); got != `"kept"` {
		t.Fatalf("claim future_claim_field after a renewal = %q, want \"kept\"; stored %v", got, claim)
	}

	// A hand-back of the role's own topic that states no process may not free a claim naming one,
	// and marks it handed back instead: another write of the claim.
	if _, err := a.Remove(context.Background(), sessionID, []string{contracts.RoleTopicPrefix + "keeper"}, RoleReleaseAuthority{}, nil); err != nil {
		t.Fatalf("hand keeper back: %v", err)
	}
	claim = storedJSON(t, roles, "keeper")
	if got := string(claim["handed_back"]); got != "true" {
		t.Fatalf("claim handed_back after a hand-back = %s, want true: the hand-back wrote no mark; stored %v", got, claim)
	}
	if got := string(claim["future_claim_field"]); got != `"kept"` {
		t.Fatalf("claim future_claim_field after a hand-back = %q, want \"kept\"; stored %v", got, claim)
	}
}

// The interest reaper's stop keeps a newer build's field: the row it writes back, stopped and
// naming no machine, is built from the row the bucket holds, and encodeInterest writes back the
// keys that row carries which this build does not name (stopInterest).
func TestTheReapersStopWriteKeepsFieldsThisBuildDoesNotKnow(t *testing.T) {
	t.Parallel()
	clock := &manualClock{at: registryClockStart}
	reg, kv := clockedRegistry(t, clock)
	const id = "ses_newer_build_stopped"
	row := `{"session_id":"` + id + `","machine_id":"box-a","dir":"/work/newer","topics":["` + stoppedTestTopic + `"],"updated_at":` +
		strconv.FormatInt(clock.Now().UnixMilli(), 10) + `,"future_field":[1,2]}`
	if _, err := kv.Put(id, []byte(row)); err != nil {
		t.Fatalf("store a newer build's interest: %v", err)
	}
	testwait.Until(t, "the copy to hold the newer build's row", func() (bool, bool) { _, ok := reg.Cached(id); return ok, ok })
	clock.Set(clock.Now().Add(InterestReapAllowance(InterestReapGrace) + time.Millisecond))
	reapGone(t, reg, InterestSweep{Stopped: 1})

	stored := storedJSON(t, kv, id)
	if got := string(stored["future_field"]); got != "[1,2]" {
		t.Fatalf("interest future_field after the reaper's stop = %q, want [1,2]; stored %s", got, stored)
	}
	if got := string(stored["stopped"]); got != "true" {
		t.Fatalf("interest stopped after the reaper's stop = %q, want true; stored %s", got, stored)
	}
	if got := string(stored["machine_id"]); got != "" && got != `""` {
		t.Fatalf("interest machine_id after the reaper's stop = %s, want none; stored %s", got, stored)
	}
}

// beforeDeleteKeyValue runs before ahead of the first Delete, then deletes as asked.
type beforeDeleteKeyValue struct {
	natsgo.KeyValue
	before func()
}

func (kv *beforeDeleteKeyValue) Delete(key string, opts ...natsgo.DeleteOpt) error {
	if before := kv.before; before != nil {
		kv.before = nil
		before()
	}
	return kv.KeyValue.Delete(key, opts...)
}

// The role reaper deletes a claim this build cannot read (one an earlier build stored under a key
// past the read bound) at the revision its scan saw, so a claim an earlier build writes there in the
// meantime is kept rather than deleted with the one the reaper judged.
func TestTheRoleReaperDeletesAClaimItCannotReadAtItsRevision(t *testing.T) {
	t.Parallel()
	_, unreadable := testnats.LegacyKeys(bus.RoleClaimBucket, "r")
	stale := registryClockStart.Add(-time.Hour).UnixMilli()
	claim := func(holder string, at int64) []byte {
		value, err := json.Marshal(RoleClaim{HolderSessionID: holder, ClaimedAt: at})
		if err != nil {
			t.Fatalf("encode claim: %v", err)
		}
		return value
	}
	registry, _, rawRoles := openRegistryOver(t, func(_ natsgo.JetStreamContext, _, rawRoles natsgo.KeyValue) {
		if _, err := rawRoles.Put(unreadable, claim("ses_gone", stale)); err != nil {
			t.Fatalf("store the unreadable claim: %v", err)
		}
	})
	registry.roleKV = withTwin(&beforeDeleteKeyValue{KeyValue: rawRoles, before: func() {
		if _, err := rawRoles.Put(unreadable, claim("ses_fresh", registry.now().UnixMilli())); err != nil {
			t.Fatalf("rewrite the claim between the reaper's scan and its delete: %v", err)
		}
	}}, registry.roleKV)
	if sweep, err := registry.ReapRoleClaims(context.Background(), func(string) bool { return false }, 0, 0); err != nil || sweep.Reaped != 0 {
		t.Fatalf("reap role claims = %+v, %v; want none reaped: the claim the scan saw was rewritten", sweep, err)
	}
	entry, err := rawRoles.Get(unreadable)
	if err != nil {
		t.Fatalf("the claim rewritten before the reaper's delete: %v, want it kept", err)
	}
	var kept RoleClaim
	if err := json.Unmarshal(entry.Value(), &kept); err != nil || kept.HolderSessionID != "ses_fresh" {
		t.Fatalf("the claim after the reaper = %s (%v), want ses_fresh's", entry.Value(), err)
	}
}
