//go:build odatrace

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// openReplicatedRegistry opens a registry whose buckets hold three copies each on a cluster of
// three, on a connection to member 0. The connection is a bus client's that keeps the wall clock,
// its bucket reads, requests and start waiting to the test's give-up
// (bustest.AnsweredOnTheWallClock): a start on a cluster reads again a read a member left
// unanswered while its group changed, at a read limit that must pass by itself. Both buckets are
// made at the copies Open makes them at before Open starts the watchers. The connection is a
// fixture's (bustest.Fixture), so EnsureKeyValue creates the copied buckets.
func openReplicatedRegistry(t *testing.T, options ...OpenOption) (*testnats.Cluster, *Registry) {
	t.Helper()
	cluster := testnats.StartClusterOnMemoryFilesystem(t, 3)
	conn := bustest.Fixture(bustest.Client(t, cluster.Servers[0].URL(), bustest.AnsweredOnTheWallClock(t)...).Connection())
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	for _, bucket := range []string{bus.InterestBucket, bus.RoleClaimBucket} {
		if _, err := bus.EnsureKeyValue(testwait.Context(t), conn, js, &natsgo.KeyValueConfig{Bucket: bucket, Replicas: 3, Storage: natsgo.FileStorage}); err != nil {
			t.Fatalf("create the %s bucket at three copies: %v", bucket, err)
		}
	}
	reg, err := openOnScanClock(t, t.Context(), conn, append(options, WithReplicas(3))...)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	waitFor(t, reg.watcher.Ready)
	return cluster, reg
}

type racedHeaderDeleteKV struct {
	*testnats.RacedKeyValue
	base bus.KeyValue
}

func (kv *racedHeaderDeleteKV) DeleteWithHeader(ctx context.Context, key string, revision uint64, header natsgo.Header) error {
	if kv.Lost() == 0 {
		return kv.RacedKeyValue.Delete(key, natsgo.LastRevision(revision))
	}
	return kv.base.DeleteWithHeader(ctx, key, revision, header)
}

// raceRoles has the next conditional write of reg's role claims lose a race to a write of its key
// still being replicated (testnats.Cluster.RaceKeyValue), through the legacy handle and its
// jetstream twin alike (withTwin), since a role claim write given its caller's context goes
// through the jetstream handle.
func raceRoles(t *testing.T, cluster *testnats.Cluster, hooks *testnats.Hooks, reg *Registry) *testnats.RacedKeyValue {
	t.Helper()
	base := reg.roleKV
	race := cluster.RaceKeyValue(t, hooks, base.Legacy(), 1)
	reg.roleKV = withTwin(&racedHeaderDeleteKV{RacedKeyValue: race, base: base}, base)
	return race
}

// Each conditional write of an interest record or a role claim that loses to a write of its key
// still being replicated, on buckets of three copies, is read as the lost compare-and-swap it is,
// as one that loses to a write already stored is: the bucket answers it 10164, which
// nats.ErrKeyExists does not match, where a bucket of one copy answers 10071, which it does.
// Before, each row's write answered the loss as a failure of the bucket.
//
//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook), a process-wide CompareAndSwap that refuses a second test hooking the server at once, and holds each race's rewrite at every member's store of it (testnats.Cluster.RaceKeyValue).
func TestForcedOrderAWriteThatLosesToAReplicatingWriteIsALostRace(t *testing.T) {
	cluster, reg := openReplicatedRegistry(t)
	hooks := testnats.Hook(t)
	ctx := context.Background()
	putRecord := func(t *testing.T, sessionID string) (Interest, []byte, uint64) {
		t.Helper()
		row := Interest{SessionID: sessionID, MachineID: "m1", Topics: []string{"notifications.replicated"}}
		value, err := json.Marshal(row)
		if err != nil {
			t.Fatalf("encode %s's record: %v", sessionID, err)
		}
		return row, value, testnats.PutFixture(t, sessionID+"'s record", reg.watcher.KV().WatchHandle(), sessionID, value)
	}
	// claim claims role for sessionID, a claim a row lays down before the call it tests, and
	// returns once every copy of the role claims holds it, so the reads after it, which any copy
	// may answer, read it. It is sent as a fixture's write (testnats.AwaitWrite): its writes can
	// draw no answer the way a fixture's put can, and a claim under a context with no deadline
	// waits for its write's answer until the bus client's request wait, the test's give-up
	// (claimTriesContext, bus.BoundedOn, bustest.AnsweredOnTheWallClock). A send again is a claim
	// by the same session and process, which writes again over a claim of its own that landed.
	claim := func(t *testing.T, sessionID, instance, role string) {
		t.Helper()
		req := RoleClaimRequest{SessionID: sessionID, MachineID: "m1", Role: role, ClientInstanceID: instance}
		if err := testnats.AwaitWrite(t, fmt.Sprintf("the claim of %s for %s", role, sessionID), func(ctx context.Context) error {
			_, _, err := reg.SetRoleWithPrevious(ctx, req)
			return err
		}); err != nil {
			t.Fatalf("claim %s for %s: %v", role, sessionID, err)
		}
		cluster.AwaitReplicated(t, "KV_"+bus.RoleClaimBucket)
	}
	const holder, claimant = "ses_replicated_holder", "ses_replicated_claimant"

	// Sequential: every subtest races a write through the parent's cluster and registry, whose
	// bucket handles the race swaps (useKV, raceRoles).
	t.Run("a conditional delete of an interest record keeps the record", func(t *testing.T) {
		const sessionID = "ses_replicated_interest_delete"
		_, _, revision := putRecord(t, sessionID)
		race := cluster.RaceKeyValue(t, hooks, reg.watcher.KV().Legacy(), 1)
		useKV(t, reg, race)

		deleted, err := reg.deleteInterestAt(ctx, sessionID, revision, kvchunk.Layout{}, nil)
		if err != nil || deleted {
			t.Fatalf("deleteInterestAt = %t, %v; want the record kept and no error", deleted, err)
		}
		if race.Lost() != 1 {
			t.Fatalf("%d deletes lost the race, want 1", race.Lost())
		}
		if _, err := reg.watcher.KV().Get(sessionID); err != nil {
			t.Fatalf("read the kept record: %v", err)
		}
	})

	// Sequential: the parent's cluster and registry, as above.
	t.Run("a conditional write of an interest record is refused for a plan over the new row", func(t *testing.T) {
		const sessionID = "ses_replicated_interest_write"
		row, value, revision := putRecord(t, sessionID)
		race := cluster.RaceKeyValue(t, hooks, reg.watcher.KV().Legacy(), 1)
		useKV(t, reg, race)

		written, _, err := reg.putInterestAt(ctx, sessionID, row, value, revision, kvchunk.Layout{}, nil)
		if err != nil || written.Stored {
			t.Fatalf("putInterestAt took the write: %+v, %v; want it refused and no error", written, err)
		}
		if race.Lost() != 1 {
			t.Fatalf("%d writes lost the race, want 1", race.Lost())
		}
	})

	// Sequential: the parent's cluster and registry, as above.
	t.Run("a renewal of a role claim is dropped", func(t *testing.T) {
		const role = "replicated-renewal"
		claim(t, holder, roleClaimInstance, role)
		race := raceRoles(t, cluster, hooks, reg)

		renewed, _, err := reg.renewRoleClaim(ctx, role, holder, roleClaimInstance, 0, roleEpochStatement{})
		if err != nil || renewed {
			t.Fatalf("renewRoleClaim = %t, %v; want the renewal dropped and no error", renewed, err)
		}
		if race.Lost() != 1 {
			t.Fatalf("%d renewals lost the race, want 1", race.Lost())
		}
	})

	// Sequential: the parent's cluster and registry, as above.
	t.Run("a release of an expired role claim is superseded", func(t *testing.T) {
		const role = "replicated-expired"
		claim(t, holder, roleClaimInstance, role)
		read := storedRoleClaim(t, reg, role)
		race := raceRoles(t, cluster, hooks, reg)

		release, err := reg.releaseReadExpiredRoleClaim(ctx, role, read, 0)
		if err != nil || release != ExpiredRoleClaimSuperseded {
			t.Fatalf("releaseReadExpiredRoleClaim = %v, %v; want superseded and no error", release, err)
		}
		if race.Lost() != 1 {
			t.Fatalf("%d deletes lost the race, want 1", race.Lost())
		}
		if stored := storedRoleClaim(t, reg, role); stored.HolderSessionID != holder {
			t.Fatalf("the role is held by %q, want %q", stored.HolderSessionID, holder)
		}
	})

	// Sequential: the parent's cluster and registry, as above.
	t.Run("a release of a role claim deletes it at the revision it reads again", func(t *testing.T) {
		const role = "replicated-release"
		claim(t, holder, roleClaimInstance, role)
		read := storedRoleClaim(t, reg, role)
		race := raceRoles(t, cluster, hooks, reg)

		stands, err := reg.releaseReadRoleClaim(ctx, holder, role, read, RoleReleaseAuthority{ClientInstanceID: roleClaimInstance})
		if err != nil || stands {
			t.Fatalf("releaseReadRoleClaim = %t, %v; want the claim freed and no error", stands, err)
		}
		if race.Lost() != 1 {
			t.Fatalf("%d deletes lost the race, want 1", race.Lost())
		}
		cluster.AwaitReplicated(t, "KV_"+bus.RoleClaimBucket)
		if stored := storedRoleClaim(t, reg, role); stored.Revision != 0 {
			t.Fatalf("the role is claimed at revision %d by %s, want it free", stored.Revision, stored.HolderSessionID)
		}
	})

	// Sequential: the parent's cluster and registry, as above.
	t.Run("an outright claim of a held role writes again over the claim it reads again", func(t *testing.T) {
		const role = "replicated-outright"
		claim(t, holder, roleClaimInstance, role)
		race := raceRoles(t, cluster, hooks, reg)

		// The claim this row tests, sent once and under no deadline, as on main: a send again would
		// not be the claim whose lost race the row reads (race.Lost).
		if _, _, err := reg.SetRoleWithPrevious(ctx, RoleClaimRequest{SessionID: claimant, MachineID: "m1", Role: role, ClientInstanceID: roleClaimSecondInstance}); err != nil {
			t.Fatalf("claim %s for %s: %v", role, claimant, err)
		}
		cluster.AwaitReplicated(t, "KV_"+bus.RoleClaimBucket)
		if race.Lost() != 1 {
			t.Fatalf("%d claims lost the race, want 1", race.Lost())
		}
		if stored := storedRoleClaim(t, reg, role); stored.HolderSessionID != claimant {
			t.Fatalf("the role is held by %q, want %q", stored.HolderSessionID, claimant)
		}
	})

	// Sequential: the parent's cluster and registry, as above.
	t.Run("a conditional claim of a held role is a revision mismatch", func(t *testing.T) {
		const role = "replicated-conditional"
		claim(t, holder, roleClaimInstance, role)
		required := storedRoleClaim(t, reg, role).Revision
		race := raceRoles(t, cluster, hooks, reg)

		_, _, err := reg.SetRoleWithPrevious(ctx, RoleClaimRequest{SessionID: claimant, MachineID: "m1", Role: role, ClientInstanceID: roleClaimSecondInstance, IfClaimRevision: &required})
		var mismatch *ErrRoleClaimRevisionMismatch
		if !errors.As(err, &mismatch) {
			t.Fatalf("the conditional claim = %v, want *ErrRoleClaimRevisionMismatch", err)
		}
		if race.Lost() != 1 {
			t.Fatalf("%d claims lost the race, want 1", race.Lost())
		}
		if stored := storedRoleClaim(t, reg, role); stored.HolderSessionID != holder {
			t.Fatalf("the role is held by %q, want %q", stored.HolderSessionID, holder)
		}
	})
}

// The role reaper's delete of a claim it cannot read that loses to a write of that claim still being
// replicated, on a bucket of three copies, is read as the lost compare-and-swap it is: the bucket
// answers it 10164, which nats.ErrKeyExists does not match. The pass keeps the claim, logs it as
// rewritten since its scan, and counts it neither reaped nor skipped.
//
//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook), a process-wide CompareAndSwap that refuses a second test hooking the server at once, and holds the race's rewrite at every member's store of it (testnats.Cluster.RaceKeyValue).
func TestForcedOrderTheRoleReaperKeepsAClaimItCannotReadWhoseDeleteLosesToAReplicatingWrite(t *testing.T) {
	logs, logger := ownLogs()
	// The pass (ReapRoleClaims) and the scan after it (roleClaimsUntil) use the role bucket alone,
	// so the registry holds that bucket, at three copies as in openReplicatedRegistry, and starts no
	// watcher; its clock and timer clock are one fake that nothing moves (Registry.now,
	// Registry.timers).
	cluster := testnats.StartClusterOnMemoryFilesystem(t, 3)
	hooks := testnats.Hook(t)
	conn := bustest.Fixture(bustest.Client(t, cluster.Servers[0].URL(), bustest.AnsweredOnTheWallClock(t)...).Connection())
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	roleKV, err := bus.EnsureKeyValue(testwait.Context(t), conn, js, &natsgo.KeyValueConfig{Bucket: bus.RoleClaimBucket, Replicas: 3, Storage: natsgo.FileStorage})
	if err != nil {
		t.Fatalf("create the %s bucket at three copies: %v", bus.RoleClaimBucket, err)
	}
	fake := clocktest.New(registryClockStart)
	reg := &Registry{requestWait: untilGiveUp(t), roleKV: roleKV, log: logger, now: fake.Now, timers: fake}
	_, role := testnats.LegacyKeys(bus.RoleClaimBucket, "u")
	claim, err := json.Marshal(RoleClaim{HolderSessionID: "ses_gone", ClaimedAt: reg.now().Add(-time.Hour).UnixMilli()})
	if err != nil {
		t.Fatalf("encode the claim an earlier listener stored: %v", err)
	}
	testnats.PutFixture(t, fmt.Sprintf("the claim of the %d-byte role", len(role)), reg.roleKV.WatchHandle(), role, claim)
	// The pass scans the bucket, which any copy may answer, so every copy holds the claim first.
	cluster.AwaitReplicated(t, "KV_"+bus.RoleClaimBucket)
	race := raceRoles(t, cluster, hooks, reg)

	sweep, err := reg.ReapRoleClaims(context.Background(), func(string) bool { return false }, 0, 0)
	if err != nil {
		t.Fatalf("ReapRoleClaims: %v", err)
	}
	if want := (RoleClaimSweep{Reaped: 0, Skipped: 0}); sweep != want {
		t.Fatalf("the pass = %+v, want %+v: a claim kept for a lost race is neither reaped nor skipped", sweep, want)
	}
	if race.Lost() != 1 {
		t.Fatalf("%d deletes lost the race, want 1", race.Lost())
	}
	cluster.AwaitReplicated(t, "KV_"+bus.RoleClaimBucket)
	claims, err := reg.roleClaimsUntil(context.Background())
	if err != nil {
		t.Fatalf("scan the role claims: %v", err)
	}
	if len(claims) != 1 || claims[0].Role != role || claims[0].Claim.HolderSessionID != "ses_gone" {
		t.Fatalf("the bucket holds %d claims after the pass, want only ses_gone's claim under the %d-byte role", len(claims), len(role))
	}
	const kept, failed = "role reaper kept a claim it cannot read, rewritten since its scan", "role reaper skipped a claim it cannot read whose delete failed"
	if got := logLines(logs, kept); got != 1 {
		t.Fatalf("the pass wrote %d %q lines, want 1; the log is:\n%s", got, kept, logs.String())
	}
	if got := logLines(logs, failed); got != 0 {
		t.Fatalf("the pass wrote %d %q lines, want none; the log is:\n%s", got, failed, logs.String())
	}
}
