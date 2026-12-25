package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

func assertRemovedTopics(t *testing.T, removed []string, want ...string) {
	t.Helper()
	got := slices.Sorted(slices.Values(removed))
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("the release answered %v as removed, want %v", got, want)
	}
}

func TestAReleaseKeepsTheLaneTopicOfAClaimItDidNotFree(t *testing.T) {
	t.Parallel()
	const (
		role   = "legion-controller"
		holder = "ses_release_keeps_topic"
	)
	roleTopic := contracts.RoleTopicPrefix + role
	for name, tc := range map[string]struct {
		authority RoleReleaseAuthority
		frees     bool
	}{
		"a second process of the holder's session id": {authority: RoleReleaseAuthority{ClientInstanceID: roleClaimSecondInstance}},
		"the process the claim names":                 {authority: releasedByItsProcess, frees: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reg := releasableRoleClaim(t, role, holder, roleClaimInstance)

			removal, err := reg.Remove(context.Background(), holder, []string{roleTopic, releaseKeptTopic}, tc.authority, nil)
			if err != nil {
				t.Fatalf("release %s's interests: %v", holder, err)
			}

			if tc.frees {
				assertRoleHolder(t, reg, role, "")
				assertInterestTopicsForSession(t, reg, holder)
				assertRemovedTopics(t, removal.Removed, roleTopic, releaseKeptTopic)
				return
			}
			assertRoleHolder(t, reg, role, holder)
			assertInterestTopicsForSession(t, reg, holder, roleTopic)
			assertRemovedTopics(t, removal.Removed, releaseKeptTopic)
		})
	}
}

func TestAReleaseThatKeepsEveryTopicItNamedLeavesTheRecordWhole(t *testing.T) {
	t.Parallel()
	const (
		role   = "legion-controller"
		holder = "ses_release_keeps_record"
	)
	roleTopic := contracts.RoleTopicPrefix + role
	reg := releasableRoleClaim(t, role, holder, roleClaimInstance)

	removal, err := reg.Remove(context.Background(), holder, []string{roleTopic}, RoleReleaseAuthority{ClientInstanceID: roleClaimSecondInstance}, nil)
	if err != nil {
		t.Fatalf("release %s's claim of %s from a second process: %v", holder, role, err)
	}

	assertRoleHolder(t, reg, role, holder)
	assertInterestTopicsForSession(t, reg, holder, releaseKeptTopic, roleTopic)
	assertRemovedTopics(t, removal.Removed)
}

func TestASecondProcessThatTookALapsedClaimKeepsItThroughTheFirstsRelease(t *testing.T) {
	t.Parallel()
	const (
		role       = "legion-controller"
		session    = "ses_resumed_under_one_id"
		liveWindow = time.Minute
		beat       = 20 * time.Second
	)
	roleTopic := contracts.RoleTopicPrefix + role
	ctx := context.Background()
	reg, advance := renewableRoleClaim(t, role, session, roleClaimInstance)
	if _, err := reg.Upsert(Interest{SessionID: session, MachineID: "example-host"}, []string{releaseKeptTopic}); err != nil {
		t.Fatalf("register %s's interests: %v", session, err)
	}
	claimed := storedRoleClaim(t, reg, role).ClaimedAt

	since := beat
	advance(since)
	if _, err := renewRoleClaims(t, reg, session, roleClaimInstance); err != nil {
		t.Fatalf("the first process's registration: %v", err)
	}
	if renewed := storedRoleClaim(t, reg, role); renewed.RenewedAt != claimed+since.Milliseconds() {
		t.Fatalf("the claim was renewed at %d, want the registration's own moment %d", renewed.RenewedAt, claimed+since.Milliseconds())
	}

	since += liveWindow + beat
	advance(since)
	if lapsed := storedRoleClaim(t, reg, role); reg.ClaimRenewedWithin(lapsed, liveWindow) {
		t.Fatalf("the claim %+v still reads as renewed inside %s, so nothing has lapsed and the case that follows proves nothing", lapsed, liveWindow)
	}

	claimRoleAs(t, reg, session, "example-host", role, roleClaimSecondInstance)

	removal, err := reg.Remove(ctx, session, []string{roleTopic}, RoleReleaseAuthority{ClientInstanceID: roleClaimInstance}, nil)
	if err != nil {
		t.Fatalf("the first process's release of %s: %v", role, err)
	}
	assertRemovedTopics(t, removal.Removed)
	taken := storedRoleClaim(t, reg, role)
	if taken.HolderSessionID != session || taken.ClientInstanceID != roleClaimSecondInstance || taken.HandedBack {
		t.Fatalf("the claim after the first process's release is %+v, want %s's claim of process %q, unmarked", taken, session, roleClaimSecondInstance)
	}
	assertRoleHolder(t, reg, role, session)
	assertInterestTopicsForSession(t, reg, session, releaseKeptTopic, roleTopic)

	for window := range 3 {
		since += liveWindow
		advance(since)
		if _, err := renewRoleClaims(t, reg, session, roleClaimSecondInstance); err != nil {
			t.Fatalf("the second process's registration in window %d: %v", window+1, err)
		}
		renewed := storedRoleClaim(t, reg, role)
		if renewed.RenewedAt != claimed+since.Milliseconds() {
			t.Fatalf("the claim was renewed at %d in window %d, want the registration's own moment %d", renewed.RenewedAt, window+1, claimed+since.Milliseconds())
		}
		if !reg.ClaimRenewedWithin(renewed, liveWindow) {
			t.Fatalf("the claim %+v reads as stale in window %d, so the role it holds would be reaped from under it", renewed, window+1)
		}
		if renewed.ClientInstanceID != roleClaimSecondInstance || renewed.HandedBack {
			t.Fatalf("the claim in window %d is %+v, want it still the second process's and unmarked", window+1, renewed)
		}
	}
	assertRoleHolder(t, reg, role, session)
	assertInterestTopicsForSession(t, reg, session, releaseKeptTopic, roleTopic)
}

const supersededRole = "legion-controller"

var supersededLane = contracts.RoleTopicPrefix + supersededRole

func lostEpoch(lost, _ RoleClaim) uint64 { return lost.HolderEpoch() }

func supersededClaimRow(t *testing.T, holder string, claimants ...string) (*Registry, *afterGetKeyValue, RoleClaim, RoleClaim) {
	t.Helper()
	reg := releasableRoleClaim(t, supersededRole, holder, roleClaimInstance)
	lost := storedRoleClaim(t, reg, supersededRole)
	for _, claimant := range claimants {
		instance := roleClaimSecondInstance
		if claimant == holder {
			instance = roleClaimInstance
		}
		passHolderEpoch(t, reg, supersededRole)
		claimRoleAs(t, reg, claimant, "example-host", supersededRole, instance)
	}
	standing := storedRoleClaim(t, reg, supersededRole)
	if last := claimants[len(claimants)-1]; standing.HolderSessionID != last || standing.HolderEpoch() <= lost.HolderEpoch() {
		t.Fatalf("the claim that stands is %+v, want %s's at an epoch above %d, the claim %s lost", standing, last, lost.HolderEpoch(), holder)
	}
	base := reg.watcher.KV()
	reads := &afterGetKeyValue{KeyValue: base.Legacy(), leader: base}
	reg.watcher = kvwatch.New("interest registry", withTwin(reads, base), interestCache{reg})
	return reg, reads, lost, standing
}

func deregisterAfterItsRead(t *testing.T, reg *Registry, reads *afterGetKeyValue, holder string, stated uint64, superseded []string, after func()) {
	t.Helper()
	reads.after = after
	authority := RoleReleaseAuthority{ClientInstanceID: roleClaimInstance, HolderEpochs: HolderEpochs{supersededRole: stated}}
	removal, err := reg.Remove(t.Context(), holder, nil, authority, nil)
	if err != nil {
		t.Fatalf("deregister %s: %v", holder, err)
	}
	if reads.after != nil {
		t.Fatalf("the deregistration made no bucket read of %s's row, so nothing landed after its read and the case proves nothing", holder)
	}
	if !slices.Equal(removal.Superseded, superseded) {
		t.Fatalf("the deregistration answered %v superseded, want %v", removal.Superseded, superseded)
	}
}

func storeRowElsewhere(t *testing.T, reg *Registry, kv natsgo.KeyValue, sessionID string, topics ...string) {
	t.Helper()
	if _, err := kv.Put(sessionID, interestFixture(t, sessionID, Interest{SessionID: sessionID, MachineID: "example-host", Topics: topics}, reg.now)); err != nil {
		t.Errorf("store %s's row %v in the bucket: %v", sessionID, topics, err)
	}
}

func storeDamagedManifestEvictedFromTheCopy(t *testing.T, reg *Registry, kv natsgo.KeyValue, sessionID string, topics ...string) natsgo.KeyValueEntry {
	t.Helper()
	row := interestFixture(t, sessionID, Interest{SessionID: sessionID, MachineID: "example-host", Topics: topics}, reg.now)
	if _, err := kv.Put(sessionID, append([]byte(`{"chunked":null,`), row[1:]...)); err != nil {
		t.Errorf("store a manifest that names no layout under %s: %v", sessionID, err)
		return nil
	}
	damaged, err := kv.Get(sessionID)
	if err != nil {
		t.Errorf("read the damaged manifest under %s: %v", sessionID, err)
		return nil
	}
	interestCache{reg}.Apply(kvwatch.LegacyEntry(damaged), kvwatch.Read{})
	if _, ok := reg.Cached(sessionID); ok {
		t.Errorf("the registry's copy still holds %s's row after the watcher delivered a manifest that names no layout", sessionID)
	}
	return damaged
}

func TestADeregistrationThatKeepsASupersededLaneRemovesATopicSubscribedSinceItsRead(t *testing.T) {
	t.Parallel()
	const (
		holder  = "ses_deregistered_under_a_subscribe"
		between = "ses_held_the_role_between"
		late    = "notifications.team.subscribed-since-the-read"
	)
	subscribeHere := func(t *testing.T, reg *Registry, _ natsgo.KeyValue) {
		if _, err := reg.Upsert(Interest{SessionID: holder, MachineID: "example-host"}, []string{late}); err != nil {
			t.Errorf("subscribe %s to %s through the deregistering registry: %v", holder, late, err)
		}
	}
	for _, tc := range []struct {
		name       string
		read       []string
		after      func(t *testing.T, reg *Registry, kv natsgo.KeyValue)
		stated     func(lost, standing RoleClaim) uint64
		superseded []string
		topics     []string
		holder     string
	}{
		{
			name:       "a topic subscribed through the deregistering registry",
			read:       []string{releaseKeptTopic, supersededLane},
			after:      subscribeHere,
			stated:     lostEpoch,
			superseded: []string{supersededRole},
			topics:     []string{supersededLane},
			holder:     holder,
		},
		{
			name: "a topic another writer stored while the registry's copy trails, over a read of the lane alone",
			read: []string{supersededLane},
			after: func(t *testing.T, reg *Registry, kv natsgo.KeyValue) {
				storeRowElsewhere(t, reg, kv, holder, supersededLane, late)
			},
			stated:     lostEpoch,
			superseded: []string{supersededRole},
			topics:     []string{supersededLane},
			holder:     holder,
		},
		{
			name: "a topic the registry's copy saw removed that another writer stored again",
			read: []string{supersededLane, late},
			after: func(t *testing.T, reg *Registry, kv natsgo.KeyValue) {
				if _, err := reg.Remove(t.Context(), holder, []string{late}, RoleReleaseAuthority{}, nil); err != nil {
					t.Errorf("unsubscribe %s from %s through the deregistering registry: %v", holder, late, err)
				}
				storeRowElsewhere(t, reg, kv, holder, supersededLane, late)
			},
			stated:     lostEpoch,
			superseded: []string{supersededRole},
			topics:     []string{supersededLane},
			holder:     holder,
		},
		{
			name: "a topic another writer stored over a damaged manifest the registry's copy evicted and a direct get still answers",
			read: []string{supersededLane},
			after: func(t *testing.T, reg *Registry, kv natsgo.KeyValue) {
				damaged := storeDamagedManifestEvictedFromTheCopy(t, reg, kv, holder, supersededLane)
				storeRowElsewhere(t, reg, kv, holder, supersededLane, late)
				reg.watcher = kvwatch.New("interest registry", withTwin(interestCopyBehindKV{KeyValue: kv, key: holder, older: damaged}, reg.watcher.KV()), interestCache{reg})
			},
			stated:     lostEpoch,
			superseded: []string{supersededRole},
			topics:     []string{supersededLane},
			holder:     holder,
		},
		{
			name:   "control: stating the epoch of the claim that stands",
			read:   []string{releaseKeptTopic, supersededLane},
			after:  subscribeHere,
			stated: func(_, standing RoleClaim) uint64 { return standing.HolderEpoch() },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reg, reads, lost, standing := supersededClaimRow(t, holder, between, holder)
			storeRowElsewhere(t, reg, reads.KeyValue, holder, tc.read...)

			deregisterAfterItsRead(t, reg, reads, holder, tc.stated(lost, standing), tc.superseded, func() { tc.after(t, reg, reads.KeyValue) })

			row, _, err := reg.FromLeader(t.Context(), holder)
			if err != nil {
				t.Fatalf("read %s's row from the bucket stream's leader: %v", holder, err)
			}
			if !slices.Equal(row.Topics, tc.topics) {
				t.Fatalf("after the deregistration the leader holds %s's row as %v, want %v: neither %s, which landed after the deregistration read the row, nor %s is a kept lane",
					holder, row.Topics, tc.topics, late, releaseKeptTopic)
			}
			assertRoleHolder(t, reg, supersededRole, tc.holder)
		})
	}
}

func TestARowUndecodableAtADeregistrationsWriteIsLeftOnlyWhenItsReadFoundASupersededLane(t *testing.T) {
	t.Parallel()
	const (
		holder  = "ses_deregistered_over_an_undecodable_write"
		between = "ses_held_the_role_after"
		left    = "registry left an interest record it cannot decode unchanged"
	)
	for _, tc := range []struct {
		name       string
		claimants  []string
		read       []string
		stated     func(lost, standing RoleClaim) uint64
		superseded []string
		left       bool
		holder     string
	}{
		{
			name:       "a superseded lane the read found",
			claimants:  []string{between, holder},
			read:       []string{releaseKeptTopic, supersededLane},
			stated:     lostEpoch,
			superseded: []string{supersededRole},
			left:       true,
			holder:     holder,
		},
		{
			name:       "a superseded role whose lane the read did not find",
			claimants:  []string{between},
			read:       []string{releaseKeptTopic},
			stated:     lostEpoch,
			superseded: []string{supersededRole},
			holder:     between,
		},
		{
			name:      "control: nothing superseded",
			claimants: []string{between, holder},
			read:      []string{releaseKeptTopic, supersededLane},
			stated:    func(_, standing RoleClaim) uint64 { return standing.HolderEpoch() },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reg, reads, lost, standing := supersededClaimRow(t, holder, tc.claimants...)
			records, logger := ownJSONLogs(t)
			reg.log = logger
			assertInterestTopicsForSession(t, reg, holder, tc.read...)

			deregisterAfterItsRead(t, reg, reads, holder, tc.stated(lost, standing), tc.superseded, func() {
				if _, err := reads.KeyValue.Put(holder, []byte(undecodableInterestRecord)); err != nil {
					t.Errorf("store a row this build cannot decode under %s: %v", holder, err)
				}
			})

			entry, err := reads.KeyValue.Get(holder)
			var stored string
			if err == nil {
				stored = string(entry.Value())
			}
			switch {
			case tc.left && (err != nil || stored != undecodableInterestRecord):
				t.Fatalf("after the deregistration the bucket's read of %s answered %q, %v; want the undecodable row left as it was", holder, stored, err)
			case !tc.left && !errors.Is(err, natsgo.ErrKeyNotFound):
				t.Fatalf("after the deregistration the bucket's read of %s answered %q, %v; want the undecodable row deleted", holder, stored, err)
			}
			if tc.left {
				warned := jsonRecord(t, records(), left)
				if _, named := warned["topics"]; warned["level"] != "WARN" || warned["session_id"] != holder || named {
					t.Fatalf("the registry logged %v, want a WARN naming %s and no topics: the deregistration names none, and the lanes it keeps are in no row it can read", warned, holder)
				}
			}
			assertRoleHolder(t, reg, supersededRole, tc.holder)
		})
	}
}
