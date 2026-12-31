package store

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type controllerClaimAuthority struct {
	mu        sync.Mutex
	begun     []listenerwire.ControllerClaimChange
	completed []bus.ControllerDeliveryCompleteRequest
}

func (a *controllerClaimAuthority) seen() ([]listenerwire.ControllerClaimChange, []bus.ControllerDeliveryCompleteRequest) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.begun), slices.Clone(a.completed)
}

func serveControllerClaimChanges(t *testing.T, reg *Registry, beginning func(listenerwire.ControllerClaimChange)) *controllerClaimAuthority {
	t.Helper()
	client := bustest.Client(t, testnats.URL(t), bustest.AnsweredOnTheWallClock(t)...)
	authority := &controllerClaimAuthority{}
	_, err := client.ServeControllerDelivery(t.Context(), func(_ context.Context, operation string, data []byte) bus.ControllerDeliveryAnswer {
		switch operation {
		case bus.ControllerDeliveryBeginClaimOperation:
			var change listenerwire.ControllerClaimChange
			if err := json.Unmarshal(data, &change); err != nil {
				return bus.ControllerDeliveryAnswer{Error: err.Error()}
			}
			if beginning != nil {
				beginning(change)
			}
			authority.mu.Lock()
			authority.begun = append(authority.begun, change)
			authority.mu.Unlock()
			return bus.ControllerDeliveryAnswer{Value: json.RawMessage(`[]`)}
		case bus.ControllerDeliveryCompleteOperation:
			var completed bus.ControllerDeliveryCompleteRequest
			if err := json.Unmarshal(data, &completed); err != nil {
				return bus.ControllerDeliveryAnswer{Error: err.Error()}
			}
			authority.mu.Lock()
			authority.completed = append(authority.completed, completed)
			authority.mu.Unlock()
			return bus.ControllerDeliveryAnswer{Value: json.RawMessage(`{}`)}
		default:
			return bus.ControllerDeliveryAnswer{Error: "unexpected controller delivery operation " + operation}
		}
	})
	if err != nil {
		t.Fatalf("serve the controller claim changes: %v", err)
	}
	if err := client.Connection().Flush(); err != nil {
		t.Fatalf("flush the controller claim service's subscription: %v", err)
	}
	reg.controllerDelivery = client
	return authority
}

func readRefusedClaim(t *testing.T, reg *Registry, holder string) map[string]RoleClaim {
	t.Helper()
	read, err := reg.RefusedRoleClaims(testwait.Context(t), holder, func(string) (bool, error) { return false, nil })
	if err != nil || len(read) != 1 {
		t.Fatalf("the refused claims of %s read %+v, %v; want its one claim", holder, read, err)
	}
	return read
}

var controllerRouteRows = map[string]struct {
	role   string
	routed bool
}{
	"a project's controller role":                                  {role: contracts.ControllerRoleToken("routed"), routed: true},
	"control: legion-controller, which is no project's controller": {role: "legion-controller"},
}

func TestAnUnrenewedControllerClaimIsReleasedThroughItsDeliveryReservation(t *testing.T) {
	t.Parallel()
	const holder = "ses_controller_released_as_read"
	for name, row := range controllerRouteRows {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reg := releasableRoleClaim(t, row.role, holder, roleClaimInstance)
			read := readRefusedClaim(t, reg, holder)
			authority := serveControllerClaimChanges(t, reg, nil)

			released, err := reg.ReleaseUnrenewedRoleClaims(testwait.Context(t), read)
			if err != nil || !slices.Equal(released, []string{row.role}) {
				t.Fatalf("the release of the claim as it was read answered %q, %v; want %s released", released, err, row.role)
			}
			assertRoleHolder(t, reg, row.role, "")

			begun, completed := authority.seen()
			if !row.routed {
				if len(begun) != 0 || len(completed) != 0 {
					t.Fatalf("the release of %s sent %+v and %+v to the controller delivery authority, want nothing", row.role, begun, completed)
				}
				return
			}
			if len(begun) != 1 || begun[0].ID == "" {
				t.Fatalf("the release of %s began %+v with the controller delivery authority, want one change with an id", row.role, begun)
			}
			change := begun[0]
			change.ID, change.Headers = "", nil
			if want := (listenerwire.ControllerClaimChange{Role: row.role, Key: row.role, OldHolder: holder, Revision: read[row.role].Revision, Delete: true}); !reflect.DeepEqual(change, want) {
				t.Fatalf("the release of %s began %+v, want %+v", row.role, change, want)
			}
			if want := []bus.ControllerDeliveryCompleteRequest{{Role: row.role, OperationID: begun[0].ID}}; !reflect.DeepEqual(completed, want) {
				t.Fatalf("the release of %s completed %+v, want %+v: the role observed vacant", row.role, completed, want)
			}
		})
	}
}

func TestAReleasedControllerClaimIsGivenBackThroughItsDeliveryReservation(t *testing.T) {
	t.Parallel()
	const holder = "ses_controller_given_back"
	for name, row := range controllerRouteRows {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			reg := releasableRoleClaim(t, row.role, holder, roleClaimInstance)
			read := readRefusedClaim(t, reg, holder)
			before := storedRoleClaim(t, reg, row.role)
			if released, err := reg.ReleaseUnrenewedRoleClaims(ctx, read); err != nil || len(released) != 1 {
				t.Fatalf("release %s's claim: %q, %v", holder, released, err)
			}
			_, freed, _, err := reg.readRoleRecordFromLeader(ctx, row.role)
			if err != nil || freed == 0 {
				t.Fatalf("read the released claim of %s from the leader: revision %d, %v", row.role, freed, err)
			}
			authority := serveControllerClaimChanges(t, reg, nil)

			restored, err := reg.RestoreRoleClaim(ctx, row.role, read[row.role])
			back := storedRoleClaim(t, reg, row.role)
			if err != nil || restored.Revision == 0 || restored.Revision != back.Revision || back.HolderSessionID != holder || back.GrantID != before.GrantID || back.HolderEpoch() != before.HolderEpoch() {
				t.Fatalf("the claim given back is %+v (answered at revision %d, %v), want %+v at a new revision", back, restored.Revision, err, before)
			}

			begun, completed := authority.seen()
			if !row.routed {
				if len(begun) != 0 || len(completed) != 0 {
					t.Fatalf("the claim of %s was given back with %+v and %+v sent to the controller delivery authority, want nothing", row.role, begun, completed)
				}
				return
			}
			if len(begun) != 1 || begun[0].ID == "" {
				t.Fatalf("the claim of %s was given back after beginning %+v with the controller delivery authority, want one change with an id: a write that makes %s the holder again", row.role, begun, holder)
			}
			given, err := DecodeRoleClaim(begun[0].Value)
			if err != nil || given.HolderSessionID != holder || given.GrantID != before.GrantID {
				t.Fatalf("the change began to give %s back carries the claim %+v, %v; want %s's grant %s", row.role, given, err, holder, before.GrantID)
			}
			change := begun[0]
			change.ID, change.Value = "", nil
			if want := (listenerwire.ControllerClaimChange{Role: row.role, Key: row.role, NewHolder: holder, Revision: freed}); !reflect.DeepEqual(change, want) {
				t.Fatalf("the change began to give %s back is %+v, want %+v", row.role, change, want)
			}
			if want := []bus.ControllerDeliveryCompleteRequest{{Role: row.role, OperationID: begun[0].ID, ObservedHolder: holder}}; !reflect.DeepEqual(completed, want) {
				t.Fatalf("the claim of %s was given back with %+v completed, want %+v", row.role, completed, want)
			}
		})
	}
}

func TestAControllerClaimWrittenSinceItsReleaseIsNotGivenBack(t *testing.T) {
	t.Parallel()
	const (
		holder = "ses_controller_released_for_good"
		other  = "ses_controller_claimed_meanwhile"
	)
	role := contracts.ControllerRoleToken("claimed-meanwhile")
	for name, releasedAgain := range map[string]bool{
		"another session holds the role":                false,
		"another session held the role and released it": true,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			reg := releasableRoleClaim(t, role, holder, roleClaimInstance)
			read := readRefusedClaim(t, reg, holder)
			if released, err := reg.ReleaseUnrenewedRoleClaims(ctx, read); err != nil || len(released) != 1 {
				t.Fatalf("release %s's claim: %q, %v", holder, released, err)
			}
			taken, err := encodeRoleClaim(RoleClaim{HolderSessionID: other, ClaimedAt: reg.now().UnixMilli()})
			if err != nil {
				t.Fatalf("encode %s's claim: %v", other, err)
			}
			raw := reg.roleKV.Legacy()
			authority := serveControllerClaimChanges(t, reg, func(listenerwire.ControllerClaimChange) {
				if _, err := raw.Put(role, taken); err != nil {
					t.Errorf("claim %s for %s while the claim given back waits on its reservations: %v", role, other, err)
					return
				}
				if releasedAgain {
					if err := raw.Delete(role); err != nil {
						t.Errorf("release %s's claim of %s again: %v", other, role, err)
					}
				}
			})

			restored, err := reg.RestoreRoleClaim(ctx, role, read[role])
			if err != nil || restored.Revision != 0 {
				t.Fatalf("the claim of %s was given back as %+v, %v over a claim written after the restore read the role; want the zero claim and no error", role, restored, err)
			}
			if begun, _ := authority.seen(); len(begun) != 1 {
				t.Fatalf("the restore of %s began %+v with the controller delivery authority, want one change", role, begun)
			}
			if releasedAgain {
				assertRoleHolder(t, reg, role, "")
				return
			}
			if stood := storedRoleClaim(t, reg, role); stood.HolderSessionID != other || stood.GrantID != "" {
				t.Fatalf("the claim of %s after the restore is %+v, want %s's claim untouched", role, stood, other)
			}
		})
	}
}

func TestAControllerClaimTakenSinceItWasReadIsLeftStandingByTheRelease(t *testing.T) {
	t.Parallel()
	const (
		holder = "ses_controller_judged"
		other  = "ses_controller_claimed_after_the_judgement"
	)
	role := contracts.ControllerRoleToken("taken-after-judgement")
	ctx := testwait.Context(t)
	reg := releasableRoleClaim(t, role, holder, roleClaimInstance)
	read := readRefusedClaim(t, reg, holder)
	taken, err := encodeRoleClaim(RoleClaim{HolderSessionID: other, ClaimedAt: reg.now().UnixMilli()})
	if err != nil {
		t.Fatalf("encode %s's claim: %v", other, err)
	}
	raw := reg.roleKV.Legacy()
	authority := serveControllerClaimChanges(t, reg, func(listenerwire.ControllerClaimChange) {
		if _, err := raw.Put(role, taken); err != nil {
			t.Errorf("claim %s for %s while the release waits on its reservations: %v", role, other, err)
		}
	})

	released, err := reg.ReleaseUnrenewedRoleClaims(ctx, read)
	if err != nil || len(released) != 0 {
		t.Fatalf("the release of %s's claim as it was read answered %q, %v over a claim of %s written since; want it left standing and no error", holder, released, err, other)
	}
	if begun, _ := authority.seen(); len(begun) != 1 {
		t.Fatalf("the release of %s began %+v with the controller delivery authority, want one change", role, begun)
	}
	if stood := storedRoleClaim(t, reg, role); stood.HolderSessionID != other || stood.GrantID != "" {
		t.Fatalf("the claim of %s after the release is %+v, want %s's claim untouched", role, stood, other)
	}
}
