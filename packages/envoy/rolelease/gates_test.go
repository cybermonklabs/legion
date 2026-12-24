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
	decode func(key string, data []byte) (rolelease.AccountsMoved, error)
	gate   func(value []byte, found bool) error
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
	real := accountGate{decode: rolelease.DecodeAccountsMoved, gate: rolelease.CheckAccountMoveGate}
	gateRefuses := func(err error) error {
		var refusal *rolelease.GateRefusal
		if !errors.Is(err, rolelease.ErrGateClosed) || !errors.As(err, &refusal) || refusal.Gate != rolelease.KindAccountsMoved {
			return fmt.Errorf("the gate answers %v, want the account-move gate's refusal", err)
		}
		return nil
	}

	rows := []recRow[accountGate]{
		{"round-trip", func(g accountGate) error {
			if got, err := g.decode(recAccountsMovedKey, value); err != nil || got != moved {
				return fmt.Errorf("accounts.moved decodes as %+v, %v; want %+v", got, err, moved)
			}
			if _, err := g.decode("accounts.moved.3", value); recDecodeError(err, rolelease.KindAccountsMoved) != nil {
				return fmt.Errorf("a value under another key: %v", recDecodeError(err, rolelease.KindAccountsMoved))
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
			return gateRefuses(g.gate(nil, false))
		}},
		{"empty-value", func(g accountGate) error {
			return gateRefuses(g.gate([]byte{}, true))
		}},
		{"wrong-account", func(g accountGate) error {
			for _, v := range malformedValues {
				if err := gateRefuses(g.gate([]byte(v.value), true)); err != nil {
					return fmt.Errorf("%s: %w", v.name, err)
				}
			}
			return nil
		}},
		{"after-the-move", func(g accountGate) error {
			if err := g.gate(value, true); err != nil {
				return fmt.Errorf("a valid record: the gate answers %v, want it to pass on to the generation wait and the rebuild gate", err)
			}
			return nil
		}},
	}
	faults := []recFault[accountGate]{
		{"gate-reads-existence", "empty-value", accountGate{decode: real.decode, gate: func(_ []byte, found bool) error {
			if found {
				return nil
			}
			return rolelease.CheckAccountMoveGate(nil, false)
		}}},
		{"codec-accepts-another-account", "wrong-account", accountGate{decode: real.decode, gate: func(value []byte, found bool) error {
			named := strings.NewReplacer(`"RoleLease"`, `"RoleLeases"`, `"roleleases"`, `"RoleLeases"`, `"succession_account":"RoleLeases"`, `"succession_account":"RoleSuccession"`).Replace(string(value))
			return rolelease.CheckAccountMoveGate([]byte(named), found)
		}}},
	}
	recRunRows(t, real, rows, faults)

	recBubble(t, "vectors", func(t *testing.T) {
		vectors := recVectors{Kind: rolelease.KindAccountsMoved}
		vectors.valid("moved", recAccountsMovedKey, value, nil)
		for _, v := range malformedValues {
			vectors.malformed(v.name, recAccountsMovedKey, v.value)
		}
		vectors.malformed("other-key", "accounts.moved.3", string(value))
		recCheckVectors(t, vectors, func(key string, value []byte) ([]byte, error) {
			decoded, err := rolelease.DecodeAccountsMoved(key, value)
			if err != nil {
				return nil, err
			}
			return rolelease.EncodeAccountsMoved(key, decoded)
		})
	})
}
