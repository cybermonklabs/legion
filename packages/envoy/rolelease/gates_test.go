package rolelease_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/rolelease"
)

type accountGate struct {
	decode  func(key string, data []byte) (rolelease.AccountsMoved, error)
	gate    func(value []byte, found bool) error
	prepare func(r rolelease.PrepareRequest) (rolelease.Prepared, error)
}

func gatePrepareRequest(mover rolelease.Mover, moved, rebuilt rolelease.KeyRead) rolelease.PrepareRequest {
	key, _ := rolelease.LeaseKey(3, recRole)
	return rolelease.PrepareRequest{
		Generation: 3, RecoveryID: "lease-bucket:none:2", Role: recRole, ActivationID: recActivation, Mover: mover, At: recNow,
		AccountsMoved: moved, Rebuilt: rebuilt, Lease: rolelease.RoleRecord{Key: key, State: rolelease.RecordAbsent},
	}
}

func TestAccountMoveRecordGatesPrepare(t *testing.T) {
	moved := rolelease.AccountsMoved{MovedAt: recAt(-time.Hour)}
	value, err := rolelease.EncodeAccountsMoved(recAccountsMovedKey, moved)
	if err != nil {
		t.Fatal(err)
	}
	type bad struct{ name, value string }
	malformedValues := []bad{
		{"empty", ""},
		{"no-leases-account", string(recSet(t, value, "leases_account", recDelete))},
		{"no-succession-account", string(recSet(t, value, "succession_account", recDelete))},
		{"no-moved-at", string(recSet(t, value, "moved_at", recDelete))},
		{"extra-member", string(recSet(t, value, "generation", 3))},
		{"leases-account-RoleLease", string(recSet(t, value, "leases_account", "RoleLease"))},
		{"leases-account-roleleases", string(recSet(t, value, "leases_account", "roleleases"))},
		{"succession-account-other", string(recSet(t, value, "succession_account", "RoleLeases"))},
		{"moved-at-non-utc", string(recSet(t, value, "moved_at", "2026-12-24T18:33:01.762298000+01:00"))},
		{"moved-at-not-rfc3339", string(recSet(t, value, "moved_at", "1766597581"))},
		{"null-member", strings.Replace(string(value), `"RoleLeases"`, `null`, 1)},
		{"not-an-object", `["RoleLeases","RoleSuccession"]`},
	}
	real := accountGate{decode: rolelease.DecodeAccountsMoved, gate: rolelease.CheckAccountMoveGate, prepare: rolelease.DecidePrepare}
	gateRefuses := func(err error) error {
		var refusal *rolelease.GateRefusal
		if !errors.Is(err, rolelease.ErrGateClosed) || !errors.As(err, &refusal) || refusal.Gate != rolelease.KindAccountsMoved {
			return fmt.Errorf("the gate answers %v, want the account-move gate's refusal", err)
		}
		return nil
	}
	rebuiltKey := rolelease.RebuiltKey(3)
	rebuiltValue, err := rolelease.EncodeRebuiltRecord(rebuiltKey, rolelease.RebuiltRecord{CheckedAt: recAt(-time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	rebuilt := rolelease.KeyRead{Entry: rolelease.Entry{Key: rebuiltKey, Value: rebuiltValue, Revision: 9}, Found: true}
	prepareRefuses := func(g accountGate, moved rolelease.KeyRead) error {
		for _, mover := range []rolelease.Mover{rolelease.MoverOperator, rolelease.MoverFirstUse} {
			decided, err := g.prepare(gatePrepareRequest(mover, moved, rebuilt))
			if err := gateRefuses(err); err != nil {
				return fmt.Errorf("a prepare by the %s: %w", mover, err)
			}
			if decided.Batch != nil {
				return fmt.Errorf("a prepare by the %s that the gate refuses writes %+v", mover, decided.Batch)
			}
		}
		return nil
	}
	movedAt := func(value []byte) rolelease.KeyRead {
		return rolelease.KeyRead{Entry: rolelease.Entry{Key: recAccountsMovedKey, Value: value, Revision: 4}, Found: true}
	}
	accountNamed := strings.NewReplacer(`"RoleLease"`, `"RoleLeases"`, `"roleleases"`, `"RoleLeases"`, `"succession_account":"RoleLeases"`, `"succession_account":"RoleSuccession"`)

	rows := []recRow[accountGate]{
		{"round-trip", func(g accountGate) error {
			if got, err := g.decode(recAccountsMovedKey, value); err != nil || got != moved {
				return fmt.Errorf("accounts.moved decodes as %+v, %v; want %+v", got, err, moved)
			}
			if _, err := g.decode("accounts.moved.3", value); recDecodeError(err, rolelease.KindUnknownForm) != nil {
				return fmt.Errorf("a value under a key of no known form: %v", recDecodeError(err, rolelease.KindUnknownForm))
			}
			return nil
		}},
		{"malformed", func(g accountGate) error {
			for _, v := range malformedValues {
				if _, err := g.decode(recAccountsMovedKey, []byte(v.value)); recDecodeError(err, rolelease.KindAccountsMoved) != nil {
					return fmt.Errorf("%s: %v", v.name, recDecodeError(err, rolelease.KindAccountsMoved))
				}
			}
			return nil
		}},
		{"before-the-move", func(g accountGate) error {
			if err := gateRefuses(g.gate(nil, false)); err != nil {
				return err
			}
			return prepareRefuses(g, rolelease.KeyRead{})
		}},
		{"empty-value", func(g accountGate) error {
			if err := gateRefuses(g.gate([]byte{}, true)); err != nil {
				return err
			}
			return prepareRefuses(g, movedAt([]byte{}))
		}},
		{"wrong-account", func(g accountGate) error {
			for _, v := range malformedValues {
				if err := gateRefuses(g.gate([]byte(v.value), true)); err != nil {
					return fmt.Errorf("%s: %w", v.name, err)
				}
				if err := prepareRefuses(g, movedAt([]byte(v.value))); err != nil {
					return fmt.Errorf("%s: %w", v.name, err)
				}
			}
			return nil
		}},
		{"after-the-move", func(g accountGate) error {
			if err := g.gate(value, true); err != nil {
				return fmt.Errorf("a valid record: the gate answers %v, want it to pass on to the generation wait and the rebuild gate", err)
			}
			for _, mover := range []rolelease.Mover{rolelease.MoverOperator, rolelease.MoverFirstUse} {
				var refusal *rolelease.GateRefusal
				if _, err := g.prepare(gatePrepareRequest(mover, movedAt(value), rolelease.KeyRead{})); !errors.As(err, &refusal) || refusal.Gate != rolelease.KindRebuilt {
					return fmt.Errorf("a prepare by the %s after the move, with no dropped.rebuilt: %v; want the generation wait's refusal", mover, err)
				}
				decided, err := g.prepare(gatePrepareRequest(mover, movedAt(value), rebuilt))
				if err != nil || decided.Batch == nil || decided.Activating.Mover != mover {
					return fmt.Errorf("a prepare by the %s after the move and the rebuild: %+v, %v; want its Activating create", mover, decided, err)
				}
			}
			return nil
		}},
	}
	faults := []recFault[accountGate]{
		{"gate-reads-existence", "empty-value", accountGate{decode: real.decode,
			gate: func(_ []byte, found bool) error {
				if found {
					return nil
				}
				return rolelease.CheckAccountMoveGate(nil, false)
			},
			prepare: func(r rolelease.PrepareRequest) (rolelease.Prepared, error) {
				if r.AccountsMoved.Found {
					r.AccountsMoved.Entry.Value = value
				}
				return rolelease.DecidePrepare(r)
			}}},
		{"codec-accepts-another-account", "wrong-account", accountGate{decode: real.decode,
			gate: func(value []byte, found bool) error {
				return rolelease.CheckAccountMoveGate([]byte(accountNamed.Replace(string(value))), found)
			},
			prepare: func(r rolelease.PrepareRequest) (rolelease.Prepared, error) {
				r.AccountsMoved.Entry.Value = []byte(accountNamed.Replace(string(r.AccountsMoved.Entry.Value)))
				return rolelease.DecidePrepare(r)
			}}},
	}
	recRunRows(t, real, rows, faults)

	recBubble(t, "vectors", func(t *testing.T) {
		vectors := recVectors{Kind: rolelease.KindAccountsMoved}
		vectors.valid("moved", recAccountsMovedKey, value, nil)
		for _, v := range malformedValues {
			vectors.malformed(v.name, recAccountsMovedKey, v.value)
		}
		recCheckVectors(t, vectors, func(key string, value []byte) ([]byte, error) {
			decoded, err := rolelease.DecodeAccountsMoved(key, value)
			if err != nil {
				return nil, err
			}
			return rolelease.EncodeAccountsMoved(key, decoded)
		})
	})
}
