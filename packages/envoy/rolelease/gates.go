package rolelease

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// RebuiltRecord is the value of dropped.rebuilt.<generation>, the generation gate: the held
// operator's connection-list read found that every executor connection opened before the generation
// began serving has ended, at CheckedAt.
type RebuiltRecord struct {
	CheckedAt time.Time
}

// AccountsMoved is the value of accounts.moved: the two role buckets moved, at MovedAt, into the
// RoleLeases and RoleSuccession accounts.
type AccountsMoved struct {
	MovedAt time.Time
}

// The account names that accounts.moved holds, and its key.
const (
	LeasesAccount     = "RoleLeases"
	SuccessionAccount = "RoleSuccession"
	accountsMovedKey  = "accounts.moved"
)

// BootstrapRecoveryID is the recovery id of the bootstrap generation, which had no earlier executor
// connection and needs no dropped.rebuilt.<generation>.
const BootstrapRecoveryID = "bootstrap"

type rebuiltWire struct {
	OlderExecutorsEnded *bool   `json:"older_executors_ended,omitzero"`
	CheckedAt           *string `json:"checked_at,omitzero"`
}

type accountsMovedWire struct {
	LeasesAccount     *string `json:"leases_account,omitzero"`
	SuccessionAccount *string `json:"succession_account,omitzero"`
	MovedAt           *string `json:"moved_at,omitzero"`
}

func rebuiltKey(generation uint64) string { return "dropped.rebuilt." + generationToken(generation) }

func parseRebuiltKey(key string) (uint64, error) {
	tokens := strings.Split(key, ".")
	if len(tokens) != 3 || tokens[0] != "dropped" || tokens[1] != "rebuilt" {
		return 0, malformed(KindRebuilt, key, "the key is not dropped.rebuilt.<generation>, the one key of the dropped. family")
	}
	return parseGenerationToken(KindRebuilt, key, tokens[2])
}

// EncodeRebuiltRecord encodes the value of the generation gate key.
func EncodeRebuiltRecord(key string, record RebuiltRecord) ([]byte, error) {
	data, err := encodeCanonical(rebuiltWire{OlderExecutorsEnded: new(true), CheckedAt: new(formatFixedTime(record.CheckedAt))})
	if err != nil {
		return nil, err
	}
	if _, err := DecodeRebuiltRecord(key, data); err != nil {
		return nil, err
	}
	return data, nil
}

// DecodeRebuiltRecord strictly decodes the value of dropped.rebuilt.<generation>: exactly
// older_executors_ended true and checked_at.
func DecodeRebuiltRecord(key string, data []byte) (RebuiltRecord, error) {
	if _, err := parseRebuiltKey(key); err != nil {
		return RebuiltRecord{}, err
	}
	var wire rebuiltWire
	if err := decodeStrict(KindRebuilt, key, data, &wire); err != nil {
		return RebuiltRecord{}, err
	}
	c := recordCheck{kind: KindRebuilt, key: key}
	if c.present("older_executors_ended", wire.OlderExecutorsEnded != nil) && !*wire.OlderExecutorsEnded {
		c.fail("member \"older_executors_ended\" is false")
	}
	record := RebuiltRecord{CheckedAt: c.time("checked_at", wire.CheckedAt)}
	if c.err != nil {
		return RebuiltRecord{}, c.err
	}
	return record, nil
}

// EncodeAccountsMoved encodes the value of accounts.moved.
func EncodeAccountsMoved(key string, record AccountsMoved) ([]byte, error) {
	data, err := encodeCanonical(accountsMovedWire{LeasesAccount: new(LeasesAccount), SuccessionAccount: new(SuccessionAccount), MovedAt: new(formatFixedTime(record.MovedAt))})
	if err != nil {
		return nil, err
	}
	if _, err := DecodeAccountsMoved(key, data); err != nil {
		return nil, err
	}
	return data, nil
}

// DecodeAccountsMoved strictly decodes the value of accounts.moved: exactly leases_account
// RoleLeases, succession_account RoleSuccession and moved_at.
func DecodeAccountsMoved(key string, data []byte) (AccountsMoved, error) {
	if key != accountsMovedKey {
		return AccountsMoved{}, malformed(KindAccountsMoved, key, "the key is not %s", accountsMovedKey)
	}
	var wire accountsMovedWire
	if err := decodeStrict(KindAccountsMoved, key, data, &wire); err != nil {
		return AccountsMoved{}, err
	}
	c := recordCheck{kind: KindAccountsMoved, key: key}
	if leases := c.text("leases_account", wire.LeasesAccount); c.err == nil && leases != LeasesAccount {
		c.fail("member \"leases_account\" is %q, not %s", leases, LeasesAccount)
	}
	if succession := c.text("succession_account", wire.SuccessionAccount); c.err == nil && succession != SuccessionAccount {
		c.fail("member \"succession_account\" is %q, not %s", succession, SuccessionAccount)
	}
	record := AccountsMoved{MovedAt: c.time("moved_at", wire.MovedAt)}
	if c.err != nil {
		return AccountsMoved{}, c.err
	}
	return record, nil
}

// ErrGateClosed marks a gate's refusal of a prepare. The role service raises the gate's alert on
// each such refusal.
var ErrGateClosed = errors.New("rolelease: a gate refuses the prepare")

// GateRefusal is a gate's refusal: the kind of the key it read, and why, an absent key or the
// strict decoder's refusal of its value.
type GateRefusal struct {
	Gate Kind
	Err  error
}

func (e *GateRefusal) Error() string {
	return fmt.Sprintf("rolelease: the %s gate refuses the prepare: %v", e.Gate, e.Err)
}

func (e *GateRefusal) Unwrap() []error { return []error{ErrGateClosed, e.Err} }

// CheckRebuildGate is the rebuild gate before a prepare of generation, whose recovery id is
// recoveryID: it passes for the bootstrap generation, and otherwise only when the read of
// dropped.rebuilt.<generation>, value with found false when the key is absent, decodes strictly.
func CheckRebuildGate(generation uint64, recoveryID string, value []byte, found bool) error {
	if recoveryID == BootstrapRecoveryID {
		return nil
	}
	key := rebuiltKey(generation)
	if !found {
		return &GateRefusal{Gate: KindRebuilt, Err: fmt.Errorf("%s is absent", key)}
	}
	if _, err := DecodeRebuiltRecord(key, value); err != nil {
		return &GateRefusal{Gate: KindRebuilt, Err: err}
	}
	return nil
}

// CheckAccountMoveGate is the account-move gate before any prepare: it passes only when the read of
// accounts.moved, value with found false when the key is absent, decodes strictly.
func CheckAccountMoveGate(value []byte, found bool) error {
	if !found {
		return &GateRefusal{Gate: KindAccountsMoved, Err: fmt.Errorf("%s is absent", accountsMovedKey)}
	}
	if _, err := DecodeAccountsMoved(accountsMovedKey, value); err != nil {
		return &GateRefusal{Gate: KindAccountsMoved, Err: err}
	}
	return nil
}
