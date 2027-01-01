package store

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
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

func TestAReleaseJudgesEachClaimKeyOnceAcrossRepeatedTopics(t *testing.T) {
	t.Parallel()
	const holder = "ses_repeated_release"
	for _, form := range []struct {
		name   string
		role   string
		topics []string
	}{
		{"duplicate", "PUB.lead", []string{"notifications.role.PUB.lead", "notifications.role.PUB.lead"}},
		{"alias", "legion-infra-x-implementer", []string{"notifications.role.INFRA.legion-infra-x-implementer", "notifications.role.legion-infra-x-implementer"}},
	} {
		for _, outcome := range []struct {
			name       string
			handBack   bool
			superseded bool
			freed      bool
			handedBack bool
		}{
			{name: "named/superseded", superseded: true},
			{name: "hand-back/superseded", handBack: true, superseded: true},
			{name: "named/current", freed: true},
			{name: "hand-back/current", handBack: true, handedBack: true},
		} {
			t.Run(form.name+"/"+outcome.name, func(t *testing.T) {
				t.Parallel()
				reg := releasableRoleClaim(t, form.role, holder, roleClaimInstance)
				if _, err := reg.Upsert(Interest{SessionID: holder, MachineID: "example-host"}, form.topics); err != nil {
					t.Fatal(err)
				}
				for _, topic := range form.topics {
					if key, ok := roleOfTopic(topic); !ok || key != form.role {
						t.Fatalf("topic %s names %s, %v, want %s", topic, key, ok, form.role)
					}
				}
				before := storedRoleClaim(t, reg, form.role)
				epoch := before.HolderEpoch()
				if epoch == 0 {
					t.Fatal("the claim carries no epoch to state")
				}
				if outcome.superseded {
					epoch--
				}
				calls := map[string]int{}
				judgedAgain := errors.New("the release judged the same claim key again")
				release := RoleReleaseAuthority{
					Stated: NewHolderStatement(HolderEpochs{form.role: epoch}, nil),
					Rule: func(role string) (bool, error) {
						if role != form.role {
							t.Errorf("the rule was asked about %s, want %s", role, form.role)
						}
						calls[role]++
						if calls[role] == 1 {
							return true, nil
						}
						if outcome.superseded {
							return false, nil
						}
						return false, judgedAgain
					},
				}
				if !outcome.handBack {
					release.ClientInstanceID = roleClaimInstance
				}
				removal, err := reg.Remove(t.Context(), holder, form.topics, release, nil)
				if err != nil {
					t.Fatal(err)
				}
				var wantSuperseded []string
				if outcome.superseded {
					wantSuperseded = []string{form.role}
				}
				if !slices.Equal(removal.Superseded, wantSuperseded) {
					t.Errorf("the release refused %v, want %v", removal.Superseded, wantSuperseded)
				}
				if outcome.freed {
					assertClaimFreed(t, reg, form.role)
					assertInterestTopicsForSession(t, reg, holder, releaseKeptTopic)
					assertRemovedTopics(t, removal.Removed, form.topics...)
				} else {
					after := storedRoleClaim(t, reg, form.role)
					want := before
					if outcome.handedBack {
						want.HandedBack = true
						want.Revision, want.Created = after.Revision, after.Created
					}
					if !reflect.DeepEqual(after, want) {
						t.Errorf("the claim is %+v, want %+v", after, want)
					}
					if after.GrantID != before.GrantID || after.HolderEpoch() != before.HolderEpoch() {
						t.Errorf("the release changed grant %q at epoch %d to %q at epoch %d", before.GrantID, before.HolderEpoch(), after.GrantID, after.HolderEpoch())
					}
					wantTopics := slices.Compact(slices.Sorted(slices.Values(append([]string{releaseKeptTopic}, form.topics...))))
					assertInterestTopicsForSession(t, reg, holder, wantTopics...)
					assertRemovedTopics(t, removal.Removed)
				}
				if calls[form.role] != 1 {
					t.Errorf("the release judged %s %d times, want once", form.role, calls[form.role])
				}
			})
		}
	}
}

func TestRemovingOneProjectsRoleLaneKeepsAnotherProjectsSupersededLane(t *testing.T) {
	t.Parallel()
	const holder, public, private = "ses_project_lanes", "PUB.lead", "PRIV.lead"
	reg := releasableRoleClaim(t, public, holder, roleClaimInstance)
	claimRoleAs(t, reg, holder, "example-host", private, roleClaimInstance)
	before := storedRoleClaim(t, reg, public)
	publicLane, privateLane := contracts.RoleTopicPrefix+public, contracts.RoleTopicPrefix+private
	removal, err := reg.Remove(t.Context(), holder, []string{publicLane, privateLane}, RoleReleaseAuthority{
		ClientInstanceID: roleClaimInstance,
		Stated:           NewHolderStatement(HolderEpochs{public: before.HolderEpoch() - 1}, nil),
		Rule:             func(string) (bool, error) { return true, nil },
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(removal.Superseded, []string{public}) {
		t.Errorf("the release refused %v, want [%s]", removal.Superseded, public)
	}
	if after := storedRoleClaim(t, reg, public); !reflect.DeepEqual(after, before) {
		t.Errorf("the public claim is %+v, want unchanged %+v", after, before)
	}
	assertClaimFreed(t, reg, private)
	assertInterestTopicsForSession(t, reg, holder, releaseKeptTopic, publicLane)
	assertRemovedTopics(t, removal.Removed, privateLane)
}

func TestRemovingOneRoleAliasRemovesOrKeepsBothForms(t *testing.T) {
	t.Parallel()
	const holder, role = "ses_alias_lane", "legion-infra-x-implementer"
	topics := []string{"notifications.role.INFRA.legion-infra-x-implementer", "notifications.role.legion-infra-x-implementer"}
	for _, row := range []struct {
		name           string
		superseded     bool
		wantTopics     []string
		wantRemoved    []string
		wantSuperseded []string
		wantFreed      bool
	}{
		{
			name:        "released",
			wantTopics:  []string{releaseKeptTopic},
			wantRemoved: []string{"notifications.role.INFRA.legion-infra-x-implementer", "notifications.role.legion-infra-x-implementer"},
			wantFreed:   true,
		},
		{
			name:           "superseded",
			superseded:     true,
			wantTopics:     []string{releaseKeptTopic, "notifications.role.INFRA.legion-infra-x-implementer", "notifications.role.legion-infra-x-implementer"},
			wantSuperseded: []string{role},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reg := releasableRoleClaim(t, role, holder, roleClaimInstance)
			if _, err := reg.Upsert(Interest{SessionID: holder, MachineID: "example-host"}, topics); err != nil {
				t.Fatal(err)
			}
			before := storedRoleClaim(t, reg, role)
			epoch := before.HolderEpoch()
			if row.superseded {
				epoch--
			}
			removal, err := reg.Remove(t.Context(), holder, topics[:1], RoleReleaseAuthority{
				ClientInstanceID: roleClaimInstance,
				Stated:           NewHolderStatement(HolderEpochs{role: epoch}, nil),
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(removal.Superseded, row.wantSuperseded) {
				t.Errorf("the alias release refused %v, want %v", removal.Superseded, row.wantSuperseded)
			}
			if row.wantFreed {
				assertClaimFreed(t, reg, role)
			} else if after := storedRoleClaim(t, reg, role); !reflect.DeepEqual(after, before) {
				t.Errorf("the superseded alias claim is %+v, want unchanged %+v", after, before)
			}
			assertInterestTopicsForSession(t, reg, holder, row.wantTopics...)
			assertRemovedTopics(t, removal.Removed, row.wantRemoved...)
		})
	}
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
	authority := RoleReleaseAuthority{ClientInstanceID: roleClaimInstance, Stated: NewHolderStatement(HolderEpochs{supersededRole: stated}, nil)}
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
	manifest := append([]byte(`{"chunked":null,`), row[1:]...)
	if !rowOf(sessionID)(manifest) {
		t.Errorf("the damaged manifest %s is no row of %s to a direct get, so the case would not reach its layout", manifest, sessionID)
	}
	if _, err := kvchunk.ReadLayout(manifest); !errors.Is(err, kvchunk.ErrDamaged) {
		t.Errorf("the layout of the damaged manifest %s reads as %v, want kvchunk.ErrDamaged", manifest, err)
	}
	if _, err := kv.Put(sessionID, manifest); err != nil {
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
	_, refusedRole := testnats.LegacyKeys(bus.RoleClaimBucket, "r")
	subscribeHere := func(t *testing.T, reg *Registry, _ natsgo.KeyValue) {
		if _, err := reg.Upsert(Interest{SessionID: holder, MachineID: "example-host"}, []string{late}); err != nil {
			t.Errorf("subscribe %s to %s through the deregistering registry: %v", holder, late, err)
		}
	}
	for _, tc := range []struct {
		name    string
		read    []string
		after   func(t *testing.T, reg *Registry, kv natsgo.KeyValue)
		control bool
	}{
		{
			name:  "a topic subscribed through the deregistering registry",
			read:  []string{releaseKeptTopic, supersededLane},
			after: subscribeHere,
		},
		{
			name: "a topic another writer stored while the registry's copy trails, over a read of the lane alone",
			read: []string{supersededLane},
			after: func(t *testing.T, reg *Registry, kv natsgo.KeyValue) {
				storeRowElsewhere(t, reg, kv, holder, supersededLane, late)
			},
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
		},
		{
			name: "a topic another writer stored over a damaged manifest the registry's copy evicted and a direct get still answers",
			read: []string{supersededLane},
			after: func(t *testing.T, reg *Registry, kv natsgo.KeyValue) {
				damaged := storeDamagedManifestEvictedFromTheCopy(t, reg, kv, holder, supersededLane)
				storeRowElsewhere(t, reg, kv, holder, supersededLane, late)
				reg.watcher = kvwatch.New("interest registry", withTwin(interestCopyBehindKV{KeyValue: kv, key: holder, older: damaged}, reg.watcher.KV()), interestCache{reg})
			},
		},
		{
			name: "a leader row of the superseded lane alone, after another writer removed the rest",
			read: []string{releaseKeptTopic, supersededLane},
			after: func(t *testing.T, reg *Registry, kv natsgo.KeyValue) {
				storeRowElsewhere(t, reg, kv, holder, supersededLane)
			},
		},
		{
			name: "a lane another writer stored for a role whose claim the scan cannot read",
			read: []string{releaseKeptTopic, supersededLane},
			after: func(t *testing.T, reg *Registry, kv natsgo.KeyValue) {
				if err := reg.roles().RefusesRead(refusedRole); err == nil {
					t.Errorf("the role bucket reads the claim key %.20s..., so the scan would read its claim and the case proves nothing", refusedRole)
				}
				storeRoleClaimsUnderRefusedKeys(t, reg.roles().Legacy(), holder, []string{"r"})
				storeRowElsewhere(t, reg, kv, holder, releaseKeptTopic, supersededLane, contracts.RoleTopicPrefix+refusedRole)
			},
		},
		{
			name:    "control: stating the epoch of the claim that stands",
			read:    []string{releaseKeptTopic, supersededLane},
			after:   subscribeHere,
			control: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reg, reads, lost, standing := supersededClaimRow(t, holder, between, holder)
			storeRowElsewhere(t, reg, reads.KeyValue, holder, tc.read...)
			stated, superseded, topics, holds := lost.HolderEpoch(), []string{supersededRole}, []string{supersededLane}, holder
			if tc.control {
				stated, superseded, topics, holds = standing.HolderEpoch(), nil, nil, ""
			}

			deregisterAfterItsRead(t, reg, reads, holder, stated, superseded, func() { tc.after(t, reg, reads.KeyValue) })

			row, _, err := reg.FromLeader(t.Context(), holder)
			if err != nil {
				t.Fatalf("read %s's row from the bucket stream's leader: %v", holder, err)
			}
			if !slices.Equal(row.Topics, topics) {
				t.Fatalf("after the deregistration the leader holds %s's row as %.200q, want %q", holder, row.Topics, topics)
			}
			assertRoleHolder(t, reg, supersededRole, holds)
		})
	}
}

func TestADeregistrationWithAServableRoleViewRemovesARefusedClaimsLaneWithoutReleasingItsClaim(t *testing.T) {
	t.Parallel()
	const (
		holder  = "ses_deregistered_over_a_refused_view_claim"
		between = "ses_held_the_role_before_the_refused_read"
	)
	reg, reads, lost, _ := supersededClaimRow(t, holder, between, holder)
	refusedRole := storeRoleClaimsUnderRefusedKeys(t, reg.roles().Legacy(), holder, []string{"r"})[0]
	refusedLane := contracts.RoleTopicPrefix + refusedRole
	if _, err := reg.RoleClaim(t.Context(), refusedRole); !errors.Is(err, bus.ErrRefused) {
		t.Fatalf("read the refused role's claim: %v, want bus.ErrRefused", err)
	}
	js, err := reg.roles().Conn().JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the role bucket's stream: %v", err)
	}
	subject := testnats.KVSubject(bus.RoleClaimBucket, refusedRole)
	before, err := js.GetLastMsg("KV_"+bus.RoleClaimBucket, subject, natsgo.Context(t.Context()))
	if err != nil {
		t.Fatalf("read the refused role's stored claim from the stream leader: %v", err)
	}
	if want := `{"holder_session_id":"` + holder + `"}`; string(before.Data) != want {
		t.Fatalf("the refused role's stored claim is %q, want %q", before.Data, want)
	}

	reg.resetRoleHolders()
	reg.roleWatcher = kvwatch.New("role claims", reg.roles(), gatedRoleClaims{r: reg})
	reg.roleWatcher.Start()
	t.Cleanup(reg.roleWatcher.Stop)
	waitForHeld(t, reg, holder, supersededRole, refusedRole)

	deregisterAfterItsRead(t, reg, reads, holder, lost.HolderEpoch(), []string{supersededRole}, func() {
		storeRowElsewhere(t, reg, reads.KeyValue, holder, releaseKeptTopic, supersededLane, refusedLane)
		if err := reg.RoleViewErr(); err != nil {
			t.Errorf("the role view cannot be served: %v, so the deregistration would scan instead", err)
		}
	})

	row, _, err := reg.FromLeader(t.Context(), holder)
	if err != nil {
		t.Fatalf("read %s's row from the bucket stream's leader: %v", holder, err)
	}
	if !slices.Equal(row.Topics, []string{supersededLane}) {
		t.Fatalf("after the deregistration the leader holds %s's row as %.200q, want only %q: the ordinary topic and the weighed refused role's lane go", holder, row.Topics, supersededLane)
	}
	assertRoleHolder(t, reg, supersededRole, holder)
	after, err := js.GetLastMsg("KV_"+bus.RoleClaimBucket, subject, natsgo.Context(t.Context()))
	if err != nil {
		t.Fatalf("read the refused role's stored claim after the deregistration from the stream leader: %v", err)
	}
	if after.Sequence != before.Sequence || !bytes.Equal(after.Data, before.Data) {
		t.Fatalf("the refused role's latest stored claim is at sequence %d with value %q, want sequence %d with value %q left unreleased", after.Sequence, after.Data, before.Sequence, before.Data)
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

func TestADeregistrationKeepsTheLaneOfARoleItsReleaseNeverWeighed(t *testing.T) {
	t.Parallel()
	const (
		holder        = "ses_deregistered_over_an_unweighed_lane"
		between       = "ses_held_both_roles_between"
		ordinary      = "notifications.team.ordinary"
		unweighedRole = "legion-reviewer"
	)
	unweighedLane := contracts.RoleTopicPrefix + unweighedRole
	for _, tc := range []struct {
		name       string
		lags       bool
		superseded []string
	}{
		{name: "a first read and a role view that both lag the role's grant", lags: true, superseded: []string{supersededRole}},
		{name: "control: a current first read and role view", superseded: []string{supersededRole, unweighedRole}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reg, elsewhere := podRegistries(t)
			if tc.lags {
				holdRoleView(t, reg, unweighedRole)
			}
			if _, err := reg.Upsert(Interest{SessionID: holder, MachineID: "example-host"}, []string{ordinary}); err != nil {
				t.Fatalf("register %s's interests: %v", holder, err)
			}
			claimRoleAs(t, reg, holder, "example-host", supersededRole, roleClaimInstance)
			lostWeighed := storedRoleClaim(t, reg, supersededRole)
			claimRoleAs(t, reg, between, "example-host", supersededRole, roleClaimSecondInstance)
			claimRoleAs(t, reg, holder, "example-host", supersededRole, roleClaimInstance)
			claimRoleAs(t, elsewhere, holder, "example-host", unweighedRole, roleClaimInstance)
			lostUnweighed := storedRoleClaim(t, elsewhere, unweighedRole)
			claimRoleAs(t, elsewhere, between, "example-host", unweighedRole, roleClaimSecondInstance)
			base := reg.watcher.KV()
			beforeTakeBack, err := base.Legacy().Get(holder)
			if err != nil {
				t.Fatalf("read %s's row before it takes %s back: %v", holder, unweighedRole, err)
			}
			claimRoleAs(t, elsewhere, holder, "example-host", unweighedRole, roleClaimInstance)
			if taken := storedRoleClaim(t, elsewhere, unweighedRole); taken.HolderSessionID != holder || taken.HolderEpoch() <= lostUnweighed.HolderEpoch() {
				t.Fatalf("the claim of %s that stands is %+v, want %s's at an epoch above %d", unweighedRole, taken, holder, lostUnweighed.HolderEpoch())
			}

			if tc.lags {
				reg.watcher.Stop()
				reg.watcher = kvwatch.New("interest registry", withTwin(interestCopyBehindKV{KeyValue: base.Legacy(), key: holder, older: beforeTakeBack}, base), interestCache{reg})
				if read, err := reg.watcher.KV().Get(holder); err != nil || read.Revision() != beforeTakeBack.Revision() {
					t.Fatalf("a direct get of %s answered %v, %v; want the row from before it took %s back, at revision %d", holder, read, err, unweighedRole, beforeTakeBack.Revision())
				}
				if held, err := reg.RolesHeldBy(holder); err != nil || !slices.Equal(held, []string{supersededRole}) {
					t.Fatalf("the registry's served role view names %s the holder of %v, %v; want %s alone, the view lagging %s's grant", holder, held, err, supersededRole, unweighedRole)
				}
			} else {
				waitForHeld(t, reg, holder, supersededRole, unweighedRole)
			}

			authority := RoleReleaseAuthority{ClientInstanceID: roleClaimInstance, Stated: NewHolderStatement(HolderEpochs{supersededRole: lostWeighed.HolderEpoch(), unweighedRole: lostUnweighed.HolderEpoch()}, nil)}
			removal, err := reg.Remove(t.Context(), holder, nil, authority, nil)
			if err != nil {
				t.Fatalf("deregister %s: %v", holder, err)
			}
			if !slices.Equal(removal.Superseded, tc.superseded) {
				t.Fatalf("the deregistration answered %v superseded, want %v", removal.Superseded, tc.superseded)
			}
			row, _, err := reg.FromLeader(t.Context(), holder)
			if err != nil {
				t.Fatalf("read %s's row from the bucket stream's leader: %v", holder, err)
			}
			if got, want := slices.Sorted(slices.Values(row.Topics)), []string{supersededLane, unweighedLane}; !slices.Equal(got, want) {
				t.Fatalf("after the deregistration the leader holds %s's row as %v, want %v: %s goes, %s's lane is a superseded role's, and %s's lane belongs to a claim of %s's that stands",
					holder, got, want, ordinary, supersededRole, unweighedRole, holder)
			}
			if stood := storedRoleClaim(t, elsewhere, unweighedRole); stood.HolderSessionID != holder {
				t.Fatalf("after the deregistration %s's claim is %+v, want %s's standing", unweighedRole, stood, holder)
			}
		})
	}
}

func TestADeregistrationKeepsASupersededLaneWhileItRemovesTheLaneOfThatRoleNameInAnotherProject(t *testing.T) {
	t.Parallel()
	const (
		holder    = "ses_deregistered_over_one_role_name_in_two_projects"
		between   = "ses_held_the_project_role_between"
		ordinary  = "notifications.team.ordinary"
		protected = "PUB.lead"
		released  = "PRIV.lead"
	)
	protectedLane := contracts.RoleTopicPrefix + protected
	releasedLane := contracts.RoleTopicPrefix + released
	reg, _ := podRegistries(t)
	if _, err := reg.Upsert(Interest{SessionID: holder, MachineID: "example-host"}, []string{ordinary}); err != nil {
		t.Fatalf("register %s's interests: %v", holder, err)
	}
	claimRoleAs(t, reg, holder, "example-host", protected, roleClaimInstance)
	lost := storedRoleClaim(t, reg, protected)
	claimRoleAs(t, reg, between, "example-host", protected, roleClaimSecondInstance)
	claimRoleAs(t, reg, holder, "example-host", protected, roleClaimInstance)
	base := reg.watcher.KV()
	beforeRelease, err := base.Legacy().Get(holder)
	if err != nil {
		t.Fatalf("read %s's row before it claims %s: %v", holder, released, err)
	}
	claimRoleAs(t, reg, holder, "example-host", released, roleClaimInstance)
	if leader, _, err := reg.FromLeader(t.Context(), holder); err != nil || !slices.Equal(slices.Sorted(slices.Values(leader.Topics)), []string{releasedLane, protectedLane, ordinary}) {
		t.Fatalf("the leader holds %s's row as %v, %v; want %s, both lanes of lead and nothing else", holder, leader.Topics, err, ordinary)
	}
	waitForHeld(t, reg, holder, released, protected)

	reg.watcher.Stop()
	reg.watcher = kvwatch.New("interest registry", withTwin(interestCopyBehindKV{KeyValue: base.Legacy(), key: holder, older: beforeRelease}, base), interestCache{reg})
	if read, err := reg.watcher.KV().Get(holder); err != nil || read.Revision() != beforeRelease.Revision() {
		t.Fatalf("a direct get of %s answered %v, %v; want the row from before it claimed %s, at revision %d", holder, read, err, released, beforeRelease.Revision())
	}
	removal, err := reg.Remove(t.Context(), holder, nil, RoleReleaseAuthority{ClientInstanceID: roleClaimInstance, Stated: NewHolderStatement(HolderEpochs{protected: lost.HolderEpoch()}, nil)}, nil)
	if err != nil {
		t.Fatalf("deregister %s: %v", holder, err)
	}
	if !slices.Equal(removal.Superseded, []string{protected}) {
		t.Fatalf("the deregistration answered %v superseded, want %s alone", removal.Superseded, protected)
	}

	row, _, err := reg.FromLeader(t.Context(), holder)
	if err != nil {
		t.Fatalf("read %s's row from the bucket stream's leader: %v", holder, err)
	}
	if !slices.Contains(row.Topics, protectedLane) {
		t.Errorf("after the deregistration the leader holds %s's row as %v, want %s in it: its claim is superseded, and removing %s's lane must not take it", holder, row.Topics, protectedLane, released)
	}
	if stood := storedRoleClaim(t, reg, protected); stood.HolderSessionID != holder || stood.HolderEpoch() <= lost.HolderEpoch() {
		t.Errorf("after the deregistration %s's claim is %+v, want %s's claim at an epoch above %d standing", protected, stood, holder, lost.HolderEpoch())
	}
	if !slices.Equal(row.Topics, []string{protectedLane}) {
		t.Errorf("after the deregistration the leader holds %s's row as %v, want %s alone: %s and the lane of %s go", holder, row.Topics, protectedLane, ordinary, released)
	}
	assertRoleHolder(t, reg, released, "")
}
