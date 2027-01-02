package store

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testwait"
)

type lateKeyWrite struct {
	natsgo.KeyValue

	key    string
	late   func()
	writes int
}

func (kv *lateKeyWrite) Put(key string, value []byte) (uint64, error) {
	kv.before(key)
	return kv.KeyValue.Put(key, value)
}

func (kv *lateKeyWrite) Create(key string, value []byte) (uint64, error) {
	kv.before(key)
	return kv.KeyValue.Create(key, value)
}

func (kv *lateKeyWrite) Update(key string, value []byte, revision uint64) (uint64, error) {
	kv.before(key)
	return kv.KeyValue.Update(key, value, revision)
}

func (kv *lateKeyWrite) before(key string) {
	if key != kv.key {
		return
	}
	kv.writes++
	if kv.writes == 1 {
		kv.late()
	}
}

func createdAndDeleted(t *testing.T, raw natsgo.KeyValue, key string, value []byte) {
	t.Helper()
	if _, err := raw.Put(key, value); err != nil {
		t.Fatalf("another writer stores %s: %v", key, err)
	}
	if err := raw.Delete(key); err != nil {
		t.Fatalf("another writer deletes %s: %v", key, err)
	}
}

func TestALatePlannedInterestWriteIsRefusedOverADeleteMadeAfterItsPlan(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	reg, kv := coldRegistry(t, conn)
	const sessionID = "ses_late_interest"
	topics := []string{contracts.LegacyAgentSubject(sessionID), "notifications.team.late"}

	plan, err := reg.PlanInterest(context.Background(), sessionID, topics)
	if err != nil {
		t.Fatalf("plan the registration of %s: %v", sessionID, err)
	}
	if plan.Revision != 0 {
		t.Fatalf("the plan of %s read revision %d; the row needs a key that holds no entry", sessionID, plan.Revision)
	}
	late := &lateKeyWrite{KeyValue: kv, key: sessionID, late: func() {
		createdAndDeleted(t, kv, sessionID, []byte(`{"session_id":"`+sessionID+`","topics":["notifications.team.other"]}`))
	}}
	handle, err := bus.WrapKeyValue(conn, late)
	if err != nil {
		t.Fatalf("wrap the bucket the late write goes through: %v", err)
	}
	reg.watcher = kvwatch.New("interest registry", withTwin(late, handle), interestCache{reg})

	row, _, err := reg.UpsertPlanned(context.Background(), Interest{SessionID: sessionID, MachineID: "m1"}, plan, nil)
	if late.writes == 0 {
		t.Fatal("the planned write never reached the bucket, so nothing overtook it")
	}
	if entry, getErr := kv.Get(sessionID); !errors.Is(getErr, natsgo.ErrKeyNotFound) {
		t.Fatalf("the bucket holds %s's record at revision %d (%s) after its late planned write (answered %+v, %v): the write planned on no entry landed over the delete made after its plan",
			sessionID, entry.Revision(), entry.Value(), row, err)
	}
	if !errors.Is(err, bus.ErrWriteUnknown) || errors.Is(err, ErrInterestPlanConflict) || bus.IsCASConflict(err) || row.SessionID != "" {
		t.Fatalf("the late planned write answered %+v (%v), want %v alone and no row: the stream refused it and the subject holds no value, so it neither landed nor lost to another writer's row", row, err, bus.ErrWriteUnknown)
	}
	if cached, ok := reg.Cached(sessionID); ok {
		t.Fatalf("the registry holds %s's row %+v after its late planned write answered %v: a write whose answer is unknown was kept as written", sessionID, cached, err)
	}

	next, err := reg.PlanInterest(context.Background(), sessionID, topics)
	if err != nil {
		t.Fatalf("plan the next registration of %s: %v", sessionID, err)
	}
	if next.Revision == 0 {
		t.Fatalf("the next registration's plan read revision 0; its write would be refused over the delete marker for good")
	}
	if _, _, err := reg.UpsertPlanned(context.Background(), Interest{SessionID: sessionID, MachineID: "m1"}, next, nil); err != nil {
		t.Fatalf("the next registration's write, planned over the delete at revision %d: %v", next.Revision, err)
	}
	if _, err := kv.Get(sessionID); err != nil {
		t.Fatalf("the bucket holds no record of %s after the next registration's write: %v", sessionID, err)
	}
}

func TestALateSoftClaimIsRefusedOverAReleaseMadeAfterItsRead(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	reg, _ := coldRegistry(t, conn)
	const (
		role     = "legion-reviewer"
		claimant = "ses_late_claimant"
		other    = "ses_claimed_and_released"
	)
	raw := reg.roleKV.Legacy()
	late := &lateKeyWrite{KeyValue: raw, key: role, late: func() {
		createdAndDeleted(t, raw, role, []byte(`{"holder_session_id":"`+other+`"}`))
	}}
	reg.roleKV = withTwin(late, reg.roleKV)

	_, _, err := reg.SetRoleWithPrevious(context.Background(), RoleClaimRequest{
		SessionID: claimant,
		MachineID: "example-host",
		Role:      role,
		Soft:      true,
	})
	if late.writes == 0 {
		t.Fatal("the claim never reached its conditional write, so nothing overtook it")
	}
	if stood := storedRoleClaim(t, reg, role); stood.HolderSessionID != "" {
		t.Fatalf("the role is held by %q at revision %d after the late soft claim (answered %v): the claim read on no record landed over the release made after its read",
			stood.HolderSessionID, stood.Revision, err)
	}
	if !errors.Is(err, bus.ErrWriteUnknown) || errors.Is(err, natsgo.ErrKeyExists) {
		t.Fatalf("the late soft claim answered %v, want the guard's unknown answer (bus.ErrWriteUnknown), never another writer's win", err)
	}
}

func TestALateOutrightClaimOverAReleaseMadeAfterItsReadAnswersItsWriteUnknown(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	reg, _ := coldRegistry(t, conn)
	const (
		role     = "legion-implementer"
		claimant = "ses_late_outright_claimant"
		other    = "ses_claimed_and_released_under_the_outright_claim"
	)
	raw := reg.roleKV.Legacy()
	late := &lateKeyWrite{KeyValue: raw, key: role, late: func() {
		createdAndDeleted(t, raw, role, []byte(`{"holder_session_id":"`+other+`"}`))
	}}
	reg.roleKV = withTwin(late, reg.roleKV)

	_, _, err := reg.SetRoleWithPrevious(context.Background(), RoleClaimRequest{
		SessionID: claimant,
		MachineID: "example-host",
		Role:      role,
	})
	if late.writes == 0 {
		t.Fatal("the claim never reached its write, so nothing overtook it")
	}
	if stood := storedRoleClaim(t, reg, role); stood.HolderSessionID != "" {
		t.Fatalf("the role is held by %q at revision %d after the late outright claim (answered %v): the claim read on no record landed over the release made after its read",
			stood.HolderSessionID, stood.Revision, err)
	}
	if !errors.Is(err, bus.ErrWriteUnknown) || errors.Is(err, natsgo.ErrKeyExists) || errors.Is(err, ErrRoleClaimContended) {
		t.Fatalf("the late outright claim answered %v, want the guard's unknown answer (bus.ErrWriteUnknown), never success, another writer's win or a contended claim", err)
	}
	if row := registeredRow(t, reg, claimant); len(row.Topics) != 0 {
		t.Fatalf("%s's interest record follows %v after its claim answered the unknown, want no topic: only a claim that holds the role keeps its role topic", claimant, row.Topics)
	}
}

type returnedKeyWrite struct {
	*lateKeyWrite
	returned chan struct{}
	once     sync.Once
}

func (kv *returnedKeyWrite) Put(key string, value []byte) (uint64, error) {
	defer kv.back(key)
	return kv.lateKeyWrite.Put(key, value)
}

func (kv *returnedKeyWrite) Create(key string, value []byte) (uint64, error) {
	defer kv.back(key)
	return kv.lateKeyWrite.Create(key, value)
}

func (kv *returnedKeyWrite) Update(key string, value []byte, revision uint64) (uint64, error) {
	defer kv.back(key)
	return kv.lateKeyWrite.Update(key, value, revision)
}

func (kv *returnedKeyWrite) back(key string) {
	if key == kv.key {
		kv.once.Do(func() { close(kv.returned) })
	}
}

// If this test fails because it is brittle, delete it.
func TestALateOutrightClaimItsCallerAbandonedIsRefusedOverAReleaseMadeAfterItsRead(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	reg, _ := coldRegistry(t, conn)
	const (
		role     = "legion-planner"
		claimant = "ses_abandoned_claimant"
		other    = "ses_claimed_and_released"
	)
	ctx, abandon := context.WithCancel(context.Background())
	defer abandon()
	raw := reg.roleKV.Legacy()
	late := &returnedKeyWrite{lateKeyWrite: &lateKeyWrite{KeyValue: raw, key: role, late: func() {
		createdAndDeleted(t, raw, role, []byte(`{"holder_session_id":"`+other+`"}`))
		abandon()
	}}, returned: make(chan struct{})}
	reg.roleKV = withTwin(late, reg.roleKV)

	_, _, err := reg.SetRoleWithPrevious(ctx, RoleClaimRequest{
		SessionID: claimant,
		MachineID: "example-host",
		Role:      role,
	})
	if late.writes == 0 {
		t.Fatal("the claim never reached its write, so nothing overtook it")
	}
	testwait.Receive(t, "the abandoned claim's write to come back from the bucket", late.returned)
	if stood := storedRoleClaim(t, reg, role); stood.HolderSessionID != "" {
		t.Fatalf("the role is held by %q at revision %d after the abandoned outright claim (answered %v): the claim read on no record landed over the release made after its read",
			stood.HolderSessionID, stood.Revision, err)
	}
	if err == nil {
		t.Fatal("the abandoned outright claim answered success")
	}
}

// If this test fails because it is brittle, delete it.
func TestALateConditionalClaimOverAClaimAndItsReleaseAnswersItsWriteUnknown(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	reg, _ := coldRegistry(t, conn)
	const (
		role     = "legion-tester"
		claimant = "ses_late_conditional_claimant"
		other    = "ses_claimed_and_released_again"
	)
	raw := reg.roleKV.Legacy()
	late := &lateKeyWrite{KeyValue: raw, key: role, late: func() {
		createdAndDeleted(t, raw, role, []byte(`{"holder_session_id":"`+other+`"}`))
	}}
	reg.roleKV = withTwin(late, reg.roleKV)

	none := uint64(0)
	_, _, err := reg.SetRoleWithPrevious(context.Background(), RoleClaimRequest{
		SessionID:       claimant,
		MachineID:       "example-host",
		Role:            role,
		IfClaimRevision: &none,
	})
	if late.writes == 0 {
		t.Fatal("the claim never reached its conditional write, so nothing overtook it")
	}
	if err == nil {
		t.Fatal("the late conditional claim answered success: it landed over the release made after its read")
	}
	if stood := storedRoleClaim(t, reg, role); stood.HolderSessionID != "" {
		t.Fatalf("the role is held by %q at revision %d after the late conditional claim (answered %v): it landed over the release made after its read",
			stood.HolderSessionID, stood.Revision, err)
	}
	var mismatch *ErrRoleClaimRevisionMismatch
	if !errors.Is(err, bus.ErrWriteUnknown) || errors.As(err, &mismatch) {
		t.Fatalf("the late conditional claim answered %v, want the guard's unknown answer (bus.ErrWriteUnknown), never a mismatch that says another writer won", err)
	}
}

type unansweredRowWrite struct {
	natsgo.KeyValue

	key    string
	answer error
	held   []heldRowWrite
}

type heldRowWrite struct {
	value    []byte
	revision uint64
}

func (kv *unansweredRowWrite) Update(key string, value []byte, revision uint64) (uint64, error) {
	if kv.holds(key, value, revision) {
		return 0, kv.answer
	}
	return kv.KeyValue.Update(key, value, revision)
}

func (kv *unansweredRowWrite) holds(key string, value []byte, revision uint64) bool {
	if kv.answer == nil || key != kv.key {
		return false
	}
	kv.held = append(kv.held, heldRowWrite{value: slices.Clone(value), revision: revision})
	return true
}

// registryHoldingRowWrites opens a registry whose updates of the session's interest row are kept
// back while answer is set, and answered with it.
func registryHoldingRowWrites(t *testing.T, sessionID string) (*Registry, natsgo.KeyValue, *unansweredRowWrite) {
	t.Helper()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	reg, kv := coldRegistry(t, conn)
	writes := &unansweredRowWrite{KeyValue: kv, key: sessionID}
	handle, err := bus.WrapKeyValue(conn, writes)
	if err != nil {
		t.Fatalf("wrap the bucket the held writes go through: %v", err)
	}
	reg.watcher = kvwatch.New("interest registry", withTwin(writes, handle), interestCache{reg})
	return reg, kv, writes
}

func TestATopicFollowedAgainOutlastsItsRemovalThatGotNoAnswer(t *testing.T) {
	t.Parallel()
	const sessionID, left = "ses_followed_again", "notifications.team.left"
	unfollow := func(ctx context.Context, reg *Registry) error {
		_, err := reg.Remove(ctx, sessionID, []string{left}, RoleReleaseAuthority{}, nil)
		return err
	}
	for _, row := range []struct {
		name   string
		remove func(ctx context.Context, reg *Registry) error
		follow func(t *testing.T, reg *Registry)
	}{
		{name: "a registration", remove: unfollow, follow: func(t *testing.T, reg *Registry) {
			t.Helper()
			upsertOrFail(t, reg, sessionID, left)
		}},
		{name: "a registration, after one whose plan withheld the topic", remove: func(ctx context.Context, reg *Registry) error {
			plan, err := reg.PlanInterest(ctx, sessionID, nil)
			if err != nil {
				return err
			}
			plan.Topics, plan.Withheld = nil, []string{left}
			_, _, err = reg.UpsertPlanned(ctx, Interest{SessionID: sessionID, MachineID: "m1"}, plan, nil)
			return err
		}, follow: func(t *testing.T, reg *Registry) {
			t.Helper()
			upsertOrFail(t, reg, sessionID, left)
		}},
		{name: "a role claim", remove: unfollow, follow: func(t *testing.T, reg *Registry) {
			t.Helper()
			if _, _, err := reg.SetRoleWithPrevious(testwait.Context(t), RoleClaimRequest{SessionID: sessionID, MachineID: "m1", Role: "followed-again", ClientInstanceID: roleClaimInstance}); err != nil {
				t.Fatalf("claim the role for %s: %v", sessionID, err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reg, kv, writes := registryHoldingRowWrites(t, sessionID)
			upsertOrFail(t, reg, sessionID, left)
			row.follow(t, reg)
			writes.answer = natsgo.ErrTimeout
			if err := row.remove(t.Context(), reg); !errors.Is(err, natsgo.ErrTimeout) {
				t.Fatalf("the removal of %s, whose write got no answer, answered %v, want %v", left, err, natsgo.ErrTimeout)
			}
			writes.answer = nil
			if len(writes.held) != 1 {
				t.Fatalf("the removal of %s sent %d writes of the row, want 1", left, len(writes.held))
			}

			row.follow(t, reg)
			late := writes.held[0]
			if revision, err := kv.Update(sessionID, late.value, late.revision); err == nil {
				t.Errorf("the bucket stored the late removal at revision %d, over the row that followed %s again", revision, left)
			}
			stored, followed, err := reg.RefreshAt(context.Background(), sessionID)
			if err != nil || !slices.Contains(stored.Topics, left) {
				t.Errorf("after the late removal %s's row holds %v (%v), want %s, which it followed again", sessionID, stored.Topics, err, left)
			}
			row.follow(t, reg)
			if revision := interestRevision(t, kv, sessionID); revision != followed {
				t.Errorf("the second unchanged follow moved the row from revision %d to %d, want no write: the row's own write ended what the removal left open", followed, revision)
			}
		})
	}
}

func TestARemovalThatTheBucketAnsweredLeavesAnUnchangedRowUnwritten(t *testing.T) {
	t.Parallel()
	const sessionID, left = "ses_removal_answered", "notifications.team.left"
	for _, row := range []struct {
		name         string
		answer, want error
	}{
		{name: "a refusal before the server stored it", answer: bus.ErrRefused, want: bus.ErrRefused},
		{name: "an error of the server", answer: &natsgo.APIError{Code: 503, ErrorCode: 10077, Description: "maximum bytes exceeded"}, want: &natsgo.APIError{Code: 503, ErrorCode: 10077}},
		{name: "lost compare-and-swaps", answer: natsgo.ErrKeyRevisionMismatch, want: ErrInterestTopicsNotRemoved},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reg, kv, writes := registryHoldingRowWrites(t, sessionID)
			upsertOrFail(t, reg, sessionID, left)
			before := interestRevision(t, kv, sessionID)
			writes.answer = row.answer
			if _, err := reg.Remove(context.Background(), sessionID, []string{left}, RoleReleaseAuthority{}, nil); !errors.Is(err, row.want) {
				t.Fatalf("the removal of %s answered %v, want %v", left, err, row.want)
			}
			writes.answer = nil
			upsertOrFail(t, reg, sessionID, left)
			if revision := interestRevision(t, kv, sessionID); revision != before {
				t.Errorf("the unchanged follow moved the row from revision %d to %d, want no write: no removal can still land", before, revision)
			}
		})
	}
}

func TestTheRegistryForgetsAnUnansweredRemovalOnceItsRowIsOldEnoughToBeWritten(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	clock := &manualClock{at: start}
	reg := &Registry{now: clock.Now}
	requireNoted := func(when string, want map[string]uint64) {
		t.Helper()
		if len(reg.unanswered) != len(want) {
			t.Errorf("%s the registry holds %d removals that got no answer, want %d", when, len(reg.unanswered), len(want))
		}
		for sessionID, revision := range want {
			if !reg.RemovalUnanswered(sessionID, revision) {
				t.Errorf("%s the registry holds no removal from the row of %s at revision %d that got no answer", when, sessionID, revision)
			}
		}
	}
	reg.noteUnansweredWrite("ses_first", 0, 7)
	clock.Set(start.Add(InterestRefreshAge))
	reg.noteUnansweredWrite("ses_second", 0, 9)
	requireNoted("at the first removal's InterestRefreshAge", map[string]uint64{"ses_first": 7, "ses_second": 9})
	clock.Set(start.Add(InterestRefreshAge + time.Millisecond))
	reg.noteUnansweredWrite("ses_third", 0, 11)
	requireNoted("past the first removal's InterestRefreshAge", map[string]uint64{"ses_second": 9, "ses_third": 11})
	reg.noteUnansweredWrite("ses_third", 0, 10)
	requireNoted("after a removal from an older revision of the third row", map[string]uint64{"ses_second": 9, "ses_third": 11})
	reg.noteUnansweredWrite("ses_third", 1, 3)
	requireNoted("after a removal from the third row in a bucket made again", map[string]uint64{"ses_second": 9, "ses_third": 3})
	reg.noteUnansweredWrite("ses_third", 0, 12)
	requireNoted("after a removal from the third row in the bucket before", map[string]uint64{"ses_second": 9, "ses_third": 3})
}
