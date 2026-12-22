// A write whose standing rests on another bucket's record is checked once it landed (WriteCheck),
// and one its check refuses is written back at the revision it landed at: an unsubscribe's
// interest row (RemoveChecked) and a role claim's record (RoleClaimRequest.AfterWrite). These cases
// hold the undo, a write another writer landed over the refused one, and a check that passes; for a
// role claim whose answer was lost, a copy of the bucket behind its leader that still answers the
// claim it replaced, and a failed leader read followed by a direct get of its own unchecked grant;
// and for a checked removal whose answer was lost, another writer's row of the very same bytes,
// which is no write of the checked removal's to take back.

package store

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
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

// copyBehindRoleBucket is a role bucket a copy behind the bucket's leader answers direct gets of
// once a claim's write has landed, which loses that write's answer: its first update is made
// through the bucket it wraps, after a read of the record that update replaces, which the copy holds
// from then on, and is answered natsgo.ErrTimeout, a wait whose answer did not come, whatever the
// bucket answered. Each direct get of that key after it answers that record (Get), and each read
// from the leader reaches the real stream, so the leader holds the claim. Every later update, the
// undo of a claim its check refused among them, is the bucket's own. It keeps what the first
// update's write answered.
type copyBehindRoleBucket struct {
	natsgo.KeyValue
	behind   natsgo.KeyValueEntry
	updates  int
	revision uint64
	err      error
}

func (kv *copyBehindRoleBucket) Update(key string, value []byte, last uint64) (uint64, error) {
	kv.updates++
	if kv.updates > 1 {
		return kv.KeyValue.Update(key, value, last)
	}
	behind, err := kv.KeyValue.Get(key)
	if err != nil {
		return 0, err
	}
	kv.behind = behind
	kv.revision, kv.err = kv.KeyValue.Update(key, value, last)
	return 0, natsgo.ErrTimeout
}

func (kv *copyBehindRoleBucket) Get(key string) (natsgo.KeyValueEntry, error) {
	if kv.behind != nil && key == kv.behind.Key() {
		return kv.behind, nil
	}
	return kv.KeyValue.Get(key)
}

// A role claim whose write landed and whose answer was lost is checked though a copy of the role
// bucket behind its leader still answers the claim it replaced: the read that tells whether the
// write landed is the leader's (landedClaim), which holds the claim under this call's grant id, so
// its check runs once and refuses it, the claim it replaced is written back byte for byte, and the
// claimant's row loses the role's topic. Control: read by a direct get, the copy answers the earlier
// holder's claim, so the claim answers its write's lost answer, runs no check, and stands.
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
	if _, err := reg.SetRole(holder, machineID, role, false); err != nil {
		t.Fatalf("seed %s's claim of %s: %v", holder, role, err)
	}
	base := reg.roles()
	before, err := base.ReadFromLeader(context.Background(), role)
	if err != nil {
		t.Fatalf("read %s's claim from the leader: %v", role, err)
	}
	behind := &copyBehindRoleBucket{KeyValue: base.Legacy()}
	reg.roleKV = bus.NewKeyValue(behind, base.WatchHandle(), base.Streams())
	checked := 0
	_, err = reg.SetRoleWithPrevious(context.Background(), RoleClaimRequest{
		SessionID: claimant, MachineID: machineID, ClientInstanceID: roleClaimInstance, Role: role,
		AfterWrite: func(context.Context) error { checked++; return errCheckRefused },
	})

	if behind.updates == 0 || behind.err != nil || behind.revision == 0 {
		t.Fatalf("the claim made %d updates, the first answered revision %d, %v; want one that landed", behind.updates, behind.revision, behind.err)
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

// unconfirmedClaimBucket loses each update's answer after writing it to the real bucket, fails
// leader lookups, and records the direct get made after a failed leader lookup. It keeps the
// update's real answer so the test can show that the unchecked grant really landed.
type unconfirmedClaimBucket struct {
	natsgo.KeyValue
	updates     int
	revision    uint64
	err         error
	leaderReads int
	direct      natsgo.KeyValueEntry
}

func (kv *unconfirmedClaimBucket) Update(key string, value []byte, last uint64) (uint64, error) {
	kv.updates++
	kv.revision, kv.err = kv.KeyValue.Update(key, value, last)
	return 0, natsgo.ErrTimeout
}

func (kv *unconfirmedClaimBucket) NewestFromLeader(context.Context, string) (natsgo.KeyValueEntry, error) {
	kv.leaderReads++
	return nil, natsgo.ErrNoResponders
}

func (kv *unconfirmedClaimBucket) Get(key string) (natsgo.KeyValueEntry, error) {
	entry, err := kv.KeyValue.Get(key)
	if kv.leaderReads > 0 {
		kv.direct = entry
	}
	return entry, err
}

// A lost-answer claim whose leader lookup fails cannot report its own grant as a concurrent
// success just because a direct get finds that grant under the same session and process: its
// required check never ran. Hard and soft claims answer the write's timeout and leave the
// unconfirmed grant standing. Control: remove SetRoleWithPrevious's !landed own-grant refusal;
// both claims then answer success without running their required check.
func TestALostAnswerOfARoleClaimIsNotSuccessWhenTheLeaderReadFailsThoughADirectGetFindsItsOwnGrant(t *testing.T) {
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
			if _, err := reg.SetRole(holder, machineID, role, false); err != nil {
				t.Fatalf("seed %s's claim of %s: %v", holder, role, err)
			}
			base := reg.roles()
			lost := &unconfirmedClaimBucket{KeyValue: base.Legacy()}
			reg.roleKV = bus.NewKeyValue(lost, base.WatchHandle(), base.Streams())
			checked := 0
			_, err := reg.SetRoleWithPrevious(context.Background(), RoleClaimRequest{
				SessionID: claimant, MachineID: machineID, ClientInstanceID: roleClaimInstance, Role: role,
				Soft: soft, Supersedable: []string{holder},
				AfterWrite: func(context.Context) error { checked++; return errCheckRefused },
			})

			if lost.updates != 1 || lost.err != nil || lost.revision == 0 {
				t.Fatalf("the claim made %d updates, answered revision %d, %v; want one that landed", lost.updates, lost.revision, lost.err)
			}
			if lost.leaderReads != 1 || lost.direct == nil {
				t.Fatalf("the claim made %d failed leader lookups and its later direct get saw %v; want one failed lookup followed by its own grant", lost.leaderReads, lost.direct)
			}
			claim, decodeErr := DecodeRoleClaim(lost.direct.Value())
			if decodeErr != nil || lost.direct.Revision() != lost.revision || claim.HolderSessionID != claimant || claim.ClientInstanceID != roleClaimInstance || claim.GrantID == "" {
				t.Fatalf("the direct get after the failed leader lookup saw %s at revision %d (%v), want this call's grant at revision %d naming %s and process %s",
					lost.direct.Value(), lost.direct.Revision(), decodeErr, lost.revision, claimant, roleClaimInstance)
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
			if after.Revision != lost.revision || !bytes.Equal(after.Value, lost.direct.Value()) {
				t.Errorf("the leader holds %s at revision %d, want the unconfirmed grant %s at revision %d left standing",
					after.Value, after.Revision, lost.direct.Value(), lost.revision)
			}
			if !holdsTopic(t, reg, claimant, role) {
				t.Errorf("the unconfirmed claimant %s lost the topic of the role its stored grant still holds", claimant)
			}
		})
	}
}

// lostCheckedWrite is an interest bucket that loses the answer of every update made under a
// Nats-Msg-Id, the head of a checked write (putInterestLanded): the update is made through base,
// the handle it wraps (bus.MsgIDUpdates), with before run ahead of it and after once the bucket
// answered it, and is then answered natsgo.ErrTimeout, a wait whose answer did not come, whatever
// the bucket answered. It keeps how many such updates it made, what the last one sent and what the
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
		_, removeErr = reg.Remove(ctx, sessionID, []string{goneTopic}, RoleReleaseAuthority{})
		theirs, theirsErr = lost.base.ReadFromLeader(ctx, sessionID)
	}
	checked := 0
	_, err := reg.RemoveChecked(ctx, sessionID, []string{goneTopic}, RoleReleaseAuthority{}, func(context.Context) error {
		checked++
		return errCheckRefused
	})

	if lost.updates != 1 || lost.err != nil || lost.revision == 0 {
		t.Fatalf("the checked removal made %d updates under an id, the last answered revision %d, %v; want one that landed", lost.updates, lost.revision, lost.err)
	}
	if landedErr != nil || removeErr != nil || theirsErr != nil {
		t.Fatalf("read the checked removal's row (%v), make the other removal (%v) and read its row (%v)", landedErr, removeErr, theirsErr)
	}
	if landed.Revision != lost.revision || landed.MsgID == "" {
		t.Fatalf("the checked removal's head reads %+v at the leader, want revision %d under an id of its own", landed, lost.revision)
	}
	if !bytes.Equal(theirs.Value, landed.Value) || theirs.Revision == landed.Revision || theirs.MsgID != "" {
		t.Fatalf("the other removal's row reads %s at revision %d under id %q, want the checked removal's very bytes %s at a revision other than its %d, under no id: the race shows nothing",
			theirs.Value, theirs.Revision, theirs.MsgID, landed.Value, landed.Revision)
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
		_, removeErr = reg.Remove(ctx, sessionID, []string{goneTopic}, RoleReleaseAuthority{})
		theirs, theirsErr = lost.base.ReadFromLeader(ctx, sessionID)
	}
	checked := 0
	_, err := reg.RemoveChecked(ctx, sessionID, []string{goneTopic}, RoleReleaseAuthority{}, func(context.Context) error {
		checked++
		return errCheckRefused
	})

	if lost.updates != 1 || !bus.IsCASConflict(lost.err) || lost.revision != 0 {
		t.Fatalf("the checked removal made %d updates under an id, the last answered revision %d, %v; want one the bucket refused as a conflict", lost.updates, lost.revision, lost.err)
	}
	if removeErr != nil || theirsErr != nil {
		t.Fatalf("make the other removal (%v) and read its row (%v)", removeErr, theirsErr)
	}
	if !bytes.Equal(theirs.Value, lost.sent) || theirs.Revision == 0 || theirs.MsgID != "" {
		t.Fatalf("the other removal's row reads %s at revision %d under id %q, want the very bytes %s the checked removal sent, which stored at no revision, under no id: the race shows nothing",
			theirs.Value, theirs.Revision, theirs.MsgID, lost.sent)
	}
	assertLaterRowStands(t, lost.base, sessionID, theirs, err, checked)
}
