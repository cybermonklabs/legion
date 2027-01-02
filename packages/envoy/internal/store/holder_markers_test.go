package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

type heldMove struct {
	previous, next string
}

type fakeHolderMarkers struct {
	mu          sync.Mutex
	seq         uint64
	last        map[string]bus.HolderFence
	moves       []bus.HolderMove
	readErr     error
	writeErr    error
	beforeWrite func(move bus.HolderMove, after uint64)
}

func newFakeHolderMarkers() *fakeHolderMarkers {
	return &fakeHolderMarkers{last: map[string]bus.HolderFence{}}
}

func (m *fakeHolderMarkers) ReadHolderFence(_ context.Context, role string) (bus.HolderFence, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.readErr != nil {
		return bus.HolderFence{}, m.readErr
	}
	fence := m.last[role]
	fence.Subject = bus.HolderFenceSubject(role)
	return fence, nil
}

func (m *fakeHolderMarkers) WriteHolderMarker(_ context.Context, move bus.HolderMove, after uint64) (uint64, error) {
	m.mu.Lock()
	before := m.beforeWrite
	m.mu.Unlock()
	if before != nil {
		before(move, after)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.writeErr != nil {
		return 0, m.writeErr
	}
	if standing := m.last[move.Role].Sequence; standing != after {
		return 0, fmt.Errorf("marker of role %s stands at sequence %d, not %d: %w", move.Role, standing, after, bus.ErrHolderMoved)
	}
	return m.storeLocked(move), nil
}

func (m *fakeHolderMarkers) store(move bus.HolderMove) uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.storeLocked(move)
}

func (m *fakeHolderMarkers) storeLocked(move bus.HolderMove) uint64 {
	m.seq++
	m.last[move.Role] = bus.HolderFence{Subject: bus.HolderFenceSubject(move.Role), Sequence: m.seq, Next: move.Next, GiveUpAt: move.GiveUpAt}
	m.moves = append(m.moves, move)
	return m.seq
}

func (m *fakeHolderMarkers) held(role string) []heldMove {
	m.mu.Lock()
	defer m.mu.Unlock()
	var held []heldMove
	for _, move := range m.moves {
		if move.Role == role {
			held = append(held, heldMove{previous: move.Previous, next: move.Next})
		}
	}
	return held
}

func (m *fakeHolderMarkers) fence(t *testing.T, role string) bus.HolderFence {
	t.Helper()
	fence, err := m.ReadHolderFence(context.Background(), role)
	if err != nil {
		t.Fatalf("read role %s's fence: %v", role, err)
	}
	return fence
}

func markedRegistry(t *testing.T, role, holder string) (*Registry, *fakeHolderMarkers) {
	t.Helper()
	reg, _, _, _ := clockedColdRegistry(t)
	markers := newFakeHolderMarkers()
	reg.markers = markers
	claimRoleAs(t, reg, holder, "example-host", role, roleClaimInstance)
	assertRoleHolder(t, reg, role, holder)
	return reg, markers
}

func requireHeldMoves(t *testing.T, markers *fakeHolderMarkers, role string, want ...heldMove) {
	t.Helper()
	if got := markers.held(role); !reflect.DeepEqual(got, want) {
		t.Fatalf("role %s's holder markers are %+v, want %+v", role, got, want)
	}
}

func TestEachWriteThatMovesARoleStoresItsHolderMarkerFirst(t *testing.T) {
	t.Parallel()
	const (
		role       = "legion-controller"
		holder     = "ses_marked_holder"
		other      = "ses_marked_other"
		liveWindow = time.Minute
	)
	claimed := heldMove{next: holder}
	released := heldMove{previous: holder}
	for name, tc := range map[string]struct {
		write func(t *testing.T, reg *Registry, advance func(time.Duration))
		want  []heldMove
	}{
		"a claim by another session": {
			write: func(t *testing.T, reg *Registry, _ func(time.Duration)) {
				passHolderEpoch(t, reg, role)
				claimRoleAs(t, reg, other, "example-host", role, roleClaimSecondInstance)
				assertRoleHolder(t, reg, role, other)
			},
			want: []heldMove{claimed, {previous: holder, next: other}},
		},
		"a release": {
			write: func(t *testing.T, reg *Registry, _ func(time.Duration)) {
				if _, err := reg.Remove(context.Background(), holder, []string{contracts.RoleTopicPrefix + role}, releasedByItsProcess, nil); err != nil {
					t.Fatalf("release %s's claim of %s: %v", holder, role, err)
				}
				assertRoleHolder(t, reg, role, "")
			},
			want: []heldMove{claimed, released},
		},
		"a reap": {
			write: func(t *testing.T, reg *Registry, advance func(time.Duration)) {
				advance(2 * liveWindow)
				sweep, err := reg.ReapRoleClaims(context.Background(), func(string) bool { return false }, 0, liveWindow)
				if err != nil || sweep != (RoleClaimSweep{Reaped: 1}) {
					t.Fatalf("reap %s's lapsed claim of %s = %+v, %v; want it reaped", holder, role, sweep, err)
				}
				assertRoleHolder(t, reg, role, "")
			},
			want: []heldMove{claimed, released},
		},
		"a release of an unrenewed claim and its restore": {
			write: func(t *testing.T, reg *Registry, _ func(time.Duration)) {
				claim := storedRoleClaim(t, reg, role)
				if freed, err := reg.ReleaseUnrenewedRoleClaims(context.Background(), map[string]RoleClaim{role: claim}); err != nil || len(freed) != 1 {
					t.Fatalf("release %s's unrenewed claim of %s = %v, %v; want it released", holder, role, freed, err)
				}
				if restored, err := reg.RestoreRoleClaim(context.Background(), role, claim); err != nil || restored.HolderSessionID != holder {
					t.Fatalf("restore %s's claim of %s = %+v, %v; want it restored", holder, role, restored, err)
				}
				assertRoleHolder(t, reg, role, holder)
			},
			want: []heldMove{claimed, released, claimed},
		},
		"a renewal": {
			write: func(t *testing.T, reg *Registry, advance func(time.Duration)) {
				advance(liveWindow / 2)
				if _, err := renewRoleClaims(t, reg, holder, roleClaimInstance); err != nil {
					t.Fatalf("renew %s's claim of %s: %v", holder, role, err)
				}
				assertRoleHolder(t, reg, role, holder)
			},
			want: []heldMove{claimed},
		},
		"a claim by the session that holds the role": {
			write: func(t *testing.T, reg *Registry, _ func(time.Duration)) {
				passHolderEpoch(t, reg, role)
				claimRoleAs(t, reg, holder, "example-host", role, roleClaimSecondInstance)
				assertRoleHolder(t, reg, role, holder)
			},
			want: []heldMove{claimed},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reg, _, _, fake := clockedColdRegistry(t)
			markers := newFakeHolderMarkers()
			reg.markers = markers
			var standing []string
			markers.beforeWrite = func(move bus.HolderMove, _ uint64) {
				claim, err := reg.RoleClaimFromLeader(context.Background(), move.Role)
				if err != nil {
					t.Errorf("read role %s's claim at its marker write: %v", move.Role, err)
				}
				standing = append(standing, claim.HolderSessionID)
			}
			claimRoleAs(t, reg, holder, "example-host", role, roleClaimInstance)

			tc.write(t, reg, fake.Advance)

			requireHeldMoves(t, markers, role, tc.want...)
			for i, move := range tc.want {
				if standing[i] != move.previous {
					t.Errorf("marker %d (%+v) was written while the claim named %q, want %q: a marker is written before the claim changes", i+1, move, standing[i], move.previous)
				}
			}
			if last := tc.want[len(tc.want)-1]; markers.fence(t, role).Next != last.next {
				t.Errorf("role %s's last marker names %q, want %q", role, markers.fence(t, role).Next, last.next)
			}
		})
	}
}

func TestAClaimWhoseMarkerMeetsANewerOneReadsTheRoleAgainBeforeItWrites(t *testing.T) {
	t.Parallel()
	const (
		role     = "legion-controller"
		seed     = "ses_marker_race_seed"
		racing   = "ses_marker_race_racing"
		claimant = "ses_marker_race_claimant"
	)
	reg, markers := markedRegistry(t, role, seed)
	passHolderEpoch(t, reg, role)
	var raced bool
	markers.beforeWrite = func(move bus.HolderMove, _ uint64) {
		if raced || move.Next != claimant {
			return
		}
		raced = true
		markers.store(bus.HolderMove{Role: role, Previous: seed, Next: racing})
	}

	registerBeforeClaim(t, reg, claimant, "example-host")
	if _, _, err := reg.SetRoleWithPrevious(context.Background(), RoleClaimRequest{SessionID: claimant, MachineID: "example-host", ClientInstanceID: roleClaimSecondInstance, Role: role}); err != nil {
		t.Fatalf("claim %s for %s past a newer marker: %v", role, claimant, err)
	}

	if !raced {
		t.Fatal("the claim stored no marker, so no newer marker met it")
	}
	assertRoleHolder(t, reg, role, claimant)
	requireHeldMoves(t, markers, role, heldMove{next: seed}, heldMove{previous: seed, next: racing}, heldMove{previous: seed, next: claimant})
	if fence := markers.fence(t, role); fence.Next != claimant {
		t.Fatalf("role %s's last marker names %q while %s holds it: the claim was written on the read the newer marker had made stale", role, fence.Next, claimant)
	}
}

func TestAClaimThatLosesItsCompareAndSwapSettlesItsMarkerOnTheClaimThatStands(t *testing.T) {
	t.Parallel()
	const (
		role     = "legion-controller"
		seed     = "ses_settle_seed"
		winner   = "ses_settle_winner"
		claimant = "ses_settle_claimant"
	)
	reg, markers := markedRegistry(t, role, seed)
	read := storedRoleClaim(t, reg, role)
	passHolderEpoch(t, reg, role)
	markers.store(bus.HolderMove{Role: role, Previous: seed, Next: winner})
	winning, err := encodeRoleClaim(RoleClaim{HolderSessionID: winner, ClaimedAt: reg.now().UnixMilli(), RenewedAt: reg.now().UnixMilli(), ClientInstanceID: roleClaimInstance})
	if err != nil {
		t.Fatalf("encode %s's claim: %v", winner, err)
	}
	race := &racingUpdateKeyValue{KeyValue: reg.roleKV.Legacy()}
	race.beforeFirstUpdate = func() {
		if _, err := race.KeyValue.Update(role, winning, read.Revision); err != nil {
			t.Errorf("land %s's claim in flight: %v", winner, err)
		}
	}
	reg.roleKV = withTwin(race, reg.roleKV)

	registerBeforeClaim(t, reg, claimant, "example-host")
	required := read.Revision
	_, _, err = reg.SetRoleWithPrevious(context.Background(), RoleClaimRequest{SessionID: claimant, MachineID: "example-host", ClientInstanceID: roleClaimSecondInstance, Role: role, IfClaimRevision: &required})

	var mismatch *ErrRoleClaimRevisionMismatch
	if !errors.As(err, &mismatch) || race.updates == 0 {
		t.Fatalf("a conditional claim beaten by a claim in flight = %v after %d updates, want *ErrRoleClaimRevisionMismatch after its own update", err, race.updates)
	}
	assertRoleHolder(t, reg, role, winner)
	requireHeldMoves(t, markers, role, heldMove{next: seed}, heldMove{previous: seed, next: winner}, heldMove{previous: seed, next: claimant}, heldMove{previous: claimant, next: winner})
	if fence := markers.fence(t, role); fence.Next != winner {
		t.Fatalf("role %s's last marker names %q while %s holds it, want the settling marker that names %s", role, fence.Next, winner, winner)
	}
}

func TestAWriteWhoseMarkerDoesNotStoreLeavesTheRoleToItsHolder(t *testing.T) {
	t.Parallel()
	const (
		role     = "legion-controller"
		holder   = "ses_unmarked_holder"
		claimant = "ses_unmarked_claimant"
	)
	refused := errors.New("the stream refused the marker")
	for name, fail := range map[string]func(*fakeHolderMarkers){
		"the marker write fails": func(m *fakeHolderMarkers) { m.writeErr = refused },
		"the fence read fails":   func(m *fakeHolderMarkers) { m.readErr = refused },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reg, markers := markedRegistry(t, role, holder)
			standing := storedRoleClaim(t, reg, role)
			passHolderEpoch(t, reg, role)
			markers.mu.Lock()
			fail(markers)
			markers.mu.Unlock()

			registerBeforeClaim(t, reg, claimant, "example-host")
			_, _, err := reg.SetRoleWithPrevious(context.Background(), RoleClaimRequest{SessionID: claimant, MachineID: "example-host", ClientInstanceID: roleClaimSecondInstance, Role: role})
			if !errors.Is(err, ErrHolderMarkerUnwritten) || !errors.Is(err, refused) {
				t.Fatalf("a claim whose marker did not store = %v, want ErrHolderMarkerUnwritten wrapping the cause", err)
			}
			if stood := storedRoleClaim(t, reg, role); stood.Revision != standing.Revision || stood.HolderSessionID != holder {
				t.Fatalf("role %s's claim is %+v after the refused claim, want %+v untouched", role, stood, standing)
			}
			if holdsTopic(t, reg, claimant, role) {
				t.Fatalf("the refused claimant %s kept role %s's topic", claimant, role)
			}
			if _, err := reg.Remove(context.Background(), holder, []string{contracts.RoleTopicPrefix + role}, releasedByItsProcess, nil); !errors.Is(err, ErrHolderMarkerUnwritten) {
				t.Fatalf("a release whose marker did not store = %v, want ErrHolderMarkerUnwritten", err)
			}
			assertRoleHolder(t, reg, role, holder)
			requireHeldMoves(t, markers, role, heldMove{next: holder})
		})
	}
}
