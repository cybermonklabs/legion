package store

import (
	"context"
	"errors"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRoleClaimKeepsItsReadRevision(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		firstGet    string
		gets        int
		conditional bool
	}{
		"a marker at the guard's first get":                          {firstGet: claimToServer, gets: 1},
		"a marker at the guard's second get":                         {firstGet: claimNoMessage, gets: 2},
		"a claim conditional on no entry, a marker at the first get": {firstGet: claimToServer, gets: 1, conditional: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const role, claimant, newer = "kept-read", "ses_kept_read_claimant", "ses_kept_read_newer"
			stream, subject := claimSubject(role)
			conn, cleanup := connectNATS(t)
			t.Cleanup(cleanup)
			fixture := &claimGuardFixture{conn: conn, stream: stream, subject: subject, answers: map[string][]string{
				claimMessageGet: {tc.firstGet, claimToServer},
			}}
			reg := openRegistry(t, conn)
			reg.subjectGuard.Requests = fixture

			var released uint64
			releaseAfterTheRead := func(ctx context.Context, read RoleClaim) error {
				if released != 0 {
					return nil
				}
				if read.Revision != 0 || read.HolderSessionID != "" {
					t.Fatalf("the claim read %+v, want no entry", read)
				}
				data, err := encodeRoleClaim(RoleClaim{HolderSessionID: newer, ClaimedAt: reg.now().UnixMilli(), RenewedAt: reg.now().UnixMilli(), ClientInstanceID: roleClaimSecondInstance})
				if err != nil {
					t.Fatalf("encode the newer claim: %v", err)
				}
				roles := reg.roles().Legacy()
				claimed, err := roles.Create(role, data)
				if err != nil {
					t.Fatalf("land the newer claim: %v", err)
				}
				if err := roles.Delete(role, natsgo.LastRevision(claimed)); err != nil {
					t.Fatalf("release the newer claim: %v", err)
				}
				newest, err := reg.roles().ReadFromLeader(ctx, role)
				if err != nil || newest.Kind != bus.LeaderMarker {
					t.Fatalf("role %s's newest entry after the release is %+v, %v; want its delete marker", role, newest, err)
				}
				released = newest.Revision
				return nil
			}

			claim := RoleClaimRequest{
				SessionID: claimant, MachineID: "example-host", ClientInstanceID: roleClaimInstance, Role: role, Soft: true,
				BeforeTry: releaseAfterTheRead,
			}
			if tc.conditional {
				claim.IfClaimRevision = new(uint64)
			}
			_, _, err := reg.SetRoleWithPrevious(testwait.Context(t), claim)
			if released == 0 {
				t.Fatalf("the claim made no try, so no release landed after its read (answer: %v)", err)
			}
			if gets := fixture.askedFor(claimMessageGet); gets != tc.gets {
				t.Fatalf("the guard read the subject's last message %d times, want %d", gets, tc.gets)
			}
			if tc.conditional {
				var mismatch *ErrRoleClaimRevisionMismatch
				if !errors.As(err, &mismatch) || mismatch.Expected != 0 || mismatch.Actual != 0 || mismatch.Holder != "" {
					t.Fatalf("a claim conditional on no entry that met a newer claim's release answered %v, want a mismatch whose required and read revisions are both 0 and that names no holder", err)
				}
				if want := "role " + role + "'s claim changed after this claim read it at revision 0: its conditional write lost to a write that landed since"; mismatch.Error() != want {
					t.Fatalf("the refusal reads %q, want %q", mismatch.Error(), want)
				}
			} else if !errors.Is(err, bus.ErrChangedSinceRead) || !bus.IsCASConflict(err) {
				t.Fatalf("a claim that read no entry and met a newer claim's release answered %v, want the claim changed since its read, as a conflict", err)
			}
			newest, err := reg.roles().ReadFromLeader(testwait.Context(t), role)
			if err != nil {
				t.Fatalf("read role %s's newest entry: %v", role, err)
			}
			if newest.Kind != bus.LeaderMarker || newest.Revision != released {
				t.Fatalf("role %s's newest entry is of kind %d at revision %d, want the release's marker at %d: the claim wrote at the marker's revision", role, newest.Kind, newest.Revision, released)
			}
		})
	}
}
