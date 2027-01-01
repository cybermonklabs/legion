package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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

type cleanupReadKeyValue struct {
	*afterGetKeyValue
	beforeRead   func()
	read         func(context.Context, string) (natsgo.KeyValueEntry, error)
	readRevision func(context.Context, string, uint64) (natsgo.KeyValueEntry, error)
	readErr      error
}

func (kv *cleanupReadKeyValue) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	if before := kv.beforeRead; before != nil {
		kv.beforeRead = nil
		before()
	}
	if kv.read != nil {
		return kv.read(ctx, key)
	}
	if kv.readErr != nil {
		return nil, kv.readErr
	}
	return kv.afterGetKeyValue.NewestFromLeader(ctx, key)
}

func (kv *cleanupReadKeyValue) RevisionFromLeader(ctx context.Context, key string, revision uint64) (natsgo.KeyValueEntry, error) {
	if kv.readRevision != nil {
		return kv.readRevision(ctx, key, revision)
	}
	if kv.readErr != nil {
		return nil, kv.readErr
	}
	return kv.leader.GetRevisionFromLeader(ctx, key, revision)
}

type beforeCleanupWrite struct {
	before func()
}

func (s *beforeCleanupWrite) Inc(...[2]string) {
	if before := s.before; before != nil {
		s.before = nil
		before()
	}
}

func TestAConditionalClaimKeepsItsGuardRefusalWhenAnotherGrantCommitsBeforeCleanup(t *testing.T) {
	t.Parallel()
	const role, claimant, other = "refused-conditional", "ses_refused_conditional", "ses_intervening_holder"
	stream, subject := claimSubject(role)
	for _, fault := range []struct {
		name    string
		err     error
		detail  string
		refusal *natsgo.APIError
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
				claimStreamInfo: {`{"type":"io.nats.jetstream.api.v1.stream_info_response","config":{"name":"` + stream + `","num_replicas":3},"state":{"messages":0},"cluster":{}}`},
			},
		},
		{
			name: "initial guard API failure", detail: "initial guard unavailable", reads: 1,
			answers: map[string][]string{
				claimStreamInfo: {`{"type":"io.nats.jetstream.api.v1.stream_info_response","error":{"code":503,"err_code":10008,"description":"initial guard unavailable"}}`},
			},
		},
		{
			name: "initial guard GET failure", detail: "initial guard value unavailable", reads: 2,
			answers: map[string][]string{
				claimStreamInfo: {claimLeaderInfo(t, stream, subject)},
				claimMessageGet: {`{"error":{"code":503,"err_code":10008,"description":"initial guard value unavailable"}}`},
			},
		},
		{
			name: "10164 followed by reread API failure", detail: "guard reread unavailable", reads: 2, writes: 1,
			answers: map[string][]string{
				claimStreamInfo: {claimToServer, `{"type":"io.nats.jetstream.api.v1.stream_info_response","error":{"code":503,"err_code":10008,"description":"guard reread unavailable"}}`},
			},
		},
		{
			name: "10071 above zero followed by reread API failure", detail: "guard reread unavailable", reads: 2, writes: 1,
			refusal: &natsgo.APIError{Code: 400, ErrorCode: natsgo.JSErrCodeStreamWrongLastSequence, Description: "wrong last sequence: 7"},
			answers: map[string][]string{
				claimStreamInfo: {claimToServer, `{"type":"io.nats.jetstream.api.v1.stream_info_response","error":{"code":503,"err_code":10008,"description":"guard reread unavailable"}}`},
			},
		},
		{
			name: "10164 followed by reread GET failure", detail: "guard value reread unavailable", reads: 3, writes: 1,
			answers: map[string][]string{
				claimStreamInfo: {claimToServer, claimLeaderInfo(t, stream, subject)},
				claimMessageGet: {`{"error":{"code":503,"err_code":10008,"description":"guard value reread unavailable"}}`},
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
				{name: "nonconditional known nonwrite same process", holder: claimant, soft: true},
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
					wrapped := &cleanupReadKeyValue{afterGetKeyValue: &afterGetKeyValue{KeyValue: reg.roleKV.Legacy(), leader: reg.roleKV}}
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
						if fault.refusal != nil {
							return 0, fault.refusal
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
					reg.subjectGuard.Requests = fixture
					req := RoleClaimRequest{
						SessionID: claimant, MachineID: "example-host", Role: role, ClientInstanceID: roleClaimInstance, Soft: attempt.soft,
						BeforeTry: func(context.Context, RoleClaim) error {
							wrapped.beforeRead = func() {
								var err error
								_, winner, err = outside.SetRoleWithPrevious(testwait.Context(t), RoleClaimRequest{
									SessionID: attempt.holder, MachineID: "example-host", Role: role, ClientInstanceID: roleClaimInstance,
								})
								if err != nil {
									t.Errorf("commit the intervening claim: %v", err)
								}
							}
							return nil
						},
					}
					if attempt.conditional {
						req.IfClaimRevision = new(uint64)
					}

					_, granted, err := reg.SetRoleWithPrevious(testwait.Context(t), req)

					reads := fixture.askedFor(claimStreamInfo) + fixture.askedFor(claimMessageGet)
					if reads != fault.reads || writes != fault.writes || winner.Revision == 0 || winner.GrantID == "" {
						t.Fatalf("guard reads %d, refused writes %d, intervening claim %+v; want %d reads, %d writes and a stored grant",
							reads, writes, winner, fault.reads, fault.writes)
					}
					if writes != 0 && refused.GrantID == winner.GrantID {
						t.Fatalf("the refused attempt and intervening winner carry the same grant %q", winner.GrantID)
					}
					if attempt.conditional {
						var held *ErrRoleHeld
						var mismatch *ErrRoleClaimRevisionMismatch
						causeMatches := errors.Is(err, fault.err)
						if fault.detail != "" {
							var cause *jetstream.APIError
							causeMatches = errors.As(err, &cause) && cause.Code == 503 && cause.Description == fault.detail
						}
						if !causeMatches || errors.As(err, &held) || errors.As(err, &mismatch) || bus.IsCASConflict(err) {
							t.Errorf("the conditional claim answered %v, want its guard refusal %v (%s) without a held-role or revision conflict", err, fault.err, fault.detail)
						}
						if granted.HolderSessionID != "" || granted.GrantID != "" {
							t.Errorf("the refused conditional claim returned another attempt's grant %+v", granted)
						}
					} else {
						var notApplied *bus.GuardedWriteNotAppliedError
						if !errors.As(err, &notApplied) || bus.IsCASConflict(err) || granted.HolderSessionID != "" || granted.GrantID != "" || granted.Revision != 0 {
							t.Errorf("the nonconditional known nonwrite answered %+v, %v; want its guard refusal without adopting the distinct standing grant %+v", granted, err, winner)
						}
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
			for _, fault := range []string{"listed but unreadable", "listed value fetch missing", "read error", "leaderless guard"} {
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
					cleanupInfoBefore, cleanupGetBefore := -1, -1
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
								case "leaderless guard":
									fixture.answers[claimStreamInfo] = []string{`{"type":"io.nats.jetstream.api.v1.stream_info_response","config":{"name":"` + stream + `","num_replicas":3},"state":{"messages":0},"cluster":{}}`}
									cleanupInfoBefore = fixture.askedFor(claimStreamInfo)
									cleanupGetBefore = fixture.askedFor(claimMessageGet)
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
								cleanupInfo := fixture.answers[claimStreamInfo]
								delete(fixture.answers, claimStreamInfo)
								fixture.answers[claimMessageGet] = []string{claimNoMessage, claimNoMessage}
								wrapped.beforeRead = func() {
									fixture.answers[claimMessageGet] = cleanupAnswers
									fixture.answers[claimStreamInfo] = cleanupInfo
									if fault == "leaderless guard" {
										cleanupInfoBefore = fixture.askedFor(claimStreamInfo)
										cleanupGetBefore = fixture.askedFor(claimMessageGet)
									}
								}
								return nil
							}
							return original
						},
					}
					_, granted, err := reg.SetRoleWithPrevious(testwait.Context(t), req)
					if !errors.Is(err, original) || granted.HolderSessionID != "" || granted.GrantID != "" {
						t.Errorf("the refused attempt answered %+v, %v; want no grant and its original refusal %v", granted, err, original)
					}
					if fault == "leaderless guard" {
						infoReads := fixture.askedFor(claimStreamInfo) - cleanupInfoBefore
						valueReads := fixture.askedFor(claimMessageGet) - cleanupGetBefore
						if cleanupInfoBefore < 0 || cleanupGetBefore < 0 || infoReads != 4 || valueReads != 0 {
							t.Errorf("leaderless cleanup made %d leader-rule reads and %d value reads after fault activation, want exactly 4 and 0", infoReads, valueReads)
						}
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
			for _, read := range []struct {
				holder string
				exact  bool
			}{
				{},
				{holder: "ses_cleanup_claimant"},
				{holder: "ses_cleanup_other"},
				{holder: "ses_cleanup_claimant", exact: true},
				{holder: "ses_cleanup_other", exact: true},
			} {
				t.Run(fmt.Sprintf("holder=%s/exact_revision=%t", read.holder, read.exact), func(t *testing.T) {
					t.Parallel()
					holder := read.holder
					const role, claimant = "readable-cleanup", "ses_cleanup_claimant"
					conn, cleanup := connectNATS(t)
					t.Cleanup(cleanup)
					reg := openRegistry(t, conn)
					outside := openRegistry(t, conn)
					for _, session := range []string{claimant, "ses_cleanup_other"} {
						if _, err := reg.Upsert(Interest{SessionID: session, MachineID: "example-host"}, []string{"notifications.cleanup.unrelated"}); err != nil {
							t.Fatal(err)
						}
					}
					refusal := errors.Join(errors.New("the failed claim wrote nothing"), bus.ErrRefused)
					var winner RoleClaim
					var beforeCleanup uint64
					wrapped := &cleanupReadKeyValue{afterGetKeyValue: &afterGetKeyValue{KeyValue: reg.roleKV.Legacy(), leader: reg.roleKV}}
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
						_, revision, err := outside.RefreshAtLeader(testwait.Context(t), claimant)
						if err != nil {
							t.Errorf("read the interests before cleanup: %v", err)
						}
						beforeCleanup = revision
						if read.exact {
							wrapped.read = func(context.Context, string) (natsgo.KeyValueEntry, error) {
								return nil, natsgo.ErrKeyNotFound
							}
						}
					}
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
					row, interestRevision, readErr := outside.RefreshAtLeader(testwait.Context(t), claimant)
					if readErr != nil || row.SessionID != claimant || row.MachineID != "example-host" ||
						!slices.Contains(row.Topics, "notifications.cleanup.unrelated") ||
						slices.Contains(row.Topics, contracts.RoleTopicPrefix+role) != (holder == claimant) {
						t.Errorf("the refused claimant's row is %+v, %v; want its registration and unrelated topic, with the role topic only for a same-session winner", row, readErr)
					}
					if holder == claimant && (beforeCleanup == 0 || interestRevision != beforeCleanup) {
						t.Errorf("readable same-holder cleanup rewrote interests at revision %d, want unchanged revision %d", interestRevision, beforeCleanup)
					}
				})
			}
		})
	}
}

type cleanupDeadlineContext struct {
	context.Context
	deadline time.Time
}

func (ctx cleanupDeadlineContext) Deadline() (time.Time, bool) { return ctx.deadline, true }

type shownFakeClock struct {
	*clocktest.Fake
}

func (c shownFakeClock) WithTimeout(ctx context.Context, span time.Duration) (context.Context, context.CancelFunc) {
	return c.WithDeadline(ctx, c.Now().Add(span))
}

func (c shownFakeClock) WithDeadline(ctx context.Context, at time.Time) (context.Context, context.CancelFunc) {
	if parentEnd, bounded := ctx.Deadline(); bounded && parentEnd.Before(at) {
		at = parentEnd
	}
	bounded, cancel := c.Fake.WithDeadline(ctx, at)
	return cleanupDeadlineContext{Context: bounded, deadline: at}, cancel
}

func TestClaimRollbackReservesCompensationBeforeAnUnansweredOwnershipRead(t *testing.T) {
	t.Parallel()
	for _, caller := range []struct {
		name    string
		bounded bool
		exhaust bool
	}{
		{name: "unbounded"},
		{name: "finite deadline", bounded: true},
		{name: "exhausted reserve", exhaust: true},
	} {
		t.Run(caller.name, func(t *testing.T) {
			t.Parallel()
			const role, claimant = "cleanup-reserve", "ses_cleanup_reserve"
			reg, _, _, fake := clockedColdRegistry(t)
			reg.timers = shownFakeClock{Fake: fake}
			fake.Set(time.Now().UTC())
			start := fake.Now()
			ctx := context.Background()
			outerEnd := start.Add(claimCleanupWindow)
			if caller.bounded {
				outerEnd = start.Add(3 * claimCleanupWindow)
			}
			registerBeforeClaim(t, reg, claimant, "machine")
			wrapped := &cleanupReadKeyValue{afterGetKeyValue: &afterGetKeyValue{KeyValue: reg.roleKV.Legacy(), leader: reg.roleKV}}
			reg.roleKV = withTwin(wrapped, reg.roleKV)
			if caller.bounded {
				bounded, cancel := reg.timerClock().WithDeadline(ctx, outerEnd)
				defer cancel()
				ctx = bounded
			}
			entered := make(chan context.Context, 1)
			readEnded := make(chan struct{})
			sent := &beforeCleanupWrite{}
			refusal := errors.New("the claim stopped before its write")
			var beforeCleanup uint64
			done := make(chan error, 1)
			go func() {
				_, granted, err := reg.SetRoleWithPrevious(ctx, RoleClaimRequest{
					SessionID: claimant, MachineID: "machine", Role: role, ClientInstanceID: roleClaimInstance, Sent: sent,
					BeforeTry: func(context.Context, RoleClaim) error {
						claimed, revision, readErr := reg.RefreshAtLeader(testwait.Context(t), claimant)
						if readErr != nil || !slices.Contains(claimed.Topics, contracts.RoleTopicPrefix+role) {
							return fmt.Errorf("the claimant's row before cleanup is %+v, %v; want its own role topic", claimed, readErr)
						}
						beforeCleanup = revision
						if caller.exhaust {
							wrapped.beforeRead = func() { fake.Set(outerEnd.Add(-time.Nanosecond)) }
						}
						sent.before = func() {
							storeRoleClaim(t, wrapped.KeyValue, role, RoleClaim{
								HolderSessionID: claimant, ClaimedAt: start.UnixMilli(), RenewedAt: start.UnixMilli(),
								ClientInstanceID: roleClaimSecondInstance,
							})
							wrapped.read = func(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
								entered <- ctx
								<-ctx.Done()
								close(readEnded)
								return nil, ctx.Err()
							}
						}
						return refusal
					},
				})
				if granted.HolderSessionID != "" {
					done <- fmt.Errorf("the refused claim returned a grant: %+v", granted)
					return
				}
				done <- err
			}()
			var claimErr error
			select {
			case read := <-entered:
				removed, _, readErr := reg.RefreshAtLeader(testwait.Context(t), claimant)
				if readErr != nil || slices.Contains(removed.Topics, contracts.RoleTopicPrefix+role) {
					t.Fatalf("the ownership read started before topic removal: %+v, %v", removed, readErr)
				}
				readEnd, bounded := read.Deadline()
				if !bounded {
					t.Fatal("the post-removal ownership read reports no deadline")
				}
				fake.AwaitArmedAt(t, "the post-removal ownership read's own deadline", readEnd)
				if !readEnd.Before(outerEnd) {
					t.Errorf("the ownership read's bound is %s, want it strictly before the unchanged cleanup end %s", readEnd, outerEnd)
				}
				fake.Set(readEnd)
				testwait.Receive(t, "the actual post-removal ownership read to end", readEnded)
				claimErr = testwait.Receive(t, "the failed claim after its ownership read bound", done)
			case claimErr = <-done:
				if !caller.exhaust {
					t.Fatalf("cleanup ended before its post-removal ownership read: %v", claimErr)
				}
			}
			if !errors.Is(claimErr, refusal) {
				t.Errorf("the failed claim answered %v, want its original refusal %v", claimErr, refusal)
			}
			row, revision, err := reg.RefreshAtLeader(testwait.Context(t), claimant)
			if err != nil || !slices.Contains(row.Topics, contracts.RoleTopicPrefix+role) {
				t.Errorf("the healthy interest bucket after cleanup holds %+v, %v; want the possible holder's role topic", row, err)
			}
			if caller.exhaust && (beforeCleanup == 0 || revision != beforeCleanup) {
				t.Errorf("cleanup with no compensation reserve wrote the claimant's interests at revision %d, want its pre-cleanup revision %d untouched", revision, beforeCleanup)
			}
			if !fake.Now().Before(outerEnd) {
				t.Errorf("cleanup used its whole outer window before compensation: now %s, outer end %s", fake.Now(), outerEnd)
			}
		})
	}
}

func TestClaimRollbackRestoresTheLeadersRowDespiteAStaleDirectPreimage(t *testing.T) {
	t.Parallel()
	const role, claimant = "cleanup-stale-interest", "ses_cleanup_stale_interest"
	reg, _, start, _ := clockedColdRegistry(t)
	registerBeforeClaim(t, reg, claimant, "machine")
	wrapped := &cleanupReadKeyValue{afterGetKeyValue: &afterGetKeyValue{KeyValue: reg.roleKV.Legacy(), leader: reg.roleKV}}
	reg.roleKV = withTwin(wrapped, reg.roleKV)
	sent := &beforeCleanupWrite{}
	var preimage natsgo.KeyValueEntry
	refusal := errors.New("the claim stopped before writing")
	_, _, err := reg.SetRoleWithPrevious(context.Background(), RoleClaimRequest{
		SessionID: claimant, MachineID: "machine", Role: role, Sent: sent,
		BeforeTry: func(context.Context, RoleClaim) error {
			sent.before = func() {
				var err error
				preimage, err = reg.interests().Legacy().Get(claimant)
				if err != nil {
					t.Errorf("read the pre-removal interest row: %v", err)
					return
				}
				storeRoleClaim(t, wrapped.KeyValue, role, RoleClaim{
					HolderSessionID: claimant, ClaimedAt: start.UnixMilli(), RenewedAt: start.UnixMilli(),
					ClientInstanceID: roleClaimSecondInstance,
				})
				wrapped.readErr = errors.New("the ownership reread failed")
				base := reg.watcher.KV()
				reg.watcher = kvwatch.New("interest registry", withTwin(interestCopyBehindKV{
					KeyValue: base.Legacy(), key: claimant, older: preimage,
				}, base), interestCache{reg})
			}
			return refusal
		},
	})
	if !errors.Is(err, refusal) || preimage == nil {
		t.Fatalf("the claim did not reach its staged cleanup: preimage %v, error %v", preimage, err)
	}
	direct, err := reg.interests().Get(claimant)
	if err != nil || direct.Revision() != preimage.Revision() {
		t.Fatalf("the lagging direct copy answered %v, %v; want the pre-removal row at %d", direct, err, preimage.Revision())
	}
	row, revision, err := reg.RefreshAtLeader(testwait.Context(t), claimant)
	if err != nil || revision <= preimage.Revision() || !slices.Contains(row.Topics, contracts.RoleTopicPrefix+role) {
		t.Fatalf("the leader holds %+v at %d, %v; want a compensation after pre-removal revision %d with the role topic", row, revision, err, preimage.Revision())
	}
}

func TestClaimRollbackCompensationPreservesTheCurrentRegistration(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"moved", "stopped", "deleted", "malformed", "server copied"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			const role, claimant = "cleanup-current-registration", "ses_cleanup_current_registration"
			reg, _, start, fake := clockedColdRegistry(t)
			registerBeforeClaim(t, reg, claimant, "losing-machine")
			wrapped := &cleanupReadKeyValue{afterGetKeyValue: &afterGetKeyValue{KeyValue: reg.roleKV.Legacy(), leader: reg.roleKV}}
			reg.roleKV = withTwin(wrapped, reg.roleKV)
			bucket := reg.interests().Legacy()
			sent := &beforeCleanupWrite{}
			var expected Interest
			var replaced uint64
			refusal := errors.New("the claim stopped before its write")
			_, _, err := reg.SetRoleWithPrevious(context.Background(), RoleClaimRequest{
				SessionID: claimant, MachineID: "losing-machine", Role: role, Sent: sent,
				BeforeTry: func(context.Context, RoleClaim) error {
					sent.before = func() {
						storeRoleClaim(t, wrapped.KeyValue, role, RoleClaim{
							HolderSessionID: claimant, ClaimedAt: start.UnixMilli(), RenewedAt: start.UnixMilli(),
							ClientInstanceID: roleClaimSecondInstance,
						})
						wrapped.beforeRead = func() {
							expected = Interest{
								SessionID: claimant, MachineID: "current-machine", Dir: "/current",
								UpdatedAt: start.Add(-time.Hour).UnixMilli(), Topics: []string{"notifications.cleanup.unrelated"},
								unknown: map[string]json.RawMessage{"future": json.RawMessage(`{"kept":true}`)},
							}
							if state == "stopped" {
								expected.Stopped, expected.MachineID = true, ""
							}
							value, encodeErr := encodeInterest(expected)
							if encodeErr != nil {
								t.Errorf("encode the current registration: %v", encodeErr)
								return
							}
							if state == "malformed" {
								value = []byte(`{"session_id":`)
							}
							switch state {
							case "deleted":
								if deleteErr := bucket.Delete(claimant); deleteErr != nil {
									t.Errorf("delete the registration before compensation: %v", deleteErr)
								}
								replaced = testnats.LastSequence(t, reg.interests().Conn(), bus.InterestBucket, claimant)
							case "server copied":
								if _, putErr := bucket.Put("ses_copy_source", value); putErr != nil {
									t.Errorf("store the server-copy source: %v", putErr)
									return
								}
								replaced = testnats.ServerCopiesKey(t, reg.interests().Conn(), bus.InterestBucket, claimant, bus.InterestBucket, "ses_copy_source")
							default:
								var putErr error
								replaced, putErr = bucket.Put(claimant, value)
								if putErr != nil {
									t.Errorf("store the current registration: %v", putErr)
								}
							}
							fake.Advance(time.Millisecond)
							wrapped.readErr = errors.New("the post-removal ownership read failed")
						}
					}
					return refusal
				},
			})
			if !errors.Is(err, refusal) || replaced == 0 {
				t.Fatalf("the refused claim did not reach compensation: replacement %d, error %v", replaced, err)
			}
			row, revision, readErr := reg.FromLeader(testwait.Context(t), claimant)
			if state == "deleted" || state == "malformed" || state == "server copied" {
				wantErr := ErrMalformedInterest
				if state == "deleted" {
					wantErr = natsgo.ErrKeyNotFound
				}
				if !errors.Is(readErr, wantErr) || revision != replaced {
					t.Fatalf("compensation rewrote an unproved registration: %+v at %d, %v; want %v at unchanged revision %d", row, revision, readErr, wantErr, replaced)
				}
				return
			}
			expected.Topics = []string{"notifications.cleanup.unrelated", contracts.RoleTopicPrefix + role}
			if readErr != nil || revision <= replaced || !reflect.DeepEqual(row, expected) {
				t.Errorf("compensation stored %+v at %d, %v; want only the role topic added to %+v at a revision after %d", row, revision, readErr, expected, replaced)
			}
		})
	}
}

func TestClaimCleanupRejectsAServerCopiedClaimAtTheGuardedSequence(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"server copied", "mismatched sequence"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			for _, entry := range []string{"refused write", "rollback before write"} {
				t.Run(entry, func(t *testing.T) {
					t.Parallel()
					const role, source, claimant = "cleanup-copied-claim", "cleanup-copy-source", "ses_cleanup_copied_claim"
					reg, raw, start, _ := clockedColdRegistry(t)
					registerBeforeClaim(t, reg, claimant, "machine")
					holder := claimant
					if entry == "rollback before write" {
						holder = "ses_cleanup_copy_other"
					}
					value := RoleClaim{
						HolderSessionID: holder, ClaimedAt: start.UnixMilli(), RenewedAt: start.UnixMilli(),
						ClientInstanceID: roleClaimInstance,
					}
					storeRoleClaim(t, raw, source, value)
					wrapped := &cleanupReadKeyValue{afterGetKeyValue: &afterGetKeyValue{KeyValue: raw, leader: reg.roleKV}}
					reg.roleKV = withTwin(wrapped, reg.roleKV)
					refusal := errors.Join(errors.New("the claim was refused without writing"), bus.ErrRefused)
					wrapped.update = func(string, []byte, uint64) (uint64, error) {
						return 0, refusal
					}
					var guarded, beforeCleanup uint64
					req := RoleClaimRequest{
						SessionID: claimant, MachineID: "machine", Role: role, ClientInstanceID: roleClaimInstance,
						BeforeTry: func(context.Context, RoleClaim) error {
							_, revision, err := reg.RefreshAtLeader(testwait.Context(t), claimant)
							if err != nil {
								return err
							}
							beforeCleanup = revision
							wrapped.read = func(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
								absent, err := wrapped.leader.NewestFromLeader(ctx, key)
								if !errors.Is(err, natsgo.ErrKeyNotFound) {
									t.Errorf("the cleanup's first leader read was not absence: %v, %v", absent, err)
								}
								if fault == "server copied" {
									wrapped.read = nil
									guarded = testnats.ServerCopiesKey(t, reg.roles().Conn(), bus.RoleClaimBucket, role, bus.RoleClaimBucket, source)
								} else {
									storeRoleClaim(t, raw, role, value)
									guarded = testnats.LastSequence(t, reg.roles().Conn(), bus.RoleClaimBucket, role)
									wrapped.read = func(context.Context, string) (natsgo.KeyValueEntry, error) {
										return nil, natsgo.ErrKeyNotFound
									}
									wrapped.readRevision = func(ctx context.Context, key string, revision uint64) (natsgo.KeyValueEntry, error) {
										return wrapped.leader.NewestFromLeader(ctx, source)
									}
								}
								return absent, err
							}
							if entry == "rollback before write" {
								return refusal
							}
							return nil
						},
					}
					_, granted, err := reg.SetRoleWithPrevious(context.Background(), req)
					if guarded == 0 || !errors.Is(err, refusal) || granted.HolderSessionID != "" || granted.Revision != 0 {
						t.Errorf("%s ownership at %d answered %+v, %v; want no grant and the original refusal %v", fault, guarded, granted, err, refusal)
					}
					standing, readErr := wrapped.leader.ReadFromLeader(testwait.Context(t), role)
					wantKind := bus.LeaderServerWritten
					if fault == "mismatched sequence" {
						wantKind = bus.LeaderPut
					}
					if readErr != nil || standing.Kind != wantKind || standing.Revision != guarded {
						t.Fatalf("the guarded record changed: %+v, %v; want kind %d at revision %d", standing, readErr, wantKind, guarded)
					}
					row, revision, readErr := reg.RefreshAtLeader(testwait.Context(t), claimant)
					if readErr != nil || !slices.Contains(row.Topics, contracts.RoleTopicPrefix+role) {
						t.Errorf("unknown ownership removed the possible holder's topic: %+v, %v", row, readErr)
					}
					if beforeCleanup == 0 || revision != beforeCleanup {
						t.Errorf("unknown ownership rewrote interests at revision %d, want unchanged pre-cleanup revision %d", revision, beforeCleanup)
					}
				})
			}
		})
	}
}

type cleanupWindowKeyValue struct {
	natsgo.KeyValue
	now func() time.Time
}

func (kv cleanupWindowKeyValue) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return cleanupWindowJS{KeyValue: inner, now: kv.now}
}

type cleanupWindowJS struct {
	jetstream.KeyValue
	now func() time.Time
}

func (j cleanupWindowJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	deadline, bounded := ctx.Deadline()
	if !bounded {
		return 0, errors.New("the cleanup interest write carried no deadline")
	}
	if !j.now().Before(deadline) {
		return 0, context.DeadlineExceeded
	}
	return j.KeyValue.Update(ctx, key, value, revision)
}

func TestClaimRollbackKeepsThePossibleHoldersTopicWithAShortPositiveReserve(t *testing.T) {
	t.Parallel()
	for _, window := range []struct {
		name   string
		left   time.Duration
		remove bool
	}{
		{"control usable reserve", time.Second, true},
		{"short positive reserve", 240 * time.Millisecond, true},
		{"below two margins", 2*bus.NoStreamMargin - time.Millisecond, false},
		{"at two margins", 2 * bus.NoStreamMargin, false},
	} {
		t.Run(window.name, func(t *testing.T) {
			t.Parallel()
			const role, claimant = "short-cleanup-reserve", "ses_short_cleanup_reserve"
			reg, _, _, fake := clockedColdRegistry(t)
			reg.timers = shownFakeClock{Fake: fake}
			fake.Set(time.Now().UTC().Add(time.Hour))
			registerBeforeClaim(t, reg, claimant, "test-machine")
			if _, err := reg.UpsertWithin(t.Context(), Interest{SessionID: claimant, MachineID: "test-machine"}, []string{contracts.RoleTopicPrefix + role, "notifications.cleanup.unrelated"}, nil); err != nil {
				t.Fatal(err)
			}
			_, beforeRemoval, err := reg.RefreshAtLeader(testwait.Context(t), claimant)
			if err != nil {
				t.Fatal(err)
			}
			base := reg.watcher.KV()
			reg.watcher = kvwatch.New("interest registry", withTwin(cleanupWindowKeyValue{
				KeyValue: base.Legacy(), now: fake.Now,
			}, base), interestCache{reg})
			wrapped := &cleanupReadKeyValue{afterGetKeyValue: &afterGetKeyValue{KeyValue: reg.roleKV.Legacy(), leader: reg.roleKV}}
			reg.roleKV = withTwin(wrapped, reg.roleKV)
			removed := false
			sent := &beforeCleanupWrite{}
			sent.before = func() {
				removed = true
				storeRoleClaim(t, wrapped.KeyValue, role, RoleClaim{
					HolderSessionID: claimant, ClientInstanceID: roleClaimSecondInstance,
					ClaimedAt: reg.now().UnixMilli(), RenewedAt: reg.now().UnixMilli(),
				})
				wrapped.read = func(ctx context.Context, _ string) (natsgo.KeyValueEntry, error) {
					row, _, err := reg.RefreshAtLeader(testwait.Context(t), claimant)
					if err != nil || slices.Contains(row.Topics, contracts.RoleTopicPrefix+role) {
						t.Errorf("the staged ownership read did not follow actual removal: %+v, %v", row, err)
					}
					readEnd, bounded := ctx.Deadline()
					if !bounded {
						return nil, errors.New("the post-removal ownership read carried no deadline")
					}
					fake.Set(readEnd)
					return nil, ctx.Err()
				}
			}
			end := fake.Now().Add(window.left)
			ctx, cancel := reg.timerClock().WithDeadline(t.Context(), end)
			defer cancel()
			err = reg.rollBackUnlessHeld(ctx, end, RoleClaimRequest{SessionID: claimant, MachineID: "test-machine", Role: role, Sent: sent}, contracts.RoleTopicPrefix+role, RoleClaim{}, nil)
			wrapped.read = nil
			standing, readErr := wrapped.leader.ReadFromLeader(testwait.Context(t), role)
			if removed != window.remove {
				t.Fatalf("destructive removal sent %t with %s remaining, want %t (rollback %v)", removed, window.left, window.remove, err)
			}
			if window.remove && (readErr != nil || standing.Kind != bus.LeaderPut) {
				t.Fatalf("the distinct winning claim is not stored: %+v, %v", standing, readErr)
			}
			row, revision, readErr := reg.RefreshAtLeader(testwait.Context(t), claimant)
			if readErr != nil || !slices.Contains(row.Topics, "notifications.cleanup.unrelated") || !slices.Contains(row.Topics, contracts.RoleTopicPrefix+role) {
				t.Errorf("rollback lost the possible holder's topic: %+v, %v (rollback %v)", row, readErr, err)
			}
			if !window.remove && revision != beforeRemoval {
				t.Errorf("cleanup without two send margins changed interest revision %d, want %d untouched", revision, beforeRemoval)
			}
		})
	}
}
