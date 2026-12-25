package store

import (
	"context"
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
