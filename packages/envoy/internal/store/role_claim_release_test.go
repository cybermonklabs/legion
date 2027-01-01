package store

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	natsgo "github.com/nats-io/nats.go"
)

var releasedByItsProcess = RoleReleaseAuthority{ClientInstanceID: roleClaimInstance}

func claimRoleAs(t *testing.T, reg *Registry, sessionID, machineID, role, instance string) {
	t.Helper()
	registerBeforeClaim(t, reg, sessionID, machineID)
	claim := RoleClaimRequest{SessionID: sessionID, MachineID: machineID, ClientInstanceID: instance, Role: role}
	if _, _, err := reg.SetRoleWithPrevious(context.Background(), claim); err != nil {
		t.Fatalf("claim %s for %s as %q: %v", role, sessionID, instance, err)
	}
}

func registerBeforeClaim(t *testing.T, reg *Registry, sessionID, machineID string) {
	t.Helper()
	if _, _, err := reg.RefreshAt(context.Background(), sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) {
		return
	}
	if _, err := reg.Upsert(Interest{SessionID: sessionID, MachineID: machineID}, nil); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
}

func releasableRoleClaim(t *testing.T, role, holder, instance string) *Registry {
	t.Helper()
	reg, _, _, _ := clockedColdRegistry(t)
	if _, err := reg.Upsert(Interest{SessionID: holder, MachineID: "example-host"}, []string{releaseKeptTopic}); err != nil {
		t.Fatalf("register %s's interests: %v", holder, err)
	}
	claimRoleAs(t, reg, holder, "example-host", role, instance)
	assertRoleHolder(t, reg, role, holder)
	assertInterestTopicsForSession(t, reg, holder, releaseKeptTopic, contracts.RoleTopicPrefix+role)
	return reg
}

func passHolderEpoch(t *testing.T, reg *Registry, role string) {
	t.Helper()
	passHolderEpochOf(t, reg, storedRoleClaim(t, reg, role))
}

func passHolderEpochOf(t *testing.T, reg *Registry, claim RoleClaim) {
	t.Helper()
	fake, ok := reg.timers.(*clocktest.Fake)
	if !ok {
		t.Fatalf("the registry's timer clock is %T, want coldRegistry's fake", reg.timers)
	}
	epoch := claim.HolderEpoch()
	if wait := time.UnixMicro(int64(epoch) + 1).Sub(fake.Now()); wait > 0 {
		fake.Advance(wait)
	}
}

const releaseKeptTopic = "notifications.team.release"

func TestAReleaseFreesARoleClaimOnlyForTheProcessTheClaimNames(t *testing.T) {
	t.Parallel()
	const (
		role   = "legion-controller"
		holder = "ses_releasing_holder"
	)
	roleTopic := contracts.RoleTopicPrefix + role
	for name, release := range map[string]struct {
		authority RoleReleaseAuthority
		frees     bool
	}{
		"the process the claim names":        {authority: releasedByItsProcess, frees: true},
		"a second process of that session":   {authority: RoleReleaseAuthority{ClientInstanceID: roleClaimSecondInstance}},
		"a release that names no process":    {authority: RoleReleaseAuthority{}},
		"the administrator's forced release": {authority: RoleReleaseAuthority{Force: true}, frees: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			t.Run("the role's own topic", func(t *testing.T) {
				t.Parallel()
				reg := releasableRoleClaim(t, role, holder, roleClaimInstance)
				if _, err := reg.Remove(context.Background(), holder, []string{roleTopic}, release.authority, nil); err != nil {
					t.Fatalf("release %s's claim of %s: %v", holder, role, err)
				}
				wantHolder, wantTopics := holder, []string{releaseKeptTopic, roleTopic}
				if release.frees {
					wantHolder, wantTopics = "", []string{releaseKeptTopic}
				}
				assertRoleHolder(t, reg, role, wantHolder)
				assertInterestTopicsForSession(t, reg, holder, wantTopics...)
			})
			t.Run("every topic the session has", func(t *testing.T) {
				t.Parallel()
				reg := releasableRoleClaim(t, role, holder, roleClaimInstance)
				if _, err := reg.Remove(context.Background(), holder, nil, release.authority, nil); err != nil {
					t.Fatalf("release every interest of %s: %v", holder, err)
				}
				wantHolder := holder
				if release.frees {
					wantHolder = ""
				}
				assertRoleHolder(t, reg, role, wantHolder)
				assertInterestTopicsForSession(t, reg, holder)
			})
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAReleaseFreesNoClaimOfAnotherSession(t *testing.T) {
	t.Parallel()
	const (
		role     = "legion-controller"
		holder   = "ses_releasing_other_holder"
		leaving  = "ses_releasing_leaver"
		leavings = "notifications.team.leaving"
	)
	reg := releasableRoleClaim(t, role, holder, roleClaimInstance)
	if _, err := reg.Upsert(Interest{SessionID: leaving, MachineID: "example-host"}, []string{leavings}); err != nil {
		t.Fatalf("register %s's interests: %v", leaving, err)
	}

	if _, err := reg.Remove(context.Background(), leaving, nil, releasedByItsProcess, nil); err != nil {
		t.Fatalf("release every interest of %s: %v", leaving, err)
	}

	assertRoleHolder(t, reg, role, holder)
	assertInterestTopicsForSession(t, reg, leaving)
	assertInterestTopicsForSession(t, reg, holder, releaseKeptTopic, contracts.RoleTopicPrefix+role)
}

func TestAClaimThatNamesNoProcessIsFreedByNoReleaseButTheForce(t *testing.T) {
	t.Parallel()
	const (
		role   = "legion-controller"
		holder = "ses_releasing_unnamed_process"
	)
	for name, tc := range map[string]struct {
		authority RoleReleaseAuthority
		frees     bool
	}{
		"a release naming a process":         {authority: releasedByItsProcess},
		"a release that names none":          {},
		"the administrator's forced release": {authority: RoleReleaseAuthority{Force: true}, frees: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reg := releasableRoleClaim(t, role, holder, "")
			seeded := storedRoleClaim(t, reg, role)
			if seeded.ClientInstanceID != "" {
				t.Fatalf("the seeded claim names the process %q, want none", seeded.ClientInstanceID)
			}

			if _, err := reg.Remove(context.Background(), holder, nil, tc.authority, nil); err != nil {
				t.Fatalf("release every interest of %s: %v", holder, err)
			}

			if tc.frees {
				assertRoleHolder(t, reg, role, "")
			} else if stood := storedRoleClaim(t, reg, role); !reflect.DeepEqual(stood, seeded) {
				t.Fatalf("the claim after the release is %+v, want it exactly as it stood, %+v: an absent process matches nothing in a release", stood, seeded)
			}
			assertInterestTopicsForSession(t, reg, holder)
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestWhichClaimsAReleaseAuthorityFrees(t *testing.T) {
	t.Parallel()
	const (
		holder = "ses_frees_holder"
		other  = "ses_frees_other"
	)
	named := RoleClaim{HolderSessionID: holder, ClientInstanceID: roleClaimInstance}
	unnamed := RoleClaim{HolderSessionID: holder}
	for name, tc := range map[string]struct {
		authority RoleReleaseAuthority
		claim     RoleClaim
		sessionID string
		want      bool
	}{
		"the process the claim names":                     {authority: releasedByItsProcess, claim: named, sessionID: holder, want: true},
		"another process of the claim's session":          {authority: RoleReleaseAuthority{ClientInstanceID: roleClaimSecondInstance}, claim: named, sessionID: holder},
		"a release that names no process":                 {authority: RoleReleaseAuthority{}, claim: named, sessionID: holder},
		"a named process against a claim that names none": {authority: releasedByItsProcess, claim: unnamed, sessionID: holder},
		"no process against a claim that names none":      {authority: RoleReleaseAuthority{}, claim: unnamed, sessionID: holder},
		"a force against the claim's session":             {authority: RoleReleaseAuthority{Force: true}, claim: named, sessionID: holder, want: true},
		"a force against a claim that names no process":   {authority: RoleReleaseAuthority{Force: true}, claim: unnamed, sessionID: holder, want: true},
		"a force against another session's claim":         {authority: RoleReleaseAuthority{Force: true}, claim: named, sessionID: other},
		"the claim's own process, another session":        {authority: releasedByItsProcess, claim: named, sessionID: other},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := tc.authority.frees(tc.claim, tc.sessionID); got != tc.want {
				t.Fatalf("a release %+v frees %+v from %s = %t, want %t", tc.authority, tc.claim, tc.sessionID, got, tc.want)
			}
		})
	}
}

func TestARefusedReleaseLeavesTheStoredClaimAtItsOwnRevision(t *testing.T) {
	t.Parallel()
	const (
		role   = "legion-controller"
		holder = "ses_releasing_untouched"
	)
	reg := releasableRoleClaim(t, role, holder, roleClaimInstance)
	before := storedRoleClaim(t, reg, role)

	if _, err := reg.Remove(context.Background(), holder, nil, RoleReleaseAuthority{ClientInstanceID: roleClaimSecondInstance}, nil); err != nil {
		t.Fatalf("release every interest of %s: %v", holder, err)
	}

	if after := storedRoleClaim(t, reg, role); !reflect.DeepEqual(after, before) {
		t.Fatalf("the claim is now %+v, want it exactly as it stood, %+v", after, before)
	}
}

type racingEachDeleteKeyValue struct {
	natsgo.KeyValue

	base         bus.KeyValue
	deletes      int
	racedDeletes int
	beforeDelete func()
}

func (kv *racingEachDeleteKeyValue) Delete(key string, opts ...natsgo.DeleteOpt) error {
	kv.deletes++
	if kv.deletes <= kv.racedDeletes {
		kv.beforeDelete()
	}
	return kv.KeyValue.Delete(key, opts...)
}

func (kv *racingEachDeleteKeyValue) DeleteWithHeader(ctx context.Context, key string, revision uint64, header natsgo.Header) error {
	kv.deletes++
	if kv.deletes <= kv.racedDeletes {
		kv.beforeDelete()
	}
	return kv.base.DeleteWithHeader(ctx, key, revision, header)
}

func raceReleaseWith(t *testing.T, reg *Registry, role string, races int, wins func()) *racingEachDeleteKeyValue {
	t.Helper()
	racing := &racingEachDeleteKeyValue{KeyValue: reg.roleKV.Legacy(), base: reg.roleKV, racedDeletes: races, beforeDelete: wins}
	reg.roleKV = withTwin(racing, reg.roleKV)
	return racing
}

func TestAReleaseThatRacesItsOwnHoldersRenewalFreesTheClaim(t *testing.T) {
	t.Parallel()
	const (
		role   = "legion-controller"
		holder = "ses_released_under_renewal"
	)
	for name, authority := range map[string]RoleReleaseAuthority{
		"the holder's own process":           releasedByItsProcess,
		"the administrator's forced release": {Force: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reg := releasableRoleClaim(t, role, holder, roleClaimInstance)
			racing := raceReleaseWith(t, reg, role, 1, func() {
				if _, err := reg.renewRoleClaim(context.Background(), role, holder, roleClaimInstance, 0, roleEpochStatement{}); err != nil {
					t.Errorf("the holder's renewal that wins the race: %v", err)
				}
			})

			if _, err := reg.Remove(context.Background(), holder, []string{contracts.RoleTopicPrefix + role}, authority, nil); err != nil {
				t.Fatalf("hand %s's role back under its own renewal: %v", holder, err)
			}

			if racing.deletes != 2 {
				t.Fatalf("the release sent %d conditional deletes, want two: the one the renewal beat and the one at the revision it left", racing.deletes)
			}
			assertRoleHolder(t, reg, role, "")
			if claim := storedRoleClaim(t, reg, role); claim.Revision != 0 {
				t.Fatalf("the claim stands at revision %d, want none: the release read the renewal and deleted it", claim.Revision)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAReleaseLeavesAClaimGrantedSinceItsReadStanding(t *testing.T) {
	t.Parallel()
	releaseUnderAFreshGrant(t, "ses_released_under_a_grant", "ses_granted_under_a_release", time.Second)
}

func TestAReleaseLeavesAClaimGrantedInTheMillisecondOfItsReadStanding(t *testing.T) {
	t.Parallel()
	releaseUnderAFreshGrant(t, "ses_released_under_a_same_moment_grant", "ses_granted_in_the_same_moment", time.Microsecond)
}

func releaseUnderAFreshGrant(t *testing.T, holder, another string, grantAfter time.Duration) {
	t.Helper()
	const role = "legion-controller"
	winners := []struct {
		name     string
		session  string
		instance string
	}{
		{name: "the process the release states", session: holder, instance: roleClaimInstance},
		{name: "a second process under the holder's id", session: holder, instance: roleClaimSecondInstance},
		{name: "another session", session: another, instance: roleClaimSecondInstance},
	}
	authorities := []struct {
		name      string
		authority RoleReleaseAuthority
	}{
		{name: "the holder's own process", authority: releasedByItsProcess},
		{name: "the administrator's force", authority: RoleReleaseAuthority{Force: true}},
	}
	for _, path := range claimReleasePaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			for _, by := range authorities {
				t.Run(by.name, func(t *testing.T) {
					t.Parallel()
					for _, winner := range winners {
						t.Run(winner.name, func(t *testing.T) {
							t.Parallel()
							reg, advance := claimForRelease(t, path, role, holder, roleClaimInstance)
							read := storedRoleClaim(t, reg, role)
							advance(grantAfter)
							var granted RoleClaim
							racing := raceReleaseWith(t, reg, role, 1, func() {
								claimRoleAs(t, reg, winner.session, "example-host", role, winner.instance)
								granted = storedRoleClaim(t, reg, role)
							})

							releaseClaimOn(t, reg, path, holder, role, by.authority)

							stood := storedRoleClaim(t, reg, role)
							t.Logf("the grant to %s as %q, id %q claimed at %d, over the claim read with id %q at %d: standing after the release: %t (the record: %+v)",
								winner.session, winner.instance, granted.GrantID, granted.ClaimedAt, read.GrantID, read.ClaimedAt, reflect.DeepEqual(stood, granted), stood)
							if granted.ClaimedAt-read.ClaimedAt != grantAfter.Milliseconds() {
								t.Fatalf("the grant was claimed at %d and the claim the release read at %d, want the grant %d ms past it", granted.ClaimedAt, read.ClaimedAt, grantAfter.Milliseconds())
							}
							if granted.GrantID == "" || granted.GrantID == read.GrantID {
								t.Fatalf("the grant carries the id %q and the claim the release read %q, want an id of the grant's own", granted.GrantID, read.GrantID)
							}
							if racing.deletes != 1 {
								t.Fatalf("the release sent %d conditional deletes, want one: a claim granted since the read is never deleted", racing.deletes)
							}
							if !reflect.DeepEqual(stood, granted) {
								t.Fatalf("the claim after the release is %+v, want the grant %+v untouched: the release read no claim this grant made", stood, granted)
							}
						})
					}
				})
			}
		})
	}
}

func TestARefusedRoleReleaseLeavesAGrantMadeSinceItsReadToTheNextRelease(t *testing.T) {
	t.Parallel()
	const (
		role   = "legion-infra-infra-9-reviewer"
		holder = "ses_refused_release_under_a_grant"
	)
	refusesEvery := func(string) (bool, error) { return false, nil }
	for _, path := range []claimReleasePath{
		{name: "the role claim copy names the role", viewed: true},
		{name: "the scan while the copy cannot be served"},
		{name: "the stored row names the role while the copy cannot be served", handsBack: true},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			reg, advance := claimForRelease(t, path, role, holder, roleClaimInstance)
			read := storedRoleClaim(t, reg, role)
			advance(time.Second)
			var granted RoleClaim
			racing := raceReleaseWith(t, reg, role, 1, func() {
				claimRoleAs(t, reg, holder, "example-host", role, roleClaimInstance)
				granted = storedRoleClaim(t, reg, role)
			})

			release, err := reg.ReleaseRefusedRoleClaims(context.Background(), holder, refusesEvery)
			released := release.Released
			if err != nil || len(released) != 0 {
				t.Fatalf("the release under a new grant answered %q, %v; want no role released and no error", released, err)
			}
			if granted.GrantID == "" || granted.GrantID == read.GrantID {
				t.Fatalf("the new grant carries the id %q and the claim the release read %q, want an id of the grant's own", granted.GrantID, read.GrantID)
			}
			if racing.deletes != 1 {
				t.Fatalf("the release sent %d conditional deletes, want one: a claim granted since its read is never deleted", racing.deletes)
			}
			if stood := storedRoleClaim(t, reg, role); !reflect.DeepEqual(stood, granted) {
				t.Fatalf("the claim after the release is %+v, want the new grant %+v untouched", stood, granted)
			}

			release, err = reg.ReleaseRefusedRoleClaims(context.Background(), holder, refusesEvery)
			released = release.Released
			if err != nil || len(released) != 1 || released[0] != role {
				t.Fatalf("the next release answered %q, %v; want %s released and no error", released, err, role)
			}
			assertClaimFreed(t, reg, role)
		})
	}
}

func TestARoleThatTheRuleCannotJudgeIsAnErrorOfTheRefusedClaimsAndNoneOfTheirRelease(t *testing.T) {
	t.Parallel()
	const (
		role   = "legion-infra-infra-9-reviewer"
		holder = "ses_refused_claims_unjudged"
	)
	errRuleUnread := errors.New("the caller's rule could not be read")
	unread := func(string) (bool, error) { return false, errRuleUnread }
	for _, path := range []claimReleasePath{
		{name: "the role claim copy names the role", viewed: true},
		{name: "the scan while the copy cannot be served"},
		{name: "the stored row names the role while the copy cannot be served", handsBack: true},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			reg, _ := claimForRelease(t, path, role, holder, roleClaimInstance)
			before := storedRoleClaim(t, reg, role)

			if read, err := reg.RefusedRoleClaims(context.Background(), holder, unread); len(read) != 0 || !errors.Is(err, errRuleUnread) {
				t.Errorf("the refused claims under a rule that cannot be read are %+v with %v, want none and an error wrapping %v", read, err, errRuleUnread)
			}
			if release, err := reg.ReleaseRefusedRoleClaims(context.Background(), holder, unread); err != nil || len(release.Released) != 0 {
				t.Errorf("the release under a rule that cannot be read freed %q with %v, want no role and no error", release.Released, err)
			}
			if stood := storedRoleClaim(t, reg, role); !reflect.DeepEqual(stood, before) {
				t.Errorf("the claim is now %+v, want it as it stood, %+v", stood, before)
			}
		})
	}
}

func TestADeregistrationLeavesAGrantMadeSinceTheRowsReadStanding(t *testing.T) {
	t.Parallel()
	const (
		role   = "legion-controller"
		holder = "ses_deregistered_under_a_grant"
	)
	path := claimReleasePath{name: "the stored row names the role while the copy cannot be served", handsBack: true}
	for _, by := range []struct {
		name      string
		authority RoleReleaseAuthority
	}{
		{name: "the holder's own process", authority: releasedByItsProcess},
		{name: "the administrator's force", authority: RoleReleaseAuthority{Force: true}},
	} {
		t.Run(by.name, func(t *testing.T) {
			t.Parallel()
			reg, advance := claimForRelease(t, path, role, holder, roleClaimInstance)
			if viewErr := reg.RoleViewErr(); !errors.Is(viewErr, ErrRoleViewNotReady) {
				t.Fatalf("the registry's role claim view refuses with %v, want ErrRoleViewNotReady: a view that answers takes no scan, and the row would control nothing", viewErr)
			}
			read := storedRoleClaim(t, reg, role)
			advance(time.Second)
			var granted RoleClaim
			racing := raceReleaseWith(t, reg, role, 1, func() {
				claimRoleAs(t, reg, holder, "example-host", role, roleClaimInstance)
				granted = storedRoleClaim(t, reg, role)
			})

			if _, err := reg.Remove(context.Background(), holder, nil, by.authority, nil); err != nil {
				t.Fatalf("the deregistration under a new grant: %v, want no error", err)
			}

			if granted.GrantID == "" || granted.GrantID == read.GrantID || granted.ClientInstanceID != roleClaimInstance {
				t.Fatalf("the new grant is %+v over the claim the release read, %+v; want a grant id of its own, to the process %q", granted, read, roleClaimInstance)
			}
			if racing.deletes != 1 {
				t.Fatalf("the deregistration sent %d conditional deletes, want one: the row's release, which a grant made since its read beat; the scan leaves a role the row's release weighed alone", racing.deletes)
			}
			if stood := storedRoleClaim(t, reg, role); !reflect.DeepEqual(stood, granted) {
				t.Fatalf("the claim after the deregistration is %+v, want the new grant %+v untouched", stood, granted)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAReleaseOfReadClaimsLeavesWhatWasWrittenSince(t *testing.T) {
	t.Parallel()
	const (
		role   = "legion-controller"
		holder = "ses_released_as_read"
		other  = "ses_claimed_after_the_release"
	)
	ctx := context.Background()
	for name, renewed := range map[string]bool{"a claim renewed since": true, "control: the claim as it was read": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reg := releasableRoleClaim(t, role, holder, roleClaimInstance)
			read, err := reg.RefusedRoleClaims(ctx, holder, func(string) (bool, error) { return false, nil })
			if err != nil || len(read) != 1 {
				t.Fatalf("the refused claims of %s read %+v, %v; want its one claim", holder, read, err)
			}
			if renewed {
				if _, err := reg.renewRoleClaim(ctx, role, holder, roleClaimInstance, 0, roleEpochStatement{}); err != nil {
					t.Fatalf("renew %s's claim: %v", holder, err)
				}
			}
			before := storedRoleClaim(t, reg, role)
			released, err := reg.ReleaseUnrenewedRoleClaims(ctx, read)
			if err != nil || (len(released) == 0) != renewed {
				t.Fatalf("the release of the claim as it was read answered %q, %v; want it left standing: %t", released, err, renewed)
			}
			if renewed {
				if stood := storedRoleClaim(t, reg, role); !reflect.DeepEqual(stood, before) {
					t.Fatalf("the claim after the release is %+v, want the renewed one untouched, %+v", stood, before)
				}
				return
			}
			assertRoleHolder(t, reg, role, "")
			restored, err := reg.RestoreRoleClaim(ctx, role, read[role])
			back := storedRoleClaim(t, reg, role)
			if err != nil || restored.Revision != back.Revision || back.HolderSessionID != holder || back.GrantID != before.GrantID || back.HolderEpoch() != before.HolderEpoch() {
				t.Fatalf("the claim given back is %+v (answered at revision %d, %v), want %+v at a new revision", back, restored.Revision, err, before)
			}

			if _, err := reg.ReleaseUnrenewedRoleClaims(ctx, map[string]RoleClaim{role: back}); err != nil {
				t.Fatalf("release the claim again: %v", err)
			}
			passHolderEpochOf(t, reg, back)
			claimRoleAs(t, reg, other, "example-host", role, roleClaimSecondInstance)
			if restored, err := reg.RestoreRoleClaim(ctx, role, back); err != nil || restored.Revision != 0 {
				t.Fatalf("the claim was given back over another session's: %+v, %v", restored, err)
			}
			assertRoleHolder(t, reg, role, other)
			if _, err := reg.ReleaseUnrenewedRoleClaims(ctx, map[string]RoleClaim{role: storedRoleClaim(t, reg, role)}); err != nil {
				t.Fatalf("release the other session's claim: %v", err)
			}
			if restored, err := reg.RestoreRoleClaim(ctx, role, back); err != nil || restored.Revision != 0 {
				t.Fatalf("the claim was given back once another session had held the role after it: %+v, %v", restored, err)
			}
		})
	}
}

func TestAReleaseLeavesAClaimRenewedUnderEveryDeleteStanding(t *testing.T) {
	t.Parallel()
	const (
		role   = "legion-controller"
		holder = "ses_released_under_every_renewal"
	)
	reg := releasableRoleClaim(t, role, holder, roleClaimInstance)
	racing := raceReleaseWith(t, reg, role, roleClaimReleaseAttempts, func() {
		if _, err := reg.renewRoleClaim(context.Background(), role, holder, roleClaimInstance, 0, roleEpochStatement{}); err != nil {
			t.Errorf("the holder's renewal that wins the race: %v", err)
		}
	})

	_, err := reg.Remove(context.Background(), holder, []string{contracts.RoleTopicPrefix + role}, releasedByItsProcess, nil)

	if err == nil {
		t.Fatalf("the release of a claim renewed under every delete answered success, want the failure that says the claim is still held")
	}
	if !strings.Contains(err.Error(), role) {
		t.Fatalf("the release failed with %v, want an error naming the role %s it left standing", err, role)
	}
	if racing.deletes != roleClaimReleaseAttempts {
		t.Fatalf("the release sent %d conditional deletes, want the %d it is bounded at", racing.deletes, roleClaimReleaseAttempts)
	}
	assertRoleHolder(t, reg, role, holder)
}

// If this test fails because it is brittle, delete it.
func TestOnlyAHandBackStatingNoProcessMarksAClaimItCannotFree(t *testing.T) {
	t.Parallel()
	const (
		role   = "legion-controller"
		holder = "ses_marked_or_not"
	)
	roleTopic := contracts.RoleTopicPrefix + role
	for name, tc := range map[string]struct {
		topics    []string
		authority RoleReleaseAuthority
		frees     bool
		marks     bool
	}{
		"a hand-back of the role stating no process":       {topics: []string{roleTopic}, marks: true},
		"a hand-back of the role naming another process":   {topics: []string{roleTopic}, authority: RoleReleaseAuthority{ClientInstanceID: roleClaimSecondInstance}},
		"a hand-back of the role by the process it names":  {topics: []string{roleTopic}, authority: releasedByItsProcess, frees: true},
		"the administrator's forced hand-back of the role": {topics: []string{roleTopic}, authority: RoleReleaseAuthority{Force: true}, frees: true},
		"the session-level clear stating no process":       {},
		"the session-level clear by another process":       {authority: RoleReleaseAuthority{ClientInstanceID: roleClaimSecondInstance}},
		"the administrator's forced clear":                 {authority: RoleReleaseAuthority{Force: true}, frees: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reg := releasableRoleClaim(t, role, holder, roleClaimInstance)
			stood := storedRoleClaim(t, reg, role)

			if _, err := reg.Remove(context.Background(), holder, tc.topics, tc.authority, nil); err != nil {
				t.Fatalf("release %s's interests %v: %v", holder, tc.topics, err)
			}

			claim := storedRoleClaim(t, reg, role)
			if tc.frees {
				if claim.Revision != 0 {
					t.Fatalf("the claim stands at revision %d as %+v, want it freed by this release", claim.Revision, claim)
				}
				return
			}
			assertRoleHolder(t, reg, role, holder)
			want := stood
			if tc.marks {
				if claim.Revision == stood.Revision {
					t.Fatalf("the claim still stands at revision %d: the mark never reached the bucket", claim.Revision)
				}
				want.HandedBack, want.Revision, want.Created = true, claim.Revision, claim.Created
			}
			if !reflect.DeepEqual(claim, want) {
				t.Fatalf("the claim after the release is %+v, want %+v: a hand-back writes the mark alone, and every other release writes nothing", claim, want)
			}
		})
	}
}

func TestAMarkThatRacesItsOwnHoldersRenewalLandsOnTheClaimThatStands(t *testing.T) {
	t.Parallel()
	const (
		role   = "legion-controller"
		holder = "ses_marked_under_renewal"
	)
	reg := releasableRoleClaim(t, role, holder, roleClaimInstance)
	racing := &racingUpdateKeyValue{KeyValue: reg.roleKV.Legacy()}
	racing.beforeFirstUpdate = func() {
		if _, err := reg.renewRoleClaim(context.Background(), role, holder, roleClaimInstance, 0, roleEpochStatement{}); err != nil {
			t.Errorf("the holder's renewal that wins the race: %v", err)
		}
	}
	reg.roleKV = withTwin(racing, reg.roleKV)

	if _, err := reg.Remove(context.Background(), holder, []string{contracts.RoleTopicPrefix + role}, RoleReleaseAuthority{}, nil); err != nil {
		t.Fatalf("hand %s's role back under its own renewal: %v", role, err)
	}

	marked := storedRoleClaim(t, reg, role)
	if !marked.HandedBack {
		t.Fatalf("the claim after the hand-back is %+v, want it marked: the release read the renewal and marked the claim it left", marked)
	}
	if marked.HolderSessionID != holder || marked.ClientInstanceID != roleClaimInstance {
		t.Fatalf("the marked claim is held by %q of process %q, want %q of %q", marked.HolderSessionID, marked.ClientInstanceID, holder, roleClaimInstance)
	}
}

func TestAMarkThatRacesAnotherProcessMarksNothing(t *testing.T) {
	t.Parallel()
	const (
		role   = "legion-controller"
		holder = "ses_marked_under_claim"
	)
	reg := releasableRoleClaim(t, role, holder, roleClaimInstance)
	passHolderEpoch(t, reg, role)
	racing := &racingUpdateKeyValue{KeyValue: reg.roleKV.Legacy()}
	racing.beforeFirstUpdate = func() {
		claimRoleAs(t, reg, holder, "example-host", role, roleClaimSecondInstance)
	}
	reg.roleKV = withTwin(racing, reg.roleKV)

	if _, err := reg.Remove(context.Background(), holder, []string{contracts.RoleTopicPrefix + role}, RoleReleaseAuthority{}, nil); err != nil {
		t.Fatalf("hand %s's role back under another process's claim: %v", role, err)
	}

	if racing.updates != 1 {
		t.Fatalf("the release sent %d conditional writes, want one: a claim that is not the one read is never marked", racing.updates)
	}
	stood := storedRoleClaim(t, reg, role)
	if stood.ClientInstanceID != roleClaimSecondInstance || stood.HandedBack {
		t.Fatalf("the standing claim is %+v, want the winner's claim of process %q, unmarked", stood, roleClaimSecondInstance)
	}
}

func TestAMarkThatRacesAFreshGrantByItsOwnProcessMarksNothing(t *testing.T) {
	t.Parallel()
	const (
		role   = "legion-controller"
		holder = "ses_marked_under_its_own_grant"
	)
	for name, later := range map[string]time.Duration{
		"a grant in a later millisecond":  time.Hour,
		"a grant in the same millisecond": 0,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reg := releasableRoleClaim(t, role, holder, roleClaimInstance)
			seeded := storedRoleClaim(t, reg, role)
			reg.now = func() time.Time { return time.UnixMilli(seeded.ClaimedAt).Add(later) }
			var granted RoleClaim
			racing := &racingUpdateKeyValue{KeyValue: reg.roleKV.Legacy()}
			racing.beforeFirstUpdate = func() {
				claimRoleAs(t, reg, holder, "example-host", role, roleClaimInstance)
				granted = storedRoleClaim(t, reg, role)
			}
			reg.roleKV = withTwin(racing, reg.roleKV)

			if _, err := reg.Remove(context.Background(), holder, []string{contracts.RoleTopicPrefix + role}, RoleReleaseAuthority{}, nil); err != nil {
				t.Fatalf("hand %s's role back under its own process's fresh grant: %v", role, err)
			}

			if racing.updates != 1 {
				t.Fatalf("the release sent %d conditional writes, want one: a claim granted since the read is never marked", racing.updates)
			}
			if want := seeded.ClaimedAt + later.Milliseconds(); granted.ClaimedAt != want {
				t.Fatalf("the grant was claimed at %d and the claim the release read at %d, want the grant at %d", granted.ClaimedAt, seeded.ClaimedAt, want)
			}
			if stood := storedRoleClaim(t, reg, role); !reflect.DeepEqual(stood, granted) {
				t.Fatalf("the claim after the hand-back is %+v, want the grant %+v untouched: the hand-back released no claim this grant made", stood, granted)
			}
			assertRoleHolder(t, reg, role, holder)
		})
	}
}

type racingEachUpdateKeyValue struct {
	natsgo.KeyValue

	races        int
	racedUpdates int
	racing       bool
	beforeUpdate func()
}

func (kv *racingEachUpdateKeyValue) Update(key string, value []byte, revision uint64) (uint64, error) {
	if !kv.racing && kv.races < kv.racedUpdates {
		kv.races++
		kv.racing = true
		kv.beforeUpdate()
		kv.racing = false
	}
	return kv.KeyValue.Update(key, value, revision)
}

// If this test fails because it is brittle, delete it.
func TestAHandBackLeavesAClaimRenewedUnderEveryWriteUnmarked(t *testing.T) {
	t.Parallel()
	const (
		role   = "legion-controller"
		holder = "ses_marked_under_every_renewal"
	)
	reg := releasableRoleClaim(t, role, holder, roleClaimInstance)
	racing := &racingEachUpdateKeyValue{
		KeyValue:     reg.roleKV.Legacy(),
		racedUpdates: roleClaimReleaseAttempts,
		beforeUpdate: func() {
			if _, err := reg.renewRoleClaim(context.Background(), role, holder, roleClaimInstance, 0, roleEpochStatement{}); err != nil {
				t.Errorf("the holder's renewal that wins the race: %v", err)
			}
		},
	}
	reg.roleKV = withTwin(racing, reg.roleKV)

	_, err := reg.Remove(context.Background(), holder, []string{contracts.RoleTopicPrefix + role}, RoleReleaseAuthority{}, nil)

	if err == nil {
		t.Fatalf("the hand-back of a claim renewed under every write answered success, want the failure that says the claim is unmarked")
	}
	if !strings.Contains(err.Error(), role) {
		t.Fatalf("the hand-back failed with %v, want an error naming the role %s it left unmarked", err, role)
	}
	if racing.races != roleClaimReleaseAttempts {
		t.Fatalf("the release's mark was raced %d times, want the %d writes it is bounded at", racing.races, roleClaimReleaseAttempts)
	}
	if stood := storedRoleClaim(t, reg, role); stood.HandedBack {
		t.Fatalf("the claim is %+v, want it unmarked: every write of the mark lost its condition", stood)
	}
	assertRoleHolder(t, reg, role, holder)
}

func TestAForcedReleaseThatRacesTheAdoptionOfAClaimNamingNoProcessFreesIt(t *testing.T) {
	t.Parallel()
	const (
		role   = "legion-controller"
		holder = "ses_released_under_adoption"
	)
	reg := releasableRoleClaim(t, role, holder, "")
	passHolderEpoch(t, reg, role)
	racing := raceReleaseWith(t, reg, role, 1, func() {
		if _, err := reg.renewRoleClaim(context.Background(), role, holder, roleClaimInstance, 0, roleEpochStatement{}); err != nil {
			t.Errorf("the registration that adopts the claim under the release: %v", err)
		}
	})

	if _, err := reg.Remove(context.Background(), holder, []string{contracts.RoleTopicPrefix + role}, RoleReleaseAuthority{Force: true}, nil); err != nil {
		t.Fatalf("force %s's claim of %s free under its adoption: %v", holder, role, err)
	}

	if racing.deletes != 2 {
		t.Fatalf("the release sent %d conditional deletes, want two: the one the adoption beat and the one at the revision it left", racing.deletes)
	}
	assertClaimFreed(t, reg, role)
	assertInterestTopicsForSession(t, reg, holder, releaseKeptTopic)
}
