package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestAReleaseAsksTheOtherProgramBeforeItChangesAnything(t *testing.T) {
	t.Parallel()
	const (
		here, first, second = "legion-controller", "legion-elsewhere-first", "legion-elsewhere-second"
		holder              = "ses_release_elsewhere"
	)
	notNow := errors.New("not now")
	for _, row := range []struct {
		name           string
		refused, fails string
		acts           []string
		stays, inPart  bool
		want           error
	}{
		{"every release is ready", "", "", []string{"ready " + first, "ready " + second, "release " + first, "release " + second}, false, false, nil},
		{"the second is not ready", second, "", []string{"ready " + first, "ready " + second}, true, false, notNow},
		{"the first fails", "", first, []string{"ready " + first, "ready " + second, "release " + first}, true, false, notNow},
		{"the second fails", "", second, []string{"ready " + first, "ready " + second, "release " + first, "release " + second}, true, true, notNow},
	} {
		for _, all := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, all %t", row.name, all), func(t *testing.T) {
				t.Parallel()
				reg := releasableRoleClaim(t, here, holder, roleClaimInstance)
				for _, role := range []string{first, second} {
					if _, err := reg.FollowRole(t.Context(), holder, "example-host", role, "", nil); err != nil {
						t.Fatal(err)
					}
				}
				reg.GuardRoles(func(role string) error {
					if role == here {
						return nil
					}
					return ErrServedElsewhere
				}, nil, nil)
				var acts []string
				topics := []string{contracts.RoleTopicPrefix + here, contracts.RoleTopicPrefix + first, contracts.RoleTopicPrefix + second}
				if all {
					topics = nil
				}
				_, err := reg.Remove(t.Context(), holder, topics, RoleReleaseAuthority{
					ClientInstanceID: roleClaimInstance,
					Elsewhere: func(_ context.Context, role string, _ uint64, _ bool) (ReleaseElsewhere, error) {
						acts = append(acts, "ready "+role)
						if role == row.refused {
							return nil, notNow
						}
						return func(context.Context) (bool, error) {
							acts = append(acts, "release "+role)
							if role == row.fails {
								return false, notNow
							}
							return false, nil
						}, nil
					},
				}, nil)
				if !errors.Is(err, row.want) || errors.Is(err, ErrReleasedInPart) != row.inPart {
					t.Errorf("answered %v, want %v and in part: %t", err, row.want, row.inPart)
				}
				if !slices.Equal(acts, row.acts) {
					t.Errorf("asked the other program %v, want %v", acts, row.acts)
				}
				if stays := storedRoleClaim(t, reg, here).HolderSessionID == holder; stays != row.stays {
					t.Errorf("the role that is served here is held: %t, want %t", stays, row.stays)
				}
			})
		}
	}
}

func TestARemovalOfAllNamesTheRoleThatStopsItOnlyToACallerWhoMayKnowOfIt(t *testing.T) {
	t.Parallel()
	const role, holder = "PRIV.reviewer", "ses_release_unnamed"
	notNow := errors.New("role " + role + " is moving")
	rule := func(holds bool, err error) RoleRule { return func(string) (bool, error) { return holds, err } }
	for stop, at := range map[string]struct {
		guard, ready, release error
		byScan                bool
	}{
		"nobody serves it":                   {guard: notNow, ready: notNow},
		"nobody serves it, and a scan finds": {guard: notNow, ready: notNow, byScan: true},
		"its program is not ready":           {guard: ErrServedElsewhere, ready: notNow},
		"its program does not release it":    {guard: ErrServedElsewhere, release: notNow},
	} {
		for _, row := range []struct {
			name    string
			topics  []string
			release RoleReleaseAuthority
			named   bool
		}{
			{"the caller may not know of it", nil, RoleReleaseAuthority{Rule: rule(false, nil)}, false},
			{"nobody can say whether the caller may", nil, RoleReleaseAuthority{Rule: rule(false, errors.New("unread"))}, false},
			{"the caller may know of it", nil, RoleReleaseAuthority{Rule: rule(true, nil)}, true},
			{"the caller has no rule", nil, RoleReleaseAuthority{}, true},
			{"the caller states its epoch", nil, RoleReleaseAuthority{Rule: rule(false, nil), Stated: NewHolderStatement(HolderEpochs{role: 1}, nil)}, true},
			{"the caller names it", []string{contracts.RoleTopicPrefix + role}, RoleReleaseAuthority{Rule: rule(false, nil)}, true},
		} {
			t.Run(stop+", "+row.name, func(t *testing.T) {
				t.Parallel()
				var reg *Registry
				if at.byScan {
					reg, _ = unreadableRoleBucketRegistry(t, holder, []string{role})
				} else {
					reg = releasableRoleClaim(t, role, holder, roleClaimInstance)
				}
				reg.GuardRoles(func(string) error { return at.guard }, nil, nil)
				release := row.release
				release.ClientInstanceID = roleClaimInstance
				release.Elsewhere = func(context.Context, string, uint64, bool) (ReleaseElsewhere, error) {
					return func(context.Context) (bool, error) { return false, at.release }, at.ready
				}
				_, err := reg.Remove(t.Context(), holder, row.topics, release, nil)
				if !errors.Is(err, notNow) {
					t.Fatalf("answered %v, want the cause %v", err, notNow)
				}
				if named := strings.Contains(err.Error(), role); named != row.named {
					t.Errorf("answered %q, want the role named: %t", err, row.named)
				}
				if !row.named && err.Error() != "one of the session's roles cannot be checked or released now" {
					t.Errorf("answered %q, want nothing but that a role cannot be released now", err)
				}
			})
		}
	}
}

func TestARemovalOfAllThatIsRefusedChangesNothingOrSaysThatItHadBegun(t *testing.T) {
	t.Parallel()
	const first, second, holder, machine, chat = "INFRA.a-first", "INFRA.b-second", "ses_release_begun", "example-host", "notifications.chat"
	notNow := errors.New("not now")
	for way, open := range map[string]func(t *testing.T) *Registry{
		"the view names both": func(t *testing.T) *Registry {
			conn, cleanup := connectNATS(t)
			t.Cleanup(cleanup)
			reg := openRegistry(t, conn)
			if _, err := reg.Upsert(Interest{SessionID: holder, MachineID: machine}, []string{chat}); err != nil {
				t.Fatal(err)
			}
			for _, role := range []string{first, second} {
				putRenewedRoleClaim(t, reg.roles().Legacy(), role, holder, roleClaimInstance, reg.now())
			}
			waitForHeld(t, reg, holder, first, second)
			return reg
		},
		"a scan finds both": func(t *testing.T) *Registry {
			reg, _ := unreadableRoleBucketRegistry(t, holder, []string{first, second})
			return reg
		},
		"the row names the first and a scan finds the second": func(t *testing.T) *Registry {
			reg, _ := unreadableRoleBucketRegistry(t, holder, []string{second})
			claimRoleAs(t, reg, holder, machine, first, roleClaimInstance)
			return reg
		},
	} {
		for _, row := range []struct {
			name    string
			refusal error
			turns   bool
		}{
			{"the second is refused from the start", notNow, false},
			{"the second is refused once the first is free", notNow, true},
			{"another program serves the second once the first is free", ErrServedElsewhere, true},
		} {
			t.Run(way+", "+row.name, func(t *testing.T) {
				t.Parallel()
				reg := open(t)
				claims, before := reg.roles().Legacy(), registeredRow(t, reg, holder)
				reg.GuardRoles(func(role string) error {
					if role != second {
						return nil
					}
					if _, err := claims.Get(first); row.turns && err == nil {
						return nil
					}
					return row.refusal
				}, nil, nil)
				_, err := reg.Remove(t.Context(), holder, nil, releasedByItsProcess, nil)
				reg.GuardRoles(nil, nil, nil)
				if !errors.Is(err, row.refusal) || errors.Is(err, ErrReleasedInPart) != row.turns {
					t.Errorf("answered %v, want %v, and that it had begun: %t", err, row.refusal, row.turns)
				}
				if free := storedRoleClaim(t, reg, first).Revision == 0; free != row.turns {
					t.Errorf("after the refusal the first role is free: %t, want %t", free, row.turns)
				}
				if claim := storedRoleClaim(t, reg, second); claim.HolderSessionID != holder {
					t.Errorf("after the refusal the second role has the claim %+v, want it held by %s", claim, holder)
				}
				assertInterestTopicsForSession(t, reg, holder, before.Topics...)
				if _, err := reg.Remove(t.Context(), holder, nil, releasedByItsProcess, nil); err != nil {
					t.Errorf("the same removal again answered %v", err)
				}
				assertClaimFreed(t, reg, first)
				assertClaimFreed(t, reg, second)
				assertInterestTopicsForSession(t, reg, holder)
			})
		}
	}
}

func TestAReleaseByNameThatFailsOnceTheRoleIsFreeSaysThatItHadBegunAndNamesNoOtherRole(t *testing.T) {
	t.Parallel()
	const role, holder, machine, project = "INFRA.named", "ses_release_named", "example-host", "example"
	controller, lane := contracts.ControllerRoleToken(project), contracts.LegionNoticeTopicPrefix+project+contracts.ControllerNoticeSuffix
	reg := releasableRoleClaim(t, controller, holder, roleClaimInstance)
	claimRoleAs(t, reg, holder, machine, role, roleClaimInstance)
	if _, err := reg.Upsert(Interest{SessionID: holder, MachineID: machine}, []string{lane}); err != nil {
		t.Fatal(err)
	}
	if row := registeredRow(t, reg, holder); !slices.Contains(row.Topics, lane) {
		t.Fatalf("UNKNOWN: the row holds %v and not the notice lane %s, whose holder a write of the row reads", row.Topics, lane)
	}
	notNow := errors.New("role " + controller + " is moving")
	var asked atomic.Int32
	reg.GuardRoles(func(of string) error {
		if of == controller && asked.Add(1) > 1 {
			return notNow
		}
		return nil
	}, nil, nil)
	release := releasedByItsProcess
	release.Rule = func(of string) (bool, error) { return of != controller, nil }
	_, err := reg.Remove(t.Context(), holder, []string{contracts.RoleTopicPrefix + role}, release, nil)
	reg.GuardRoles(nil, nil, nil)
	if !errors.Is(err, notNow) || !errors.Is(err, ErrReleasedInPart) {
		t.Fatalf("answered %v, want %v, and that the release had begun", err, notNow)
	}
	if strings.Contains(err.Error(), controller) {
		t.Errorf("answered %q to a caller who may not know of the role %s, want it unnamed", err, controller)
	}
	assertClaimFreed(t, reg, role)
}

func TestARenewalThatNobodyCanJudgeCountsAsFailedAndOneOfAnotherProgramDoesNot(t *testing.T) {
	t.Parallel()
	const role, holder = "legion-controller", "ses_renewal_elsewhere"
	for _, row := range []struct {
		name    string
		refusal error
		failed  bool
	}{{"served elsewhere", ErrServedElsewhere, false}, {"nobody can say", errors.New("the record cannot be read"), true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reg := releasableRoleClaim(t, role, holder, roleClaimInstance)
			before := storedRoleClaim(t, reg, role)
			reg.GuardRoles(func(string) error { return row.refusal }, nil, nil)
			renewal, err := reg.RenewRoleClaims(t.Context(), holder, roleClaimInstance, Interest{SessionID: holder, Topics: []string{contracts.RoleTopicPrefix + role}}, 0, nil, HolderStatement{})
			if err != nil || len(renewal.Renewed) != 0 {
				t.Errorf("the renewal answered %+v: %v, want nothing renewed and no error", renewal, err)
			}
			if _, failed := reg.RenewalFailedWithin(role, holder, time.Hour); failed != row.failed {
				t.Errorf("the renewal is recorded as failed: %t, want %t", failed, row.failed)
			}
			reg.GuardRoles(func(string) error { return nil }, nil, nil)
			if after := storedRoleClaim(t, reg, role); after.Revision != before.Revision {
				t.Errorf("the claim went from revision %d to %d", before.Revision, after.Revision)
			}
		})
	}
}
