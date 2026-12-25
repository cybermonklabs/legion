package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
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

type afterClaimGuardAnswer struct {
	bus.Requester
	reads int
	at    int
	after func()
}

func (r *afterClaimGuardAnswer) RequestWithContext(ctx context.Context, subject string, data []byte) (*natsgo.Msg, error) {
	answer, err := r.Requester.RequestWithContext(ctx, subject, data)
	r.reads++
	if err == nil && r.reads == r.at {
		r.after()
	}
	return answer, err
}

func TestAConditionalClaimKeepsItsGuardRefusalWhenAnotherGrantCommitsBeforeCleanup(t *testing.T) {
	t.Parallel()
	const role, claimant, other = "refused-conditional", "ses_refused_conditional", "ses_intervening_holder"
	stream, subject := claimSubject(role)
	for _, fault := range []struct {
		name    string
		err     error
		answers map[string][]string
		reads   int
		writes  int
	}{
		{name: "write unknown", err: bus.ErrWriteUnknown, reads: 2, writes: 1},
		{
			name: "unreadable", err: bus.ErrUnreadableSubject, reads: 4,
			answers: map[string][]string{
				claimStreamInfo: {claimLeaderInfo(t, stream, subject)},
				claimMessageGet: {claimNoMessage},
			},
		},
		{
			name: "leaderless", err: bus.ErrNoLeaderAnswer, reads: 4,
			answers: map[string][]string{
				claimStreamInfo: {`{"config":{"num_replicas":3},"state":{"messages":0},"cluster":{}}`},
			},
		},
	} {
		t.Run(fault.name, func(t *testing.T) {
			t.Parallel()
			for _, attempt := range []struct {
				name        string
				holder      string
				soft        bool
				conditional bool
			}{
				{name: "conditional outright same process", holder: claimant, conditional: true},
				{name: "conditional soft same process", holder: claimant, soft: true, conditional: true},
				{name: "conditional outright different holder", holder: other, conditional: true},
				{name: "conditional soft different holder", holder: other, soft: true, conditional: true},
				{name: "control nonconditional same process recovery", holder: claimant, soft: true},
			} {
				t.Run(attempt.name, func(t *testing.T) {
					t.Parallel()
					conn, cleanup := connectNATS(t)
					t.Cleanup(cleanup)
					reg := openRegistry(t, conn)
					outside := openRegistry(t, conn)
					registerBeforeClaim(t, reg, claimant, "example-host")
					registerBeforeClaim(t, reg, other, "example-host")
					var refused RoleClaim
					writes := 0
					wrapped := &afterGetKeyValue{KeyValue: reg.roleKV.Legacy(), leader: reg.roleKV}
					wrapped.update = func(key string, value []byte, revision uint64) (uint64, error) {
						writes++
						if key != role || revision != 0 {
							return 0, fmt.Errorf("the refused write names role %q at revision %d, want %q at 0", key, revision, role)
						}
						var err error
						refused, err = DecodeRoleClaim(value)
						if err != nil {
							return 0, err
						}
						return 0, &natsgo.APIError{Code: 400, ErrorCode: natsgo.JSErrCodeStreamWrongLastSequenceConstant, Description: "wrong last sequence"}
					}
					reg.roleKV = withTwin(wrapped, reg.roleKV)
					answers := make(map[string][]string, len(fault.answers))
					for kind, values := range fault.answers {
						answers[kind] = slices.Clone(values)
					}
					fixture := &claimGuardFixture{conn: conn, stream: stream, subject: subject, answers: answers}
					var winner RoleClaim
					guard := &afterClaimGuardAnswer{Requester: fixture, at: fault.reads, after: func() {
						var err error
						_, winner, err = outside.SetRoleWithPrevious(testwait.Context(t), RoleClaimRequest{
							SessionID: attempt.holder, MachineID: "example-host", Role: role, ClientInstanceID: roleClaimInstance,
						})
						if err != nil {
							t.Errorf("commit the intervening claim: %v", err)
						}
					}}
					reg.subjectGuard.Requests = guard
					req := RoleClaimRequest{
						SessionID: claimant, MachineID: "example-host", Role: role, ClientInstanceID: roleClaimInstance, Soft: attempt.soft,
					}
					if attempt.conditional {
						req.IfClaimRevision = new(uint64)
					}

					_, granted, err := reg.SetRoleWithPrevious(testwait.Context(t), req)

					if guard.reads != fault.reads || writes != fault.writes || winner.Revision == 0 || winner.GrantID == "" {
						t.Fatalf("guard reads %d, refused writes %d, intervening claim %+v; want %d reads, %d writes and a stored grant",
							guard.reads, writes, winner, fault.reads, fault.writes)
					}
					if writes != 0 && refused.GrantID == winner.GrantID {
						t.Fatalf("the refused attempt and intervening winner carry the same grant %q", winner.GrantID)
					}
					if attempt.conditional {
						var held *ErrRoleHeld
						var mismatch *ErrRoleClaimRevisionMismatch
						if !errors.Is(err, fault.err) || errors.As(err, &held) || errors.As(err, &mismatch) || bus.IsCASConflict(err) {
							t.Errorf("the conditional claim answered %v, want its guard refusal %v without a held-role or revision conflict", err, fault.err)
						}
						if granted.HolderSessionID != "" || granted.GrantID != "" {
							t.Errorf("the refused conditional claim returned another attempt's grant %+v", granted)
						}
					} else if err != nil || granted.GrantID != winner.GrantID || granted.Revision != winner.Revision {
						t.Errorf("the nonconditional same-process recovery answered %+v, %v; want the standing grant %+v", granted, err, winner)
					}
					standing, readErr := outside.RoleClaimFromLeader(testwait.Context(t), role)
					if readErr != nil || standing.HolderSessionID != attempt.holder || standing.ClientInstanceID != roleClaimInstance ||
						standing.GrantID != winner.GrantID || standing.Revision != winner.Revision {
						t.Fatalf("the stored claim after cleanup is %+v, %v; want the intervening grant %+v unchanged", standing, readErr, winner)
					}
					if row := registeredRow(t, outside, attempt.holder); !slices.Contains(row.Topics, contracts.RoleTopicPrefix+role) {
						t.Errorf("cleanup removed the role topic from the intervening holder's interests: %+v", row)
					}
					if attempt.holder != claimant {
						if row := registeredRow(t, outside, claimant); slices.Contains(row.Topics, contracts.RoleTopicPrefix+role) {
							t.Errorf("cleanup left the refused claimant's role topic: %+v", row)
						}
					}
				})
			}
		})
	}
}

func TestARefusedClaimsCleanupKeepsAnUncertainSameSessionWinnersTopic(t *testing.T) {
	t.Parallel()
	for _, entry := range []string{"refused write", "rollback before write", "restoration after removal"} {
		t.Run(entry, func(t *testing.T) {
			t.Parallel()
			for _, fault := range []string{"listed but unreadable", "listed value fetch missing", "read error"} {
				t.Run(fault, func(t *testing.T) {
					t.Parallel()
					const role, claimant = "uncertain-cleanup", "ses_uncertain_cleanup"
					stream, subject := claimSubject(role)
					conn, cleanup := connectNATS(t)
					t.Cleanup(cleanup)
					reg := openRegistry(t, conn)
					outside := openRegistry(t, conn)
					registerBeforeClaim(t, reg, claimant, "example-host")
					wrapped := &cleanupReadKeyValue{afterGetKeyValue: &afterGetKeyValue{KeyValue: reg.roleKV.Legacy(), leader: reg.roleKV}}
					reg.roleKV = withTwin(wrapped, reg.roleKV)
					fixture := &claimGuardFixture{conn: conn, stream: stream, subject: subject, answers: map[string][]string{
						claimMessageGet: {claimNoMessage},
					}}
					reg.subjectGuard.Requests = fixture
					original := errors.New("the claim stopped before writing")
					var winner RoleClaim
					var winnerInterestRevision uint64
					sent := &beforeCleanupWrite{}
					req := RoleClaimRequest{
						SessionID: claimant, MachineID: "example-host", Role: role, ClientInstanceID: roleClaimInstance,
						IfClaimRevision: new(uint64),
						Sent:            sent,
						BeforeTry: func(ctx context.Context, read RoleClaim) error {
							if read.HolderSessionID != "" || read.Revision != 0 {
								t.Fatalf("the refused attempt initially read %+v, want absence", read)
							}
							commit := func() {
								var err error
								_, winner, err = outside.SetRoleWithPrevious(ctx, RoleClaimRequest{
									SessionID: claimant, MachineID: "example-host", Role: role, ClientInstanceID: roleClaimSecondInstance,
								})
								if err != nil {
									t.Errorf("commit the distinct same-session grant: %v", err)
								}
								if _, revision, err := outside.RefreshAt(ctx, claimant); err != nil {
									t.Errorf("read the winner's interest revision: %v", err)
								} else {
									winnerInterestRevision = revision
								}
								wrapped.readErr = natsgo.ErrKeyNotFound
								switch fault {
								case "listed value fetch missing":
									fixture.answers[claimMessageGet] = []string{claimToServer}
								case "read error":
									wrapped.readErr = errors.New("the cleanup value read failed")
									fixture.answers[claimMessageGet] = []string{`{"error":{"code":503,"err_code":10008,"description":"cleanup read failed"}}`}
								}
							}
							if entry == "restoration after removal" {
								sent.before = commit
								return original
							}
							commit()
							if entry == "refused write" {
								original = bus.ErrUnreadableSubject
								cleanupAnswers := fixture.answers[claimMessageGet]
								fixture.answers[claimMessageGet] = []string{claimNoMessage, claimNoMessage}
								reg.subjectGuard.Requests = &afterClaimGuardAnswer{Requester: fixture, at: 4, after: func() {
									fixture.answers[claimMessageGet] = cleanupAnswers
								}}
								return nil
							}
							return original
						},
					}
					_, granted, err := reg.SetRoleWithPrevious(testwait.Context(t), req)
					if !errors.Is(err, original) || granted.HolderSessionID != "" || granted.GrantID != "" {
						t.Errorf("the refused attempt answered %+v, %v; want no grant and its original refusal %v", granted, err, original)
					}
					wrapped.readErr = nil
					fixture.answers[claimMessageGet] = []string{claimToServer}
					standing, err := outside.RoleClaimFromLeader(testwait.Context(t), role)
					if err != nil || standing.HolderSessionID != claimant || standing.ClientInstanceID != roleClaimSecondInstance ||
						standing.GrantID == "" || standing.GrantID != winner.GrantID || standing.Revision != winner.Revision {
						t.Fatalf("the stored grant after clearing the fault is %+v, %v; want %+v unchanged", standing, err, winner)
					}
					row, interestRevision, err := outside.RefreshAt(testwait.Context(t), claimant)
					if err != nil || !slices.Contains(row.Topics, contracts.RoleTopicPrefix+role) {
						t.Errorf("cleanup removed the possible same-session holder's role topic: %+v, %v", row, err)
					}
					if entry != "restoration after removal" && interestRevision != winnerInterestRevision {
						t.Errorf("uncertain cleanup rewrote the winner's interests at revision %d, want unchanged revision %d", interestRevision, winnerInterestRevision)
					}
				})
			}
		})
	}
}

func TestARefusedClaimsCleanupRemovesOnlyAProvenNonholdersTopic(t *testing.T) {
	t.Parallel()
	for _, entry := range []string{"refused write", "rollback before write"} {
		t.Run(entry, func(t *testing.T) {
			t.Parallel()
			for _, holder := range []string{"", "ses_cleanup_claimant", "ses_cleanup_other"} {
				t.Run("holder="+holder, func(t *testing.T) {
					t.Parallel()
					const role, claimant = "readable-cleanup", "ses_cleanup_claimant"
					conn, cleanup := connectNATS(t)
					t.Cleanup(cleanup)
					reg := openRegistry(t, conn)
					outside := openRegistry(t, conn)
					for _, session := range []string{claimant, "ses_cleanup_other"} {
						registerBeforeClaim(t, reg, session, "example-host")
					}
					refusal := errors.New("the failed claim wrote nothing")
					var winner RoleClaim
					commit := func() {
						if holder != "" {
							var err error
							_, winner, err = outside.SetRoleWithPrevious(testwait.Context(t), RoleClaimRequest{
								SessionID: holder, MachineID: "example-host", Role: role, ClientInstanceID: roleClaimSecondInstance,
							})
							if err != nil {
								t.Errorf("commit the readable winner: %v", err)
							}
						}
					}
					wrapped := &afterGetKeyValue{KeyValue: reg.roleKV.Legacy(), leader: reg.roleKV}
					wrapped.update = func(string, []byte, uint64) (uint64, error) {
						commit()
						return 0, refusal
					}
					reg.roleKV = withTwin(wrapped, reg.roleKV)
					_, granted, err := reg.SetRoleWithPrevious(testwait.Context(t), RoleClaimRequest{
						SessionID: claimant, MachineID: "example-host", Role: role, ClientInstanceID: roleClaimInstance,
						IfClaimRevision: new(uint64),
						BeforeTry: func(context.Context, RoleClaim) error {
							if entry == "rollback before write" {
								commit()
								return refusal
							}
							return nil
						},
					})
					if !errors.Is(err, refusal) || granted.HolderSessionID != "" {
						t.Errorf("the failed claim answered %+v, %v; want no grant and %v", granted, err, refusal)
					}
					standing, err := outside.RoleClaimFromLeader(testwait.Context(t), role)
					if err != nil || standing.HolderSessionID != holder || standing.GrantID != winner.GrantID || standing.Revision != winner.Revision {
						t.Fatalf("the claim after cleanup is %+v, %v; want %+v unchanged", standing, err, winner)
					}
					if row := registeredRow(t, outside, claimant); slices.Contains(row.Topics, contracts.RoleTopicPrefix+role) != (holder == claimant) {
						t.Errorf("the refused claimant's role topic is %+v; want it present only for a same-session winner", row)
					}
				})
			}
		})
	}
}
