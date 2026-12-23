package store

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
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
				assertInterestMissing(t, reg, holder)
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
						// A refused role whose later spelling were judged again would drop the
						// epoch and act; a successful one would fail the request.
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
						want.Revision = after.Revision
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
