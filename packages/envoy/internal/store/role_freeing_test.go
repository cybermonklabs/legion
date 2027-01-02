package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

var errNotRecorded = errors.New("the record did not store")

type freeingCalls struct {
	freed  []string
	passes int
	before func(role, holder string) error
}

func (c *freeingCalls) follow(reg *Registry) {
	record := func(_ context.Context, role, holder string) error {
		c.freed = append(c.freed, role+" of "+holder)
		if c.before != nil {
			return c.before(role, holder)
		}
		return nil
	}
	reg.BeforeRolesAreFreed(RoleFreeing{Release: record, Reap: func() func(context.Context, string, string) error {
		c.passes++
		return record
	}})
}

func reapAll(ctx context.Context, reg *Registry) (RoleClaimSweep, error) {
	later := reg.now().Add(48 * time.Hour)
	reg.now = func() time.Time { return later }
	return reg.ReapRoleClaims(ctx, func(string) bool { return false }, time.Hour, time.Minute)
}

// TestEachWayToFreeARoleRecordsItWhileTheClaimStands frees a role in each way that gives it no new
// holder. The record is made once, while the session still holds the role. Where it cannot be made, the
// claim stays as it is and the release answers the failure, which the reaper counts as skipped.
func TestEachWayToFreeARoleRecordsItWhileTheClaimStands(t *testing.T) {
	t.Parallel()
	const role, holder = "legion-controller", "ses_freeing_holder"
	reaped := errors.New("the pass skipped the claim")
	for _, row := range []struct {
		name string
		free func(ctx context.Context, reg *Registry) error
		want error
	}{
		{"the session's own release", func(ctx context.Context, reg *Registry) error {
			_, err := reg.Remove(ctx, holder, []string{contracts.RoleTopicPrefix + role}, releasedByItsProcess, nil)
			return err
		}, errNotRecorded},
		{"the removal of all its interests", func(ctx context.Context, reg *Registry) error {
			_, err := reg.Remove(ctx, holder, nil, RoleReleaseAuthority{Force: true}, nil)
			return err
		}, errNotRecorded},
		{"the release of the roles that a rule refuses", func(ctx context.Context, reg *Registry) error {
			_, err := reg.ReleaseRefusedRoleClaims(ctx, holder, func(string) (bool, error) { return false, nil })
			return err
		}, errNotRecorded},
		{"the release of a claim that was read before", func(ctx context.Context, reg *Registry) error {
			claim, err := reg.RoleClaim(ctx, role)
			if err != nil {
				return err
			}
			_, err = reg.ReleaseUnrenewedRoleClaims(ctx, map[string]RoleClaim{role: claim})
			return err
		}, errNotRecorded},
		{"the reaper", func(ctx context.Context, reg *Registry) error {
			sweep, err := reapAll(ctx, reg)
			if err == nil && sweep == (RoleClaimSweep{Skipped: 1}) {
				return reaped
			}
			return err
		}, reaped},
	} {
		for _, stores := range []bool{true, false} {
			name := row.name + ", recorded"
			if !stores {
				name = row.name + ", not recorded"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				reg := releasableRoleClaim(t, role, holder, roleClaimInstance)
				before := storedRoleClaim(t, reg, role)
				calls := &freeingCalls{before: func(string, string) error {
					if stood := storedRoleClaim(t, reg, role); stood.Revision != before.Revision {
						t.Errorf("the claim stood at revision %d as its record was made, want %d: the record comes first", stood.Revision, before.Revision)
					}
					if stores {
						return nil
					}
					return errNotRecorded
				}}
				calls.follow(reg)
				err := row.free(t.Context(), reg)
				if want := []string{role + " of " + holder}; !slices.Equal(calls.freed, want) {
					t.Errorf("the release recorded %q, want %q", calls.freed, want)
				}
				after := storedRoleClaim(t, reg, role)
				if stores && (err != nil || after.Revision != 0) {
					t.Errorf("the release answered %v and left the claim %+v, want the role free", err, after)
				}
				if !stores && (!errors.Is(err, row.want) || after.Revision != before.Revision) {
					t.Errorf("the release answered %v and left the claim at revision %d, want %v and revision %d", err, after.Revision, row.want, before.Revision)
				}
			})
		}
	}
}

// TestAReleaseThatFreesNoClaimHereRecordsNothing asks for releases that leave every claim as it is.
func TestAReleaseThatFreesNoClaimHereRecordsNothing(t *testing.T) {
	t.Parallel()
	const role, holder, other = "legion-controller", "ses_kept_holder", "ses_kept_other"
	topics := []string{contracts.RoleTopicPrefix + role}
	remove := func(session string, release RoleReleaseAuthority) func(context.Context, *Registry) error {
		return func(ctx context.Context, reg *Registry) error {
			_, err := reg.Remove(ctx, session, topics, release, nil)
			return err
		}
	}
	reap := func(alive bool, sessionTTL time.Duration) func(context.Context, *Registry) error {
		return func(ctx context.Context, reg *Registry) error {
			_, err := reg.ReapRoleClaims(ctx, func(string) bool { return alive }, sessionTTL, time.Minute)
			return err
		}
	}
	for _, row := range []struct {
		name      string
		elsewhere bool
		act       func(ctx context.Context, reg *Registry) error
	}{
		{"another process of the session", false, remove(holder, RoleReleaseAuthority{ClientInstanceID: roleClaimSecondInstance})},
		{"a session that does not hold the role", false, remove(other, RoleReleaseAuthority{Force: true})},
		{"an earlier epoch than the holder's", false, remove(holder, RoleReleaseAuthority{ClientInstanceID: roleClaimInstance, Stated: NewHolderStatement(HolderEpochs{role: 1}, nil)})},
		{"the reaper, whose holder is alive", false, reap(true, 0)},
		{"the reaper, in the grace after a restart", false, reap(false, time.Hour)},
		{"the reaper, of a role that another program serves", true, reap(false, 0)},
		{"a release of a role that another program serves", true, func(ctx context.Context, reg *Registry) error {
			_, err := reg.Remove(ctx, holder, topics, RoleReleaseAuthority{
				ClientInstanceID: roleClaimInstance,
				Elsewhere: func(context.Context, string, uint64, bool) (ReleaseElsewhere, error) {
					return func(context.Context) (bool, error) { return false, nil }, nil
				},
			}, nil)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reg := releasableRoleClaim(t, role, holder, roleClaimInstance)
			registerBeforeClaim(t, reg, other, "example-host")
			before := storedRoleClaim(t, reg, role)
			reg.started = before.Created.Add(time.Hour)
			reg.now = func() time.Time { return reg.started.Add(time.Minute) }
			if row.elsewhere {
				reg.GuardRoles(func(string) error { return ErrServedElsewhere }, nil)
			}
			calls := &freeingCalls{}
			calls.follow(reg)
			err := row.act(t.Context(), reg)
			reg.GuardRoles(nil, nil)
			after := storedRoleClaim(t, reg, role)
			if err != nil || after.HolderSessionID != holder || after.ClaimedAt != before.ClaimedAt {
				t.Errorf("answered %v and left the claim %+v, want no error and %s to hold the role", err, after, holder)
			}
			if len(calls.freed) != 0 {
				t.Errorf("recorded %q, want nothing recorded: no claim was freed here", calls.freed)
			}
		})
	}
}

// TestAReleaseThatMeetsARenewalRecordsTheRoleOnce renews the claim while its record is made, so the
// release's first delete meets a newer claim and its second one frees it.
func TestAReleaseThatMeetsARenewalRecordsTheRoleOnce(t *testing.T) {
	t.Parallel()
	const role, holder = "legion-controller", "ses_renewed_release"
	reg := releasableRoleClaim(t, role, holder, roleClaimInstance)
	before := storedRoleClaim(t, reg, role)
	calls := &freeingCalls{before: func(string, string) error {
		reg.timers.(*clocktest.Fake).Advance(time.Minute)
		renewed, err := reg.renewRoleClaim(t.Context(), role, holder, roleClaimInstance, 0, roleEpochStatement{})
		if stood := storedRoleClaim(t, reg, role); err != nil || stood.Revision == before.Revision {
			t.Errorf("the renewal under the release answered %v (%v) and left revision %d, want a newer one", renewed, err, stood.Revision)
		}
		return nil
	}}
	calls.follow(reg)
	_, err := reg.Remove(t.Context(), holder, []string{contracts.RoleTopicPrefix + role}, releasedByItsProcess, nil)
	if after := storedRoleClaim(t, reg, role); err != nil || after.Revision != 0 {
		t.Errorf("the release answered %v and left the claim %+v, want the role free", err, after)
	}
	if want := []string{role + " of " + holder}; !slices.Equal(calls.freed, want) {
		t.Errorf("the release recorded %q, want %q: one record is enough for all its deletes", calls.freed, want)
	}
}

// TestAReaperPassBeginsItsRecordsOnceAndGoesOnPastAClaimThatItCouldNotRecord reaps three roles. The
// second cannot be recorded, so the pass leaves it with a line in the log and frees the other two, and
// the next pass frees it.
func TestAReaperPassBeginsItsRecordsOnceAndGoesOnPastAClaimThatItCouldNotRecord(t *testing.T) {
	t.Parallel()
	reg, raw, start, _ := clockedColdRegistry(t)
	roles := []string{"legion-first", "legion-second", "legion-third"}
	for _, role := range roles {
		putRenewedRoleClaim(t, raw, role, "ses_reaped_"+role, roleClaimInstance, start)
	}
	logs, logger := ownLogs()
	reg.log = logger
	calls := &freeingCalls{before: func(role, _ string) error {
		if role == roles[1] {
			return errNotRecorded
		}
		return nil
	}}
	calls.follow(reg)

	sweep, err := reapAll(t.Context(), reg)
	if want := (RoleClaimSweep{Reaped: 2, Skipped: 1}); err != nil || sweep != want || calls.passes != 1 || len(calls.freed) != len(roles) {
		t.Errorf("the pass answered %+v (%v), began %d times and recorded %q; want %+v, one beginning and each role once", sweep, err, calls.passes, calls.freed, want)
	}
	if holder := storedRoleClaim(t, reg, roles[1]).HolderSessionID; holder != "ses_reaped_"+roles[1] {
		t.Errorf("the role that could not be recorded is held by %q, want its holder", holder)
	}
	if logged := logs.String(); !strings.Contains(logged, "role reaper skipped a claim it could not release") || !strings.Contains(logged, errNotRecorded.Error()) {
		t.Errorf("the pass logged %s, want the claim that it skipped and why", logged)
	}

	calls.before = nil
	if sweep, err := reapAll(t.Context(), reg); err != nil || sweep != (RoleClaimSweep{Reaped: 1}) {
		t.Errorf("the next pass answered %+v (%v), want it to free the role that was left", sweep, err)
	}
}

// TestAReaperPassThatIsEndedWhileItRecordsEndsThere ends the pass's context as it makes its first record.
func TestAReaperPassThatIsEndedWhileItRecordsEndsThere(t *testing.T) {
	t.Parallel()
	reg, raw, start, _ := clockedColdRegistry(t)
	for _, role := range []string{"legion-first", "legion-second"} {
		putRenewedRoleClaim(t, raw, role, "ses_ended_"+role, roleClaimInstance, start)
	}
	logs, logger := ownLogs()
	reg.log = logger
	ctx, end := context.WithCancel(t.Context())
	calls := &freeingCalls{before: func(string, string) error {
		end()
		return ctx.Err()
	}}
	calls.follow(reg)
	sweep, err := reapAll(ctx, reg)
	if !errors.Is(err, context.Canceled) || sweep != (RoleClaimSweep{}) || len(calls.freed) != 1 || logs.String() != "" {
		t.Errorf("the pass answered %+v (%v), recorded %q and logged %q; want it to end at its first record with no line for a role", sweep, err, calls.freed, logs.String())
	}
}

// TestARemovalOfAllWhoseRecordDoesNotStoreNamesTheRoleOnlyToACallerWhoMayKnowOfIt removes all of a
// session's interests while the record of its role cannot be made. Who may not know of the role hears no
// more than after a claim that cannot be deleted.
func TestARemovalOfAllWhoseRecordDoesNotStoreNamesTheRoleOnlyToACallerWhoMayKnowOfIt(t *testing.T) {
	t.Parallel()
	const role, holder = "PRIV.reviewer", "ses_freeing_unnamed"
	notStored := errors.New("the record of role " + role + " did not store")
	for way, open := range map[string]func(t *testing.T) *Registry{
		"the view names it": func(t *testing.T) *Registry { return releasableRoleClaim(t, role, holder, roleClaimInstance) },
		"a scan finds it": func(t *testing.T) *Registry {
			reg, _ := unreadableRoleBucketRegistry(t, holder, []string{role})
			return reg
		},
	} {
		for _, row := range []struct {
			name  string
			holds bool
			err   error
		}{
			{"the caller may not know of it", false, nil},
			{"nobody can say whether the caller may", false, errors.New("unread")},
			{"the caller may know of it", true, nil},
		} {
			t.Run(way+", "+row.name, func(t *testing.T) {
				t.Parallel()
				reg := open(t)
				calls := &freeingCalls{before: func(string, string) error { return notStored }}
				calls.follow(reg)
				release := releasedByItsProcess
				release.Rule = func(string) (bool, error) { return row.holds, row.err }
				_, err := reg.Remove(t.Context(), holder, nil, release, nil)
				if !errors.Is(err, notStored) {
					t.Fatalf("answered %v, want the cause %v", err, notStored)
				}
				if named := strings.Contains(err.Error(), role); named != row.holds {
					t.Errorf("answered %q, want the role named: %t", err, row.holds)
				}
				if !row.holds && err.Error() != ErrUnnamedRole.Error() {
					t.Errorf("answered %q, want %q and no more", err, ErrUnnamedRole)
				}
			})
		}
	}
}
