package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/rolelease"
)

var errMovedElsewhere = fmt.Errorf("%w: %w", ErrServedElsewhere, ErrRoleMoved)

type movingRoles struct {
	t      *testing.T
	bucket natsgo.KeyValue
	mu     sync.Mutex
	note   rolelease.GroupNote
	during func()
	goesOn bool
}

func guardByMoves(t *testing.T, reg *Registry) *movingRoles {
	t.Helper()
	m := &movingRoles{t: t, bucket: reg.roleKV.Legacy(), note: rolelease.GroupNote{Side: rolelease.SideListener, Number: 10}}
	reg.GuardRoles(func(string) error {
		if m.noteNow().Side != rolelease.SideListener {
			return errMovedElsewhere
		}
		return nil
	}, nil, m)
	return m
}

func (m *movingRoles) noteNow() rolelease.GroupNote {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.note
}

func (m *movingRoles) move(to rolelease.Side) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cutoff := m.note.Number + 1
	if _, err := m.bucket.Put(contracts.CutoffKey(contracts.CutoffRest), contracts.CutoffValue(cutoff)); err != nil {
		m.t.Errorf("write the cutoff: %v", err)
	}
	m.note = rolelease.GroupNote{Side: to, Number: cutoff + 1}
}

func (m *movingRoles) MayGoOn(ctx context.Context, act rolelease.Act, role string, cutoff RoleCutoffOf) (RoleSight, error) {
	note := m.noteNow()
	note.AtLeader = true
	number, err := cutoff(ctx, contracts.CutoffRest)
	if err != nil {
		return RoleSight{}, err
	}
	sight := RoleSight{rolelease.GroupSight{Note: note, Cutoff: rolelease.Cutoff{Known: true, Number: number}}, []contracts.CutoffGroup{contracts.CutoffRest}}
	switch goOn := rolelease.MayGoOn(act, rolelease.SideListener, sight.GroupSight); goOn {
	case rolelease.GoOnNow:
		if m.goesOn = true; act == rolelease.ActRenewal {
			m.moveDuring()
		}
		return sight, nil
	case rolelease.GoOnElsewhere, rolelease.GoOnWait:
		return sight, errMovedElsewhere
	default:
		return sight, fmt.Errorf("the rule says %d of role %s", goOn, role)
	}
}

func (m *movingRoles) moveDuring() {
	if during := m.during; during != nil && m.goesOn {
		m.during = nil
		during()
	}
}

// Cutoff lets the group of an act move once the act has written and before its last look. A renewal reads its cutoffs
// together with its records, so its group moves before its write.
func (m *movingRoles) Cutoff(ctx context.Context, group contracts.CutoffGroup) (uint64, error) {
	m.moveDuring()
	entry, err := m.bucket.Get(contracts.CutoffKey(group))
	if errors.Is(err, natsgo.ErrKeyNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return contracts.ReadCutoff(entry.Value()).Number, nil
}

func (m *movingRoles) Notes(context.Context) RoleNotes {
	note := m.noteNow()
	note.AtLeader = true
	return func(string) (rolelease.GroupNote, error) { return note, nil }
}

func (m *movingRoles) Unsure(role string, cause error) error {
	return fmt.Errorf("nobody can say whether the act on role %s counts: %w", role, cause)
}

func TestAnActDuringWhichItsRoleMovesDoesNotCount(t *testing.T) {
	t.Parallel()
	const role, holder, other, machine = "legion-controller", "ses_moving_holder", "ses_moving_other", "example-host"
	topic := contracts.RoleTopicPrefix + role
	for _, row := range []struct {
		name string
		act  func(ctx context.Context, reg *Registry, held RoleClaim) error
		free bool
	}{
		{"a claim", func(ctx context.Context, reg *Registry, _ RoleClaim) error {
			_, claim, err := reg.SetRoleWithPrevious(ctx, RoleClaimRequest{SessionID: other, MachineID: machine, ClientInstanceID: roleClaimInstance, Role: role})
			if claim.GrantID == "" {
				t.Errorf("the claim beside %v has no grant id, so its caller cannot tell it from another one", err)
			}
			return err
		}, false},
		{"a release", func(ctx context.Context, reg *Registry, _ RoleClaim) error {
			_, err := reg.Remove(ctx, holder, []string{topic}, releasedByItsProcess, nil)
			return err
		}, false},
		{"a hand-back", func(ctx context.Context, reg *Registry, _ RoleClaim) error {
			_, err := reg.Remove(ctx, holder, []string{topic}, RoleReleaseAuthority{handsBack: true}, nil)
			return err
		}, false},
		{"a release of a claim that was read before", func(ctx context.Context, reg *Registry, held RoleClaim) error {
			released, err := reg.ReleaseUnrenewedRoleClaims(ctx, map[string]RoleClaim{role: held})
			if err == nil && !slices.Equal(released, []string{role}) {
				t.Errorf("released %q", released)
			}
			return err
		}, false},
		{"a claim given back", func(ctx context.Context, reg *Registry, held RoleClaim) error {
			standing, err := reg.RestoreRoleClaim(ctx, role, held)
			if err == nil && !standing.sameGrant(held) {
				t.Errorf("the claim %+v stands, want %+v", standing, held)
			}
			return err
		}, true},
	} {
		for _, moves := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, moves %t", row.name, moves), func(t *testing.T) {
				t.Parallel()
				reg := releasableRoleClaim(t, role, holder, roleClaimInstance)
				registerBeforeClaim(t, reg, other, machine)
				passHolderEpoch(t, reg, role)
				held := storedRoleClaim(t, reg, role)
				if row.free {
					if _, err := reg.ReleaseUnrenewedRoleClaims(t.Context(), map[string]RoleClaim{role: held}); err != nil {
						t.Fatal(err)
					}
				}
				m := guardByMoves(t, reg)
				if moves {
					m.during = func() { m.move(rolelease.SideService) }
				}
				if err := row.act(t.Context(), reg, held); errors.Is(err, ErrRoleMoved) != moves || !moves && err != nil {
					t.Errorf("answered %v, want ErrRoleMoved: %t", err, moves)
				}
			})
		}
	}
}

func TestAReleaseWhoseRoleMovesIsDoneWhereTheRoleIsServed(t *testing.T) {
	t.Parallel()
	const role, holder = "legion-controller", "ses_release_moves"
	reg := releasableRoleClaim(t, role, holder, roleClaimInstance)
	m := guardByMoves(t, reg)
	m.during = func() { m.move(rolelease.SideService) }
	there := 0
	release := RoleReleaseAuthority{ClientInstanceID: roleClaimInstance, Elsewhere: func(context.Context, string, uint64, bool) (ReleaseElsewhere, error) {
		return func(context.Context) (bool, error) {
			there++
			return false, nil
		}, nil
	}}
	if _, err := reg.Remove(t.Context(), holder, []string{contracts.RoleTopicPrefix + role}, release, nil); err != nil || there != 1 {
		t.Errorf("the release answered %v after %d releases at the other program, want one", err, there)
	}
}

func TestAReleaseBesideAMovingGroupFreesAClaimThatOnlyTheLeaderKnows(t *testing.T) {
	t.Parallel()
	const role, holder = "legion-controller", "ses_release_copy_behind"
	reg := releasableRoleClaim(t, role, holder, roleClaimInstance)
	guardByMoves(t, reg)
	read := reg.roleKV
	reg.roleKV = bus.NewKeyValue(roleCopyBehindKV{KeyValue: read.Legacy(), leader: read, role: role}, read.WatchHandle(), read.Streams())
	release := RoleReleaseAuthority{ClientInstanceID: roleClaimInstance}

	_, err := reg.Remove(t.Context(), holder, []string{contracts.RoleTopicPrefix + role}, release, nil)

	claim, readErr := reg.RoleClaimFromLeader(t.Context(), role)
	if err != nil || readErr != nil || claim.HolderSessionID != "" {
		t.Errorf("the release answered %v and the claim stands as %+v (%v), want it free", err, claim, readErr)
	}
}

type roleCopyBehindKV struct {
	natsgo.KeyValue
	leader bus.KeyValue
	role   string
}

func (kv roleCopyBehindKV) Get(key string) (natsgo.KeyValueEntry, error) {
	if key == kv.role {
		return nil, natsgo.ErrKeyNotFound
	}
	return kv.KeyValue.Get(key)
}

func (kv roleCopyBehindKV) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	return kv.leader.NewestFromLeader(ctx, key)
}

func TestARenewalDuringWhichItsRoleMovesDoesNotCount(t *testing.T) {
	t.Parallel()
	const first, second, holder = "legion-controller", "legion-planner", "ses_moving_renewal"
	both := []string{first, second}
	for _, copies := range []struct {
		name           string
		set            func(t *testing.T, reg *Registry)
		together, each int
	}{
		{"a copy that answers", func(*testing.T, *Registry) {}, 2, 0},
		{"no copy that answers", func(t *testing.T, reg *Registry) {
			serveNoDirectGets(t, reg)
			saysThatNoCopyAnswers(t, reg)
		}, 2, 6},
		{"a copy that falls behind", func(t *testing.T, reg *Registry) {
			serveNoDirectGets(t, reg)
			answerWithTheRecordsOfNow(t, reg, both)
		}, 7, 3},
	} {
		for _, row := range []struct {
			name string
			to   []rolelease.Side
			want []string
		}{
			{"nothing moves", nil, both},
			{"the group moves", []rolelease.Side{rolelease.SideService}, nil},
			{"the group moves there and back", []rolelease.Side{rolelease.SideService, rolelease.SideListener}, both},
		} {
			t.Run(copies.name+", "+row.name, func(t *testing.T) {
				t.Parallel()
				reg := releasableRoleClaim(t, first, holder, roleClaimInstance)
				claimRoleAs(t, reg, holder, "example-host", second, roleClaimInstance)
				copies.set(t, reg)
				m := guardByMoves(t, reg)
				m.during = func() {
					for _, side := range row.to {
						m.move(side)
					}
				}
				requests := roleReadRequests(t, reg)
				renewal, err := reg.RenewRoleClaims(t.Context(), holder, roleClaimInstance, registeredRow(t, reg, holder), 0, nil, HolderStatement{})
				if err != nil || !slices.Equal(renewal.Renewed, row.want) || len(renewal.Dropped)+len(renewal.Superseded) != 0 {
					t.Errorf("the renewal answered %+v, %v, want %q renewed", renewal, err, row.want)
				}
				if failure, failed := reg.RenewalFailedWithin(first, holder, time.Hour); failed {
					t.Errorf("the renewal is recorded as failed: %v", failure.Err)
				}
				if together, each := requests(); row.to == nil && (together != copies.together || each != copies.each) {
					t.Errorf("the renewal read the bucket in %d joint requests and %d single ones, want %d and %d", together, each, copies.together, copies.each)
				}
			})
		}
	}
}

func serveNoDirectGets(t *testing.T, reg *Registry) {
	t.Helper()
	js, err := reg.roleKV.Conn().JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.StreamInfo("KV_" + bus.RoleClaimBucket)
	if err != nil {
		t.Fatal(err)
	}
	info.Config.AllowDirect = false
	if _, err := js.UpdateStream(&info.Config); err != nil {
		t.Fatal(err)
	}
	raw, err := js.KeyValue(bus.RoleClaimBucket)
	if err != nil {
		t.Fatal(err)
	}
	if reg.roleKV, err = bus.WrapKeyValue(reg.roleKV.Conn(), raw); err != nil {
		t.Fatal(err)
	}
}

func saysThatNoCopyAnswers(t *testing.T, reg *Registry) {
	t.Helper()
	conn, err := natsgo.Connect(reg.roleKV.Conn().ConnectedUrl())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	if _, err := conn.Subscribe("$JS.API.DIRECT.GET.KV_"+bus.RoleClaimBucket, func(request *natsgo.Msg) {
		if err := request.RespondMsg(&natsgo.Msg{Header: natsgo.Header{"Status": {"503"}}}); err != nil {
			t.Errorf("say that no copy answers: %v", err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
}

func answerWithTheRecordsOfNow(t *testing.T, reg *Registry, roles []string) {
	t.Helper()
	conn, err := natsgo.Connect(reg.roleKV.Conn().ConnectedUrl())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	stream := "KV_" + bus.RoleClaimBucket
	info, err := js.StreamInfo(stream)
	if err != nil {
		t.Fatal(err)
	}
	upTo := strconv.FormatUint(info.State.LastSeq, 10)
	var held []*natsgo.RawStreamMsg
	for _, role := range roles {
		message, err := js.GetLastMsg(stream, "$KV."+bus.RoleClaimBucket+"."+role)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, message)
	}
	slices.SortFunc(held, func(a, b *natsgo.RawStreamMsg) int { return int(a.Sequence) - int(b.Sequence) })
	if _, err := conn.Subscribe("$JS.API.DIRECT.GET."+stream, func(request *natsgo.Msg) {
		last := "0"
		for _, message := range held {
			answer := natsgo.NewMsg(request.Reply)
			answer.Data = message.Data
			for name, value := range map[string]string{
				"Nats-Stream": stream, "Nats-Subject": message.Subject, "Nats-Sequence": strconv.FormatUint(message.Sequence, 10),
				"Nats-Time-Stamp": message.Time.Format(time.RFC3339Nano), "Nats-Last-Sequence": last,
			} {
				answer.Header[name] = []string{value}
			}
			last = answer.Header["Nats-Sequence"][0]
			_ = conn.PublishMsg(answer)
		}
		end := natsgo.NewMsg(request.Reply)
		end.Header = natsgo.Header{"Status": {"204"}, "Description": {"EOB"}, "Nats-Num-Pending": {"0"}, "Nats-Last-Sequence": {last}, "Nats-UpTo-Sequence": {upTo}}
		_ = conn.PublishMsg(end)
	}); err != nil {
		t.Fatal(err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
}

func roleReadRequests(t *testing.T, reg *Registry) func() (together, each int) {
	t.Helper()
	conn, err := natsgo.Connect(reg.roleKV.Conn().ConnectedUrl())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	stream := "KV_" + bus.RoleClaimBucket
	sub, err := conn.SubscribeSync("$JS.API.>")
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	return func() (together, each int) {
		t.Helper()
		if err := errors.Join(reg.roleKV.Conn().Flush(), conn.Flush()); err != nil {
			t.Fatal(err)
		}
		arrived, _, err := sub.Pending()
		if err != nil {
			t.Fatal(err)
		}
		for range arrived {
			request, err := sub.NextMsg(time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			switch {
			case request.Subject == "$JS.API.DIRECT.GET."+stream:
				together++
			case strings.HasPrefix(request.Subject, "$JS.API.DIRECT.GET."+stream+"."), request.Subject == "$JS.API.STREAM.MSG.GET."+stream:
				each++
			}
		}
		return together, each
	}
}
