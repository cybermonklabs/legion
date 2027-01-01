package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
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
				}, nil)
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
			reg.GuardRoles(func(string) error { return row.refusal }, nil)
			renewal, err := reg.RenewRoleClaims(t.Context(), holder, roleClaimInstance, Interest{SessionID: holder, Topics: []string{contracts.RoleTopicPrefix + role}}, 0, nil, HolderStatement{})
			if err != nil || len(renewal.Renewed) != 0 {
				t.Errorf("the renewal answered %+v: %v, want nothing renewed and no error", renewal, err)
			}
			if _, failed := reg.RenewalFailedWithin(role, holder, time.Hour); failed != row.failed {
				t.Errorf("the renewal is recorded as failed: %t, want %t", failed, row.failed)
			}
			reg.GuardRoles(func(string) error { return nil }, nil)
			if after := storedRoleClaim(t, reg, role); after.Revision != before.Revision {
				t.Errorf("the claim went from revision %d to %d", before.Revision, after.Revision)
			}
		})
	}
}
