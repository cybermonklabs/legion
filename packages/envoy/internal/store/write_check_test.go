// A write whose standing rests on another bucket's record is checked once it landed (WriteCheck),
// and one its check refuses is written back at the revision it landed at: an unsubscribe's
// interest row (RemoveChecked) and a role claim's record (RoleClaimRequest.AfterWrite). These cases
// hold the undo, a write another writer landed over the refused one, and a check that passes; for a
// role claim whose answer was lost, a copy of the bucket behind its leader that still answers the
// claim it replaced, and a failed leader read despite the new grant standing in the bucket;
// and for a checked removal whose answer was lost, another writer's row of the very same bytes,
// which is no write of the checked removal's to take back.

package store

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

// errCheckRefused is the refusal the checks of these cases answer.
var errCheckRefused = errors.New("the check refuses the write")

type checkedRowSends struct{ writes atomic.Int32 }

func (c *checkedRowSends) Inc(...[2]string) {
	c.writes.Add(1)
}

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
		var sent checkedRowSends
		if _, err := reg.RemoveChecked(context.Background(), sessionID, removal.topics, RoleReleaseAuthority{}, refuse(nil), &sent); !errors.Is(err, errCheckRefused) {
			t.Fatalf("%s its check refused answered %v, want the check's refusal", removal.what, err)
		}
		if got := sent.writes.Load(); got != 2 {
			t.Errorf("%s its check refused sent %d writes, want the checked write and its undo", removal.what, got)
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
	if _, err := reg.RemoveChecked(context.Background(), sessionID, nil, RoleReleaseAuthority{}, refuse(overwrite), nil); !errors.Is(err, errCheckRefused) {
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
	var sent checkedRowSends
	if _, err := reg.RemoveChecked(context.Background(), sessionID, nil, RoleReleaseAuthority{}, pass, &sent); err != nil {
		t.Fatalf("a deregistration its check passed: %v", err)
	}
	if checked != 1 {
		t.Errorf("the deregistration ran its check %d times, want once", checked)
	}
	if got := sent.writes.Load(); got != 2 {
		t.Errorf("the deregistration sent %d writes, want the checked write and the delete", got)
	}
	if after, found := bucketTopics(t, reg, sessionID); found {
		t.Errorf("after a deregistration its check passed %s's row holds %v, want no row", sessionID, after)
	}
}

func TestCheckedDeregistrationKeepsASupersededRolesLane(t *testing.T) {
	t.Parallel()
	const role, holder = "legion-controller", "ses_checked_deregister_superseded"
	reg := releasableRoleClaim(t, role, holder, roleClaimInstance)
	claim := storedRoleClaim(t, reg, role)
	if claim.HolderEpoch() <= 1 {
		t.Fatalf("claim epoch = %d, want an epoch above 1", claim.HolderEpoch())
	}
	release := releasedByItsProcess
	release.HolderEpochs = HolderEpochs{role: 1}
	lane := contracts.RoleTopicPrefix + role
	ctx := t.Context()

	if _, err := reg.RemoveChecked(ctx, holder, nil, release, refuse(nil), nil); !errors.Is(err, errCheckRefused) {
		t.Fatalf("refused deregistration: %v, want %v", err, errCheckRefused)
	}
	assertInterestTopicsForSession(t, reg, holder, releaseKeptTopic, lane)

	removed, err := reg.RemoveChecked(ctx, holder, nil, release, func(context.Context) error { return nil }, nil)
	if err != nil || len(removed.Removed) != 0 || !slices.Equal(removed.Superseded, []string{role}) {
		t.Fatalf("deregistration = %+v, %v; want only %s superseded", removed, err, role)
	}
	assertInterestTopicsForSession(t, reg, holder, lane)
	if got := storedRoleClaim(t, reg, role); got.Revision != claim.Revision {
		t.Errorf("superseded release changed the claim revision from %d to %d", claim.Revision, got.Revision)
	}
}

func TestARemovalChecksAuthorityAgainAfterAnInterestConflict(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	reg, kv := coldRegistry(t, conn)
	const (
		id     = "ses_interest_removal_authority"
		remove = "notifications.team.remove"
		keep   = "notifications.team.keep"
		added  = "notifications.team.added"
	)
	putInterest(t, kv, Interest{SessionID: id, MachineID: "m1", Topics: []string{remove, keep}}, reg.now)
	var authorityLost atomic.Bool
	winner := []string{remove, keep, added}
	racing := &racingInterestWrite{
		KeyValue: kv,
		beforeFirstWrite: func() {
			putInterest(t, kv, Interest{SessionID: id, MachineID: "m1", Topics: winner}, reg.now)
			authorityLost.Store(true)
		},
	}
	useKV(t, reg, racing)
	authority := RoleReleaseAuthority{BeforeWrite: func(context.Context) error {
		if authorityLost.Load() {
			return errCheckRefused
		}
		return nil
	}}
	var sent checkedRowSends
	_, err := reg.Remove(t.Context(), id, []string{remove}, authority, &sent)
	if !errors.Is(err, errCheckRefused) {
		t.Errorf("remove after authority changed: %v; want the check's refusal", err)
	}
	if got := sent.writes.Load(); got != 1 {
		t.Errorf("removal sent %d writes; want only the first write that lost the conflict", got)
	}
	if after, found := bucketTopics(t, reg, id); !found || !slices.Equal(after, winner) {
		t.Errorf("interest row after refused retry: %v (found %v); want %v", after, found, winner)
	}
}

func TestACheckedRegistrationReportsItsStoredRevisionAndCountsItsUndo(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	reg := openRegistry(t, conn)
	ctx := t.Context()
	const sessionID = "ses_checked_registration_revision"
	topics := []string{"notifications.dispatch.issue.ACME.ACME-1.>"}
	item := Interest{SessionID: sessionID, MachineID: "example-host"}
	plan, err := reg.PlanInterest(ctx, sessionID, topics)
	if err != nil {
		t.Fatal(err)
	}
	var sent checkedRowSends
	row, revision, write, err := reg.UpsertPlannedWrite(ctx, item, plan, &sent)
	if err != nil || revision == 0 || !slices.Equal(row.Topics, topics) {
		t.Fatalf("write the registration: row %+v at revision %d, error %v; want topics %v at a nonzero revision", row, revision, err, topics)
	}
	_, storedRevision, err := reg.RefreshAt(ctx, sessionID)
	if err != nil || storedRevision != revision {
		t.Fatalf("read the stored registration at revision %d: %v; want the returned revision %d", storedRevision, err, revision)
	}
	plan, err = reg.PlanInterest(ctx, sessionID, topics)
	if err != nil {
		t.Fatal(err)
	}
	_, unchangedRevision, skipped, err := reg.UpsertPlannedWrite(ctx, item, plan, &sent)
	if err != nil || unchangedRevision != revision {
		t.Fatalf("repeat the registration: revision %d, error %v; want unchanged revision %d", unchangedRevision, err, revision)
	}
	reg.TakeBack(ctx, skipped)
	if got := sent.writes.Load(); got != 1 {
		t.Errorf("the registration and its unchanged repeat sent %d writes, want only the first write", got)
	}
	reg.TakeBack(ctx, write)
	if after, found := bucketTopics(t, reg, sessionID); found {
		t.Errorf("after taking back the registration, %s's row holds %v, want no row", sessionID, after)
	}
	if got := sent.writes.Load(); got != 2 {
		t.Errorf("the registration and undo sent %d writes, want the checked write and the delete", got)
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
	if _, _, err := reg.SetRole(holder, machineID, held, false); err != nil {
		t.Fatalf("seed %s's claim of %s: %v", holder, held, err)
	}
	if _, err := reg.Upsert(Interest{SessionID: claimant, MachineID: machineID}, []string{"notifications.dispatch.issue.ACME.ACME-1.>"}); err != nil {
		t.Fatalf("register %s: %v", claimant, err)
	}
	before, err := reg.roleKV.Legacy().Get(held)
	if err != nil {
		t.Fatalf("read %s's claim: %v", held, err)
	}
	var unheldEpoch uint64
	for _, role := range []string{held, unheld} {
		_, _, err := reg.SetRoleWithPrevious(context.Background(), RoleClaimRequest{
			SessionID: claimant, MachineID: machineID, ClientInstanceID: roleClaimInstance, Role: role,
			AfterWrite: func(ctx context.Context) error {
				if role == unheld {
					claim, err := reg.RoleClaimFromLeader(ctx, unheld)
					if err != nil || claim.HolderEpoch() == 0 {
						t.Errorf("read the stored unchecked claim: %+v, %v", claim, err)
					}
					unheldEpoch = claim.HolderEpoch()
				}
				return errCheckRefused
			},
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
	marker, err := reg.roles().ReadFromLeader(context.Background(), unheld)
	if err != nil || marker.Kind != bus.LeaderMarker || marker.Header.Get(roleEpochHeader) != strconv.FormatUint(unheldEpoch, 10) {
		t.Errorf("undo marker = %+v, %v; want the refused claim's epoch %d", marker, err, unheldEpoch)
	}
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
		if _, _, err := reg.SetRole(winner, machineID, role, false); err != nil {
			t.Errorf("the claim that lands over the refused one: %v", err)
		}
	}
	_, _, err := reg.SetRoleWithPrevious(context.Background(), RoleClaimRequest{
		SessionID: claimant, MachineID: machineID, ClientInstanceID: roleClaimInstance, Role: role, AfterWrite: refuse(overwrite),
	})
	if !errors.Is(err, errCheckRefused) {
		t.Fatalf("a claim of %s its check refused answered %v, want the check's refusal", role, err)
	}
	assertRoleHolder(t, reg, role, winner)
}

// lostRoleWriteJS lets the real bucket take the first claim write but drops its acknowledgement.
// Later writes, including a take-back, reach the bucket without fault injection.
type lostRoleWriteJS struct {
	jetstream.KeyValue
	beforeFirst func(string) error
	updates     int
	revision    uint64
	err         error
}

func (kv *lostRoleWriteJS) Update(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	kv.updates++
	if kv.updates > 1 {
		return kv.KeyValue.Update(ctx, key, value, last)
	}
	if kv.beforeFirst != nil {
		if err := kv.beforeFirst(key); err != nil {
			return 0, err
		}
	}
	kv.revision, kv.err = kv.KeyValue.Update(ctx, key, value, last)
	return 0, natsgo.ErrTimeout
}

// copyBehindRoleBucket keeps returning the claim the first write replaced on direct reads.
type copyBehindRoleBucket struct {
	natsgo.KeyValue
	behind natsgo.KeyValueEntry
}

func (kv *copyBehindRoleBucket) Get(key string) (natsgo.KeyValueEntry, error) {
	if kv.behind != nil && key == kv.behind.Key() {
		return kv.behind, nil
	}
	return kv.KeyValue.Get(key)
}

// A role claim whose write landed and whose answer was lost is checked though a copy of the role
// bucket behind its leader still answers the claim it replaced. Only the leader shows the
// grant that must be checked and undone.
func TestALostAnswerOfARoleClaimIsCheckedThoughACopyBehindTheLeaderAnswersTheClaimItReplaced(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	reg := openRegistry(t, conn)
	const (
		role      = "check-copy-behind-role"
		holder    = "ses_copy_behind_holder"
		claimant  = "ses_copy_behind_claimant"
		machineID = "example-host"
	)
	if _, _, err := reg.SetRole(holder, machineID, role, false); err != nil {
		t.Fatalf("seed %s's claim of %s: %v", holder, role, err)
	}
	base := reg.roles()
	before, err := base.ReadFromLeader(context.Background(), role)
	if err != nil {
		t.Fatalf("read %s's claim from the leader: %v", role, err)
	}
	var lost *lostRoleWriteJS
	behind := swapRoleBucketHandle(t, reg, func(legacy natsgo.KeyValue) *copyBehindRoleBucket {
		return &copyBehindRoleBucket{KeyValue: legacy}
	}, func(inner jetstream.KeyValue, behind *copyBehindRoleBucket) jetstream.KeyValue {
		lost = &lostRoleWriteJS{KeyValue: inner, beforeFirst: func(key string) error {
			var err error
			behind.behind, err = behind.KeyValue.Get(key)
			return err
		}}
		return lost
	})
	checked := 0
	_, _, err = reg.SetRoleWithPrevious(context.Background(), RoleClaimRequest{
		SessionID: claimant, MachineID: machineID, ClientInstanceID: roleClaimInstance, Role: role,
		AfterWrite: func(context.Context) error { checked++; return errCheckRefused },
	})

	if lost.updates == 0 || lost.err != nil || lost.revision == 0 || behind.behind == nil {
		t.Fatalf("the claim made %d updates; first revision %d, error %v, prior claim %v; want a landed write over a claim", lost.updates, lost.revision, lost.err, behind.behind)
	}
	if copied, decodeErr := DecodeRoleClaim(behind.behind.Value()); decodeErr != nil || copied.HolderSessionID != holder {
		t.Fatalf("the copy behind the leader holds %s (%v), want %s's claim: the race shows nothing", behind.behind.Value(), decodeErr, holder)
	}
	if !errors.Is(err, errCheckRefused) || checked != 1 {
		t.Errorf("the claim whose answer was lost answered %v, having run its check %d times; want the check's refusal from one run: the leader holds the claim it wrote", err, checked)
	}
	after, err := base.ReadFromLeader(context.Background(), role)
	if err != nil {
		t.Fatalf("read %s's claim from the leader after the claim: %v", role, err)
	}
	if !bytes.Equal(after.Value, before.Value) {
		t.Errorf("after the claim the leader holds %s for %s, want %s's claim as it stood: %s", after.Value, role, holder, before.Value)
	}
	if holdsTopic(t, reg, claimant, role) {
		t.Errorf("the refused claimant %s kept role %s's topic", claimant, role)
	}
}

// unconfirmedClaimBucket fails leader lookups only after the claim write.
type unconfirmedClaimBucket struct {
	natsgo.KeyValue
	base        bus.KeyValue
	write       *lostRoleWriteJS
	leaderReads int
}

func (kv *unconfirmedClaimBucket) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	if kv.write.updates == 0 {
		return kv.base.NewestFromLeader(ctx, key)
	}
	kv.leaderReads++
	return nil, natsgo.ErrNoResponders
}

// Without an answer from the leader, a checked write must not be reported as a success,
// even if the role bucket actually stored the grant.
func TestALostAnswerOfARoleClaimIsNotSuccessWhenTheLeaderReadFails(t *testing.T) {
	for name, soft := range map[string]bool{"hard": false, "soft": true} {
		t.Run(name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			reg := openRegistry(t, conn)
			const (
				role      = "check-unconfirmed-own-grant"
				holder    = "ses_unconfirmed_prior_holder"
				claimant  = "ses_unconfirmed_claimant"
				machineID = "example-host"
			)
			if _, _, err := reg.SetRole(holder, machineID, role, false); err != nil {
				t.Fatalf("seed %s's claim of %s: %v", holder, role, err)
			}
			base := reg.roles()
			lost := swapRoleBucketHandle(t, reg, func(legacy natsgo.KeyValue) *unconfirmedClaimBucket {
				return &unconfirmedClaimBucket{KeyValue: legacy, base: base}
			}, func(inner jetstream.KeyValue, handle *unconfirmedClaimBucket) jetstream.KeyValue {
				handle.write = &lostRoleWriteJS{KeyValue: inner}
				return handle.write
			})
			checked := 0
			_, _, err := reg.SetRoleWithPrevious(context.Background(), RoleClaimRequest{
				SessionID: claimant, MachineID: machineID, ClientInstanceID: roleClaimInstance, Role: role,
				Soft: soft, Supersedable: []string{holder},
				AfterWrite: func(context.Context) error { checked++; return errCheckRefused },
			})

			if lost.write.updates != 1 || lost.write.err != nil || lost.write.revision == 0 {
				t.Fatalf("the claim made %d updates, answered revision %d, %v; want one that landed", lost.write.updates, lost.write.revision, lost.write.err)
			}
			if lost.leaderReads != 1 {
				t.Fatalf("the claim made %d failed leader lookups; want one", lost.leaderReads)
			}
			if !errors.Is(err, natsgo.ErrTimeout) {
				t.Errorf("the unconfirmed claim answered %v after running its required check %d times, want its write's timeout, not unchecked success", err, checked)
			}
			if checked != 0 {
				t.Errorf("the unconfirmed claim ran its check %d times, want none without the leader's confirmation", checked)
			}
			after, readErr := base.ReadFromLeader(context.Background(), role)
			if readErr != nil {
				t.Fatalf("read %s's claim from the real leader: %v", role, readErr)
			}
			claim, decodeErr := DecodeRoleClaim(after.Value)
			if decodeErr != nil || after.Revision != lost.write.revision || claim.HolderSessionID != claimant || claim.ClientInstanceID != roleClaimInstance || claim.GrantID == "" {
				t.Errorf("the leader holds %s at revision %d (%v), want the unconfirmed grant for %s and %s at revision %d",
					after.Value, after.Revision, decodeErr, claimant, roleClaimInstance, lost.write.revision)
			}
			if !holdsTopic(t, reg, claimant, role) {
				t.Errorf("the unconfirmed claimant %s lost the topic of the role its stored grant still holds", claimant)
			}
		})
	}
}

// lostCheckedWrite is an interest bucket that loses the answer of every update made under a
// Nats-Msg-Id, the head of a checked write (putInterestLanded): the update is made through base,
// the handle it wraps, with before and after hooks around the update. The caller gets a timeout
// rather than the bucket's answer.
// It keeps how many updates it made, what the last one sent and what the
// bucket answered it. Every other call is the wrapped handle's own, so a write no caller checks
// is made as nats.go makes it, under no id.
type lostCheckedWrite struct {
	natsgo.KeyValue
	base          bus.KeyValue
	before, after func()
	updates       int
	sent          []byte
	revision      uint64
	err           error
}

func (kv *lostCheckedWrite) UpdateWithMsgID(key string, value []byte, last uint64, msgID string) (uint64, error) {
	kv.updates++
	if kv.before != nil {
		kv.before()
	}
	kv.sent = slices.Clone(value)
	kv.revision, kv.err = kv.base.UpdateWithMsgID(context.Background(), key, value, last, msgID)
	if kv.after != nil {
		kv.after()
	}
	return 0, natsgo.ErrTimeout
}

// The topics of the row the removals of a lost answer's cases start from: each removes goneTopic,
// and keptTopic is the row's topic once the first has.
const (
	goneTopic = "notifications.dispatch.issue.ACME.ACME-1.>"
	keptTopic = "notifications.dispatch.issue.ACME.ACME-2.>"
)

// identicalRemovals is a cold registry (coldRegistry) whose clock stands still, so every write of
// a row stamps it in one millisecond and two removals of goneTopic from sessionID's row store the
// very same bytes, writing its interest rows through the lostCheckedWrite it answers, over the
// handle it was opened with, by a watcher that is never started either; and sessionID's row holds
// goneTopic and keptTopic.
func identicalRemovals(t *testing.T, conn *natsgo.Conn, sessionID string) (*Registry, *lostCheckedWrite) {
	t.Helper()
	reg, _ := coldRegistry(t, conn)
	frozen := time.Now()
	reg.now = func() time.Time { return frozen }
	base := reg.watcher.KV()
	lost := &lostCheckedWrite{KeyValue: base.Legacy(), base: base}
	reg.watcher = kvwatch.New("interest registry", bus.NewKeyValue(lost, base.WatchHandle(), base.Streams()), interestCache{reg})
	if _, err := reg.Upsert(Interest{SessionID: sessionID, MachineID: "example-host"}, []string{goneTopic, keptTopic}); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	return reg, lost
}

// assertLaterRowStands fails t unless the checked removal of sessionID answered err, its own lost
// answer, having run its check checked times, none, and the row the leader holds is still theirs,
// another removal's, at its revision and with its value.
func assertLaterRowStands(t *testing.T, base bus.KeyValue, sessionID string, theirs bus.LeaderEntry, err error, checked int) {
	t.Helper()
	if !errors.Is(err, natsgo.ErrTimeout) || errors.Is(err, errCheckRefused) {
		t.Errorf("the checked removal answered %v, want its own lost answer (%v): the row the leader holds is no write of its own", err, natsgo.ErrTimeout)
	}
	if checked != 0 {
		t.Errorf("the checked removal ran its check %d times, want none: it holds no landed write to check", checked)
	}
	after, readErr := base.ReadFromLeader(context.Background(), sessionID)
	if readErr != nil {
		t.Fatalf("read %s's row from the leader after the checked removal: %v", sessionID, readErr)
	}
	if after.Revision != theirs.Revision || !bytes.Equal(after.Value, theirs.Value) {
		t.Errorf("after the checked removal %s's row is %s at revision %d, want the other removal's %s at revision %d: the take-back wrote over another writer's row",
			sessionID, after.Value, after.Revision, theirs.Value, theirs.Revision)
	}
}

// A checked removal whose write landed and whose answer was lost takes back no row a later writer
// stored, though that writer stored its very bytes: a removal of the same topic that no check
// guards, as an in-house unsubscribe of the session is, finds the topic already gone and writes
// the row it found again, stamped in the same millisecond. The checked removal's head is told by
// the id it was stored under, not by its bytes (putInterestLanded, landedRow), so the row the
// leader holds is the later writer's: the checked removal answers its own lost answer and runs no
// check, and the later row keeps its revision and its value. Control: matched by its bytes alone,
// the checked removal reads the later row as its own write, its check refuses it, and the take-back
// writes the row from before both over the later writer's.
func TestALostAnswerOfACheckedRemovalTakesBackNoIdenticalRowWrittenOverIt(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	const sessionID = "ses_lost_answer_identical_later_row"
	reg, lost := identicalRemovals(t, conn, sessionID)
	ctx := context.Background()
	var (
		landed, theirs                  bus.LeaderEntry
		landedErr, removeErr, theirsErr error
	)
	lost.after = func() {
		landed, landedErr = lost.base.ReadFromLeader(ctx, sessionID)
		_, removeErr = reg.Remove(ctx, sessionID, []string{goneTopic}, RoleReleaseAuthority{}, nil)
		theirs, theirsErr = lost.base.ReadFromLeader(ctx, sessionID)
	}
	checked := 0
	_, err := reg.RemoveChecked(ctx, sessionID, []string{goneTopic}, RoleReleaseAuthority{}, func(context.Context) error {
		checked++
		return errCheckRefused
	}, nil)

	if lost.updates != 1 || lost.err != nil || lost.revision == 0 {
		t.Fatalf("the checked removal made %d updates under an id, the last answered revision %d, %v; want one that landed", lost.updates, lost.revision, lost.err)
	}
	if landedErr != nil || removeErr != nil || theirsErr != nil {
		t.Fatalf("read the checked removal's row (%v), make the other removal (%v) and read its row (%v)", landedErr, removeErr, theirsErr)
	}
	if landed.Revision != lost.revision || landed.Header.Get(natsgo.MsgIdHdr) == "" {
		t.Fatalf("the checked removal's head reads %+v at the leader, want revision %d under an id of its own", landed, lost.revision)
	}
	if theirsID := theirs.Header.Get(natsgo.MsgIdHdr); !bytes.Equal(theirs.Value, landed.Value) || theirs.Revision == landed.Revision || theirsID != "" {
		t.Fatalf("the other removal's row reads %s at revision %d under id %q, want the checked removal's very bytes %s at a revision other than its %d, under no id: the race shows nothing",
			theirs.Value, theirs.Revision, theirsID, landed.Value, landed.Revision)
	}
	assertLaterRowStands(t, lost.base, sessionID, theirs, err, checked)
}

// A checked removal whose compare-and-swap another removal beat, and whose refusal never came,
// takes back nothing either, though the writer that beat it stored its very bytes: the same
// removal, guarded by no check, landed first at the revision the checked one read and wrote the
// row the checked one would. The checked removal stored nothing, and the head the leader holds
// carries no id of its, so it answers its own lost answer, runs no check, and the row that beat it
// stands. Control: as for a row written over a landed one.
func TestALostRefusalOfACheckedRemovalTakesBackNoIdenticalRowThatBeatIt(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	const sessionID = "ses_lost_refusal_identical_row"
	reg, lost := identicalRemovals(t, conn, sessionID)
	ctx := context.Background()
	var (
		theirs               bus.LeaderEntry
		removeErr, theirsErr error
	)
	lost.before = func() {
		_, removeErr = reg.Remove(ctx, sessionID, []string{goneTopic}, RoleReleaseAuthority{}, nil)
		theirs, theirsErr = lost.base.ReadFromLeader(ctx, sessionID)
	}
	checked := 0
	_, err := reg.RemoveChecked(ctx, sessionID, []string{goneTopic}, RoleReleaseAuthority{}, func(context.Context) error {
		checked++
		return errCheckRefused
	}, nil)

	if lost.updates != 1 || !bus.IsCASConflict(lost.err) || lost.revision != 0 {
		t.Fatalf("the checked removal made %d updates under an id, the last answered revision %d, %v; want one the bucket refused as a conflict", lost.updates, lost.revision, lost.err)
	}
	if removeErr != nil || theirsErr != nil {
		t.Fatalf("make the other removal (%v) and read its row (%v)", removeErr, theirsErr)
	}
	if theirsID := theirs.Header.Get(natsgo.MsgIdHdr); !bytes.Equal(theirs.Value, lost.sent) || theirs.Revision == 0 || theirsID != "" {
		t.Fatalf("the other removal's row reads %s at revision %d under id %q, want the very bytes %s the checked removal sent, which stored at no revision, under no id: the race shows nothing",
			theirs.Value, theirs.Revision, theirsID, lost.sent)
	}
	assertLaterRowStands(t, lost.base, sessionID, theirs, err, checked)
}
