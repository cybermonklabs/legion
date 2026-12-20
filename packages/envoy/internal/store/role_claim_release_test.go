package store

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
)

// releasedByItsProcess is the release POST /v1/interests/unsubscribe makes for the process that
// holds the claims these tests seed (roleClaimInstance): the holder's own instance and no force,
// which is the only release of that shape that frees them.
var releasedByItsProcess = RoleReleaseAuthority{ClientInstanceID: roleClaimInstance}

// claimRoleAs gives sessionID role through the process instance names, as a client's own claim
// does (SetRoleWithPrevious carries the claimant's client instance), so the stored claim says
// which process holds the role and a release can be weighed against it.
func claimRoleAs(t *testing.T, reg *Registry, sessionID, machineID, role, instance string) {
	t.Helper()
	claim := RoleClaimRequest{SessionID: sessionID, MachineID: machineID, ClientInstanceID: instance, Role: role}
	if _, err := reg.SetRoleWithPrevious(context.Background(), claim); err != nil {
		t.Fatalf("claim %s for %s as %q: %v", role, sessionID, instance, err)
	}
}

// releasableRoleClaim opens a registry over an empty pair of buckets, on a clock of the test's
// own (clockedColdRegistry), gives holder role through the process instance names, and leaves
// holder's interest record carrying that role's lane topic beside a topic of its own, so a
// release can be read on both halves at once.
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

// releaseKeptTopic is a topic of the holder's own, neither a role lane nor named by any release
// below: the record must still carry it wherever the record survives.
const releaseKeptTopic = "notifications.team.release"

// A release frees a role claim only for the process the claim names. The holder's own process
// frees it, as an administrator's force does; a second process that resumed the holder's session
// id frees nothing, and neither does a release that names no process at all - a session id names
// no process, so those two releases are indistinguishable from the holder's own but for the
// instance they carry.
//
// The interest half follows the claim in one way: the role's lane topic stays in the record
// wherever the release freed no claim, because that topic is the interest half of a claim that
// still stands and one record serves every process under one session id; the topic goes only
// when the claim does. An empty topics is the session's own deregistration and deletes the
// record whatever the claim did.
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
				if _, err := reg.Remove(context.Background(), holder, []string{roleTopic}, release.authority); err != nil {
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
				if _, err := reg.Remove(context.Background(), holder, nil, release.authority); err != nil {
					t.Fatalf("release every interest of %s: %v", holder, err)
				}
				wantHolder := holder
				if release.frees {
					wantHolder = ""
				}
				assertRoleHolder(t, reg, role, wantHolder)
				assertInterestMissing(t, reg, holder)
			})
		})
	}
}

// A claim of another session is no business of this release, whatever process asks: the holder's
// session id is the first thing weighed, and the process is weighed only after it.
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

	if _, err := reg.Remove(context.Background(), leaving, nil, releasedByItsProcess); err != nil {
		t.Fatalf("release every interest of %s: %v", leaving, err)
	}

	assertRoleHolder(t, reg, role, holder)
	assertInterestMissing(t, reg, leaving)
	assertInterestTopicsForSession(t, reg, holder, releaseKeptTopic, contracts.RoleTopicPrefix+role)
}

// A claim that names no process - one whose claimant stated none: a client of an older build, or
// a session pod's claim of its launch role - names no process a release could match, so no
// deregistration of its session frees it but the administrator's force
// (RoleReleaseAuthority.frees): a release naming a process and one naming none read exactly like
// a second process of that session, and leave the claim exactly as it stands. The
// deregistration deletes the session's interest record either way.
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

			if _, err := reg.Remove(context.Background(), holder, nil, tc.authority); err != nil {
				t.Fatalf("release every interest of %s: %v", holder, err)
			}

			if tc.frees {
				assertRoleHolder(t, reg, role, "")
			} else if stood := storedRoleClaim(t, reg, role); !reflect.DeepEqual(stood, seeded) {
				t.Fatalf("the claim after the release is %+v, want it exactly as it stood, %+v: an absent process matches nothing in a release", stood, seeded)
			}
			assertInterestMissing(t, reg, holder)
		})
	}
}

// RoleReleaseAuthority.frees is the whole rule, and it is asked here record by record: an absent
// instance is no match on either side, where session.InstanceMatches, written for a soft claim's
// predecessor, admits one, so a release that names no process frees nothing and a claim that
// names no process is freed by no process; a force frees whatever the session holds; and no
// release reaches a claim of another session.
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

// A release the authority does not admit leaves the stored claim exactly as it stands - the same
// record at the same revision, not a claim rewritten with the same holder - so the holder's own
// renewal and provenance survive a second process's hand-back untouched.
func TestARefusedReleaseLeavesTheStoredClaimAtItsOwnRevision(t *testing.T) {
	t.Parallel()
	const (
		role   = "legion-controller"
		holder = "ses_releasing_untouched"
	)
	reg := releasableRoleClaim(t, role, holder, roleClaimInstance)
	before := storedRoleClaim(t, reg, role)

	if _, err := reg.Remove(context.Background(), holder, nil, RoleReleaseAuthority{ClientInstanceID: roleClaimSecondInstance}); err != nil {
		t.Fatalf("release every interest of %s: %v", holder, err)
	}

	if after := storedRoleClaim(t, reg, role); !reflect.DeepEqual(after, before) {
		t.Fatalf("the claim is now %+v, want it exactly as it stood, %+v", after, before)
	}
}

// racingEachDeleteKeyValue runs a hook before each of the first racedDeletes conditional deletes
// reaches the bucket, so the claim each one is conditional on can be moved under it. It is the
// wrapper a release that sends more than one delete needs, where racingDeleteKeyValue (kv_test)
// hooks the first delete alone and answers an error of its own: the hook's own writes go through
// this wrapper too and are not hooked again, and every delete is the real one, so the loss it
// suffers is the server's rather than one this wrapper invented.
type racingEachDeleteKeyValue struct {
	natsgo.KeyValue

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

// raceReleaseWith lands the write wins makes against role under each of the first races
// conditional deletes a release sends, which is the race a release meets between its read of the
// claim and the delete conditional on the revision that read returned. It returns the wrapper,
// whose count of deletes is how many the release sent in all.
func raceReleaseWith(t *testing.T, reg *Registry, role string, races int, wins func()) *racingEachDeleteKeyValue {
	t.Helper()
	racing := &racingEachDeleteKeyValue{KeyValue: reg.roleKV.Legacy(), racedDeletes: races, beforeDelete: wins}
	reg.roleKV = withTwin(racing, reg.roleKV)
	return racing
}

// The defect this guards: pi-envoy sends its registration outside the task queue a queued task
// hands a role back in, so the holder's own renewal lands between the release's read of the
// claim and its conditional delete. The delete loses that condition, and a release that read
// nats.ErrKeyExists as "a claim written since is kept" freed nothing and answered success,
// leaving the role with the very process that gave it up. A renewal moves RenewedAt and nothing
// a release weighs, so the release reads the claim again, finds the same session and the same
// process, and deletes the revision that renewal left.
//
// The administrator's forced release takes the same path, over the same renewal.
//
// The release names the role's own lane topic, which is the hand-back a client sends. A
// deregistration of every interest at once, on this registry whose role claim view cannot be
// served (coldRegistry), releases the record's role the same way, and the scan of the role bucket
// a refusing view falls back to (Registry.releaseAllRoleClaims) then leaves that role alone
// (TestADeregistrationLeavesAGrantMadeSinceTheRowsReadStanding), so the deletes counted here
// would be the release's own either way.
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
				if _, err := reg.renewRoleClaim(context.Background(), role, holder, roleClaimInstance, 0); err != nil {
					t.Errorf("the holder's renewal that wins the race: %v", err)
				}
			})

			if _, err := reg.Remove(context.Background(), holder, []string{contracts.RoleTopicPrefix + role}, authority); err != nil {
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

// roleCopyBehindKV is the role bucket as a direct get of a replicated bucket can answer it: a Get
// of key answers older, a claim the bucket has since replaced, or that the bucket holds no claim
// when older is nil, as a copy that has not applied the newest write of the key answers
// (bus.KeyValue.Get says why such a copy can answer). Every other call is the bucket's own, and a
// read from the stream's leader does not go through this handle (bus.KeyValue.GetFromLeader).
// beforeFirstDelete, when it is set, runs before the first delete reaches the bucket; deletes
// counts the deletes sent through this handle or its jetstream twin (roleCopyBehindJS), so it
// runs once.
type roleCopyBehindKV struct {
	natsgo.KeyValue
	key               string
	older             natsgo.KeyValueEntry
	beforeFirstDelete func()
	deletes           int
}

func (kv *roleCopyBehindKV) Get(key string) (natsgo.KeyValueEntry, error) {
	if key != kv.key {
		return kv.KeyValue.Get(key)
	}
	if kv.older == nil {
		return nil, natsgo.ErrKeyNotFound
	}
	return kv.older, nil
}

func (kv *roleCopyBehindKV) Delete(key string, opts ...natsgo.DeleteOpt) error {
	kv.deletes++
	if kv.deletes == 1 && kv.beforeFirstDelete != nil {
		kv.beforeFirstDelete()
	}
	return kv.KeyValue.Delete(key, opts...)
}

// A hand-back by the process a claim names frees the claim even where the copy of the role bucket
// a direct get reaches is behind: the release reads the claim from the bucket stream's leader, and
// reads it there again after a delete that lost its condition (Registry.releaseRoleClaim,
// writeRoleClaim). A copy that has not applied the claim answers the role unclaimed, and a copy a
// write behind the holder's takeover answers the claim of the session it took the role from:
// either way the release sent no delete, the claim stood for the process that gave the role up,
// and the role's lane topic still left the session's record, so the client read the role as
// released. A copy a write behind the holder's renewal, which landed under the release's first
// delete, answers the claim that delete lost on: the release sent its delete at that revision
// again until its attempts ran out, and failed. Control: with a current copy the same release
// frees the claim, so a row fails only for the copy behind.
func TestAReleaseFreesTheClaimACopyBehindTheLeaderAnswers(t *testing.T) {
	t.Parallel()
	const (
		role     = "legion-controller"
		holder   = "ses_released_past_a_copy_behind"
		previous = "ses_held_before_the_takeover"
	)
	roleTopic := contracts.RoleTopicPrefix + role
	// stored is role's record in the bucket now, read past any copy.
	stored := func(t *testing.T, raw natsgo.KeyValue) natsgo.KeyValueEntry {
		t.Helper()
		entry, err := raw.Get(role)
		if err != nil {
			t.Fatalf("read %s's claim from the bucket: %v", role, err)
		}
		return entry
	}
	for _, tc := range []struct {
		name string
		// seed gives holder the role and answers what the copy answers a direct get of it with:
		// nil for no claim at all.
		seed func(t *testing.T, reg *Registry, raw natsgo.KeyValue) natsgo.KeyValueEntry
		// renews lands the holder's renewal under the release's first delete.
		renews bool
	}{
		{
			name: "a copy that has not applied the claim answers the role unclaimed",
			seed: func(t *testing.T, reg *Registry, _ natsgo.KeyValue) natsgo.KeyValueEntry {
				claimRoleAs(t, reg, holder, "example-host", role, roleClaimInstance)
				return nil
			},
		},
		{
			name: "a copy a write behind the takeover answers the claim of the session the holder took the role from",
			seed: func(t *testing.T, reg *Registry, raw natsgo.KeyValue) natsgo.KeyValueEntry {
				claimRoleAs(t, reg, previous, "example-host", role, roleClaimSecondInstance)
				before := stored(t, raw)
				claimRoleAs(t, reg, holder, "example-host", role, roleClaimInstance)
				return before
			},
		},
		{
			name: "a copy a write behind the holder's renewal answers the claim the release's first delete lost on",
			seed: func(t *testing.T, reg *Registry, raw natsgo.KeyValue) natsgo.KeyValueEntry {
				claimRoleAs(t, reg, holder, "example-host", role, roleClaimInstance)
				return stored(t, raw)
			},
			renews: true,
		},
		{
			name: "control: a current copy answers the claim the bucket holds",
			seed: func(t *testing.T, reg *Registry, raw natsgo.KeyValue) natsgo.KeyValueEntry {
				claimRoleAs(t, reg, holder, "example-host", role, roleClaimInstance)
				return stored(t, raw)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			conn, cleanup := connectNATS(t)
			t.Cleanup(cleanup)
			reg, _ := coldRegistry(t, conn)
			if _, err := reg.Upsert(Interest{SessionID: holder, MachineID: "example-host"}, []string{releaseKeptTopic}); err != nil {
				t.Fatalf("register %s's interests: %v", holder, err)
			}
			raw := reg.roleKV.Legacy()
			older := tc.seed(t, reg, raw)
			held := stored(t, raw)
			if claim, err := DecodeRoleClaim(held.Value()); err != nil || claim.HolderSessionID != holder || !claim.HeldByProcess(roleClaimInstance) {
				t.Fatalf("the bucket holds %s's claim %+v (%v), want %s's through %s", role, claim, err, holder, roleClaimInstance)
			}
			copyBehind := &roleCopyBehindKV{KeyValue: raw, key: role, older: older}
			if tc.renews {
				copyBehind.beforeFirstDelete = func() {
					if renewed, err := reg.renewRoleClaim(context.Background(), role, holder, roleClaimInstance, 0); err != nil || !renewed {
						t.Errorf("the holder's renewal that lands under the release's first delete = %t, %v; want it written", renewed, err)
					}
				}
			}
			reg.roleKV = withTwin(copyBehind, reg.roleKV)

			removed, err := reg.Remove(context.Background(), holder, []string{roleTopic}, releasedByItsProcess)
			if err != nil {
				t.Fatalf("hand %s's role back past the copy: %v", holder, err)
			}
			if tc.renews && copyBehind.deletes == 0 {
				t.Fatalf("the release sent no delete through the copy-behind handle, so the holder's renewal never landed under its first delete and this row ran the control's scenario")
			}
			if entry, err := raw.Get(role); !errors.Is(err, natsgo.ErrKeyNotFound) {
				t.Fatalf("the bucket holds %s's claim %v (%v) after its holder's process handed it back, want none: the release decided on what the copy answered", role, entry, err)
			}
			if len(removed) != 1 || removed[0] != roleTopic {
				t.Fatalf("the release answered %v removed, want [%s]", removed, roleTopic)
			}
			assertInterestTopicsForSession(t, reg, holder, releaseKeptTopic)
		})
	}
}

// A claim another claimant landed under the release's read is not the claim the release was
// authorised over, and it is left exactly as that claimant wrote it: the release frees nothing,
// as it frees nothing of a claim it never authorised, and reports no failure - the session is
// removing its interests either way. The row covers both ways another claim can read: another
// session, and the same session id under a second process.
func TestAReleaseThatRacesAnotherClaimantFreesNothing(t *testing.T) {
	t.Parallel()
	const (
		role    = "legion-controller"
		holder  = "ses_released_under_claim"
		another = "ses_winning_claimant"
	)
	for name, winner := range map[string]struct {
		session  string
		instance string
	}{
		"another session's claim":                {session: another, instance: roleClaimSecondInstance},
		"a second process under the holder's id": {session: holder, instance: roleClaimSecondInstance},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reg := releasableRoleClaim(t, role, holder, roleClaimInstance)
			racing := raceReleaseWith(t, reg, role, 1, func() {
				claimRoleAs(t, reg, winner.session, "example-host", role, winner.instance)
			})

			if _, err := reg.Remove(context.Background(), holder, []string{contracts.RoleTopicPrefix + role}, releasedByItsProcess); err != nil {
				t.Fatalf("hand %s's role back under another claim: %v", holder, err)
			}

			if racing.deletes != 1 {
				t.Fatalf("the release sent %d conditional deletes, want one: a claim that is not the one read is never deleted", racing.deletes)
			}
			assertRoleHolder(t, reg, role, winner.session)
			if claim := storedRoleClaim(t, reg, role); claim.ClientInstanceID != winner.instance {
				t.Fatalf("the standing claim names the process %q, want the winner's %q", claim.ClientInstanceID, winner.instance)
			}
		})
	}
}

// The race a release cannot tell from its holder's renewal by the process alone: the role is
// granted again between the release's read of the claim and its conditional delete, so the
// delete loses its condition and the record the release reads again is a fresh grant. That grant
// is no claim the release read, whoever made it - the very process the release states, a second
// process under the holder's session id, or another session - and it stands exactly as its
// claimant wrote it, on each of the three paths a release reaches a claim by and under the
// holder's own release and the administrator's force alike: the claimant's grant landed after
// the release had read the claim it frees, so it is the later word. A release frees the grant it
// read as the holder's renewals (TestAReleaseThatRacesItsOwnHoldersRenewalFreesTheClaim) and the
// adoption of a claim that names no process
// (TestAForcedReleaseThatRacesTheAdoptionOfAClaimNamingNoProcessFreesIt) leave it, and the
// hand-back's mark leaves a fresh grant standing for the same reason
// (TestAMarkThatRacesAFreshGrantByItsOwnProcessMarksNothing).
//
// The grant is stamped a second after the claim the release read, so it differs from that claim
// in both its grant id and the moment it was claimed at.
func TestAReleaseLeavesAClaimGrantedSinceItsReadStanding(t *testing.T) {
	t.Parallel()
	releaseUnderAFreshGrant(t, "ses_released_under_a_grant", "ses_granted_under_a_release", time.Second)
}

// The same race with the grant stamped in the very millisecond of the claim the release read,
// so the moment it was claimed at cannot tell the two apart: the grant id each grant draws does
// (RoleClaim.GrantID, RoleClaim.sameGrant), and the grant stands as it does a second later.
func TestAReleaseLeavesAClaimGrantedInTheMillisecondOfItsReadStanding(t *testing.T) {
	t.Parallel()
	releaseUnderAFreshGrant(t, "ses_released_under_a_same_moment_grant", "ses_granted_in_the_same_moment", 0)
}

// releaseUnderAFreshGrant runs the race of a grant landing between a release's read of the
// claim and its conditional delete, on each of the three release paths, under the holder's own
// release and the administrator's force, for a grant to the process the release states, to a
// second process under holder's id, and to the session another. The grant is stamped
// grantAfter past the claim the release read on the registry's clock; zero stamps it in that
// claim's own millisecond.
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

// The edge's release of a role its registration refuses (ReleaseRefusedRoleClaims) is a forced
// release, so it frees the grant it read and no grant made after that read: the session's claim
// granted again between that release's read and its delete stands after the release, which names
// no role and answers no error, and the next release, which reads that grant, frees it - at the
// edge, the session's next registration. It meets the same race whether the role claim copy names
// the role or, while the copy cannot be served, the scan of the role bucket does, and also where
// the session's stored row names the role while the copy cannot be served: the release of the
// row's role is then the one read of that role, and the scan that follows leaves the role alone
// rather than read the new grant as its own. Controls: with the delete freeing whatever the
// session holds (the force before grant ids decided it), the first release frees the new grant
// and names the role on every path; with the scan reading again a role the row's release weighed,
// it does so where the row names the role.
func TestARefusedRoleReleaseLeavesAGrantMadeSinceItsReadToTheNextRelease(t *testing.T) {
	t.Parallel()
	const (
		role   = "legion-infra-infra-9-reviewer"
		holder = "ses_refused_release_under_a_grant"
	)
	refusesEvery := func(string) bool { return false }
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

			released, err := reg.ReleaseRefusedRoleClaims(context.Background(), holder, refusesEvery)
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

			released, err = reg.ReleaseRefusedRoleClaims(context.Background(), holder, refusesEvery)
			if err != nil || len(released) != 1 || released[0] != role {
				t.Fatalf("the next release answered %q, %v; want %s released and no error", released, err, role)
			}
			assertClaimFreed(t, reg, role)
		})
	}
}

// A deregistration while the role claim copy cannot be served releases the roles the session's
// stored row names and then scans the role bucket for the claims the row does not name
// (Registry.releaseAllRoleClaims). The row here names the role, and the role is granted again to
// the very process the release states between the release of the row's role reading the claim
// and its conditional delete. That release leaves the new grant standing, as every release
// leaves a grant made since its read (releaseUnderAFreshGrant), and the scan that follows leaves
// the role alone rather than read the new grant as its own and free it in the same call: one
// conditional delete, no error, and the new grant standing, under the holder's own release and
// the administrator's force alike. Control: with the scan reading again a role the row's release
// weighed, the deregistration sends a second delete and frees the new grant.
func TestADeregistrationLeavesAGrantMadeSinceTheRowsReadStanding(t *testing.T) {
	t.Parallel()
	const (
		role   = "legion-controller"
		holder = "ses_deregistered_under_a_grant"
	)
	// handsBack keeps the role's lane topic on the stored row (claimForRelease), and no view
	// leaves the copy unservable; the deregistration below names no topic all the same.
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

			if _, err := reg.Remove(context.Background(), holder, nil, by.authority); err != nil {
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

// The bound: a claim renewed under every one of the release's deletes is left standing rather
// than looped on, and the release says so rather than answering success. Three deletes is the
// whole of what one release sends (roleClaimReleaseAttempts), because the loop runs inside an
// HTTP handler and a process registering in a tight loop must not hold a deregistration for as
// long as it keeps writing.
func TestAReleaseLeavesAClaimRenewedUnderEveryDeleteStanding(t *testing.T) {
	t.Parallel()
	const (
		role   = "legion-controller"
		holder = "ses_released_under_every_renewal"
	)
	reg := releasableRoleClaim(t, role, holder, roleClaimInstance)
	racing := raceReleaseWith(t, reg, role, roleClaimReleaseAttempts, func() {
		if _, err := reg.renewRoleClaim(context.Background(), role, holder, roleClaimInstance, 0); err != nil {
			t.Errorf("the holder's renewal that wins the race: %v", err)
		}
	})

	_, err := reg.Remove(context.Background(), holder, []string{contracts.RoleTopicPrefix + role}, releasedByItsProcess)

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

// Which releases mark a claim they could not free (RoleClaim.HandedBack), asked through the one
// call that decides it (Registry.Remove). A release that names the role's own lane topic and
// states no process is a client handing that one role back, and it is the only release that
// marks: it can free nothing, since the claim names a process it cannot be, and the mark is
// what stops the renewal that kept the role with a process that had given it up.
//
// A release naming another process says nothing about the claim this one holds and leaves it
// untouched; the holder's own process and the administrator's force free the claim outright, so
// there is nothing left to mark; and the empty-topics clear is a deregistration of everything
// the session has rather than a hand-back of any one role, so it marks nothing whatever topics
// the stored record turns out to carry.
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

			if _, err := reg.Remove(context.Background(), holder, tc.topics, tc.authority); err != nil {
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
				want.HandedBack, want.Revision = true, claim.Revision
			}
			if !reflect.DeepEqual(claim, want) {
				t.Fatalf("the claim after the release is %+v, want %+v: a hand-back writes the mark alone, and every other release writes nothing", claim, want)
			}
		})
	}
}

// The mark meets the race the delete meets: pi-envoy registers outside the task queue a queued
// task hands the role back in, so the holder's own renewal lands between the release's read of
// the claim and the conditional write of the mark. That write loses its condition, and the
// release reads the claim again: the same session and the same process, so the mark goes on at
// the revision the renewal left. A release that answered success there would leave a claim
// nothing stops renewing, which is the whole of what the mark exists to stop.
func TestAMarkThatRacesItsOwnHoldersRenewalLandsOnTheClaimThatStands(t *testing.T) {
	t.Parallel()
	const (
		role   = "legion-controller"
		holder = "ses_marked_under_renewal"
	)
	reg := releasableRoleClaim(t, role, holder, roleClaimInstance)
	seeded := storedRoleClaim(t, reg, role)
	var renewed bool
	var renewalErr error
	var renewal RoleClaim
	racing := &racingUpdateKeyValue{KeyValue: reg.roleKV.Legacy()}
	racing.beforeFirstUpdate = func() {
		renewed, renewalErr = reg.renewRoleClaim(context.Background(), role, holder, roleClaimInstance, 0)
		if renewalErr == nil && renewed {
			renewal = storedRoleClaim(t, reg, role)
		}
	}
	reg.roleKV = withTwin(racing, reg.roleKV)

	if _, err := reg.Remove(context.Background(), holder, []string{contracts.RoleTopicPrefix + role}, RoleReleaseAuthority{}); err != nil {
		t.Fatalf("hand %s's role back under its own renewal: %v", role, err)
	}

	if racing.updates != 2 {
		t.Fatalf("the hand-back sent %d conditional writes, want the losing mark and its retry over the renewal", racing.updates)
	}
	if !renewed || renewalErr != nil || renewal.Revision <= seeded.Revision {
		t.Fatalf("the racing renewal returned %t (%v), claim %+v, seed %+v; want a successful newer stored renewal", renewed, renewalErr, renewal, seeded)
	}

	marked := storedRoleClaim(t, reg, role)
	if !marked.HandedBack {
		t.Fatalf("the claim after the hand-back is %+v, want it marked: the release read the renewal and marked the claim it left", marked)
	}
	if marked.HolderSessionID != holder || marked.ClientInstanceID != roleClaimInstance {
		t.Fatalf("the marked claim is held by %q of process %q, want %q of %q", marked.HolderSessionID, marked.ClientInstanceID, holder, roleClaimInstance)
	}
	want := renewal
	want.HandedBack, want.Revision = true, marked.Revision
	if marked.Revision <= renewal.Revision || !reflect.DeepEqual(marked, want) {
		t.Fatalf("the marked claim is %+v, want the renewal %+v with only its mark and revision changed", marked, renewal)
	}
}

// A claim another process won under the release's read is not the claim this release was
// handing back: the process holding the role now never gave it up, so no mark is written onto
// it, and the release reports no failure, exactly as it reports none for a delete that met
// another claim.
func TestAMarkThatRacesAnotherProcessMarksNothing(t *testing.T) {
	t.Parallel()
	const (
		role   = "legion-controller"
		holder = "ses_marked_under_claim"
	)
	reg := releasableRoleClaim(t, role, holder, roleClaimInstance)
	racing := &racingUpdateKeyValue{KeyValue: reg.roleKV.Legacy()}
	racing.beforeFirstUpdate = func() {
		claimRoleAs(t, reg, holder, "example-host", role, roleClaimSecondInstance)
	}
	reg.roleKV = withTwin(racing, reg.roleKV)

	if _, err := reg.Remove(context.Background(), holder, []string{contracts.RoleTopicPrefix + role}, RoleReleaseAuthority{}); err != nil {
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

// The race the process behind the claim cannot tell apart on its own: the holder claims the
// role again between the release's read and the conditional write of the mark, from the very
// process the claim it read names. That is a grant and not a renewal - a fresh record, which no
// hand-back has ever released - and marking it would take back a role the holder has just been
// given, through a mark its own registration can no longer clear.
//
// The grant's own id tells the two apart (RoleClaim.GrantID), because every grant writes a new
// one and a renewal leaves it exactly as the claim that took the role left it
// (Registry.renewRoleClaim). The grant's moment cannot: a grant stamped in the very millisecond
// of the claim the release read carries that claim's ClaimedAt. A claim whose grant id is not
// the one read is another claim, so it is left alone and is no error, exactly as a claim another
// process won is.
func TestAMarkThatRacesAFreshGrantByItsOwnProcessMarksNothing(t *testing.T) {
	t.Parallel()
	const (
		role   = "legion-controller"
		holder = "ses_marked_under_its_own_grant"
	)
	for name, later := range map[string]time.Duration{
		// An hour on, so the moment the grant was claimed at is one the seeded claim cannot share.
		"a grant in a later millisecond": time.Hour,
		// No time on: the grant carries the seeded claim's ClaimedAt, its process and its session.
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

			if _, err := reg.Remove(context.Background(), holder, []string{contracts.RoleTopicPrefix + role}, RoleReleaseAuthority{}); err != nil {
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

// racingEachUpdateKeyValue runs a hook before each of the first racedUpdates conditional updates
// reaches the bucket, so the claim each one is conditional on can be moved under it. It is the
// wrapper a release whose mark is written more than once needs, where racingUpdateKeyValue
// (conditional_role_claim_test) hooks the first update alone. The hook's own updates are not
// hooked again - racing says one is running - and every update is the real one, so the loss it
// suffers is the server's rather than one this wrapper invented.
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

// The bound: a claim renewed under every one of the release's conditional writes is left
// unmarked rather than looped on, and the release says so rather than answering success - the
// caller asked for a hand-back and a release that marked nothing must not report that it made
// one. The writes are bounded at roleClaimReleaseAttempts for the reason the deletes are: the
// loop runs inside an HTTP handler.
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
			if _, err := reg.renewRoleClaim(context.Background(), role, holder, roleClaimInstance, 0); err != nil {
				t.Errorf("the holder's renewal that wins the race: %v", err)
			}
		},
	}
	reg.roleKV = withTwin(racing, reg.roleKV)

	_, err := reg.Remove(context.Background(), holder, []string{contracts.RoleTopicPrefix + role}, RoleReleaseAuthority{})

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

// The adoption race under the administrator's force: the claim names no process, which only the
// force frees, and the first registration of its session that states a process adopts it
// (Registry.renewRoleClaim writes that process's instance in) between the release's read and its
// conditional delete. The delete loses its condition, and the record the re-read finds names a
// process where the claim first read named none. That is still the claim the force was sent to
// free, so the release sends its delete again at the revision the adoption left: a release that
// compared the re-read with the claim it first met would stop there and answer success over a
// claim still standing.
//
// A hand-back that states no process frees neither record, so its first write is the mark, and
// the mark follows the adoption onto the claim it read (markRoleClaimHandedBack);
// TestARoleClaimThatNamesNoProcess holds that side of the race, beside the holder's renewal and a
// fresh grant.
func TestAForcedReleaseThatRacesTheAdoptionOfAClaimNamingNoProcessFreesIt(t *testing.T) {
	t.Parallel()
	const (
		role   = "legion-controller"
		holder = "ses_released_under_adoption"
	)
	reg := releasableRoleClaim(t, role, holder, "")
	racing := raceReleaseWith(t, reg, role, 1, func() {
		if _, err := reg.renewRoleClaim(context.Background(), role, holder, roleClaimInstance, 0); err != nil {
			t.Errorf("the registration that adopts the claim under the release: %v", err)
		}
	})

	if _, err := reg.Remove(context.Background(), holder, []string{contracts.RoleTopicPrefix + role}, RoleReleaseAuthority{Force: true}); err != nil {
		t.Fatalf("force %s's claim of %s free under its adoption: %v", holder, role, err)
	}

	if racing.deletes != 2 {
		t.Fatalf("the release sent %d conditional deletes, want two: the one the adoption beat and the one at the revision it left", racing.deletes)
	}
	assertClaimFreed(t, reg, role)
	assertInterestTopicsForSession(t, reg, holder, releaseKeptTopic)
}
