// Package wire has the names and the two decoders of listenerwire/native that the copied judges call. It reads only
// what rawAnswer writes; fidelity.py plays the same answers through the real decoders.
package wire

import "encoding/json"

const (
	RoleCallVerbClaim   = "claim"
	RoleCallVerbRead    = "read"
	RoleCallVerbRelease = "release"
	RoleCallVerbCatchup = "catchup"
	RoleCallVerbReceipt = "receipt"

	RoleClaimResultHeld        = "held"
	RoleClaimResultRefused     = "refused"
	RoleClaimResultUnavailable = "unavailable"

	RoleClaimModeSoft = "soft"
	RoleClaimModeHard = "hard"

	RoleReleaseModeRelease  = "release"
	RoleReleaseModeHandBack = "hand_back"

	RoleClaimRefusalHeldByOther = "held_by_other"
	RoleClaimRefusalNotAllowed  = "not_allowed"

	LeaseResultLease       = "lease"
	LeaseResultNoLease     = "no_lease"
	LeaseResultNotAllowed  = "not_allowed"
	LeaseResultUnavailable = "unavailable"

	RoleEndResultDone        = "done"
	RoleEndResultClaimAgain  = "claim_again"
	RoleEndResultSuperseded  = "superseded"
	RoleEndResultUnavailable = "unavailable"

	RoleCatchupResultNotAllowed = "not_allowed"
)

type RoleLeaseHolder struct {
	Session          string `json:"session"`
	ClientInstanceID string `json:"client_instance_id"`
	HandedBack       bool   `json:"handed_back"`
}

type RoleClaimAnswer struct {
	Result       string           `json:"result"`
	Reason       string           `json:"reason,omitempty"`
	HolderEpoch  uint64           `json:"holder_epoch,omitempty"`
	Holder       *RoleLeaseHolder `json:"holder,omitempty"`
	RetryAfterMs uint64           `json:"retry_after_ms,omitempty"`
}

type RoleLeaseRead struct {
	Result       string           `json:"result"`
	HolderEpoch  uint64           `json:"holder_epoch,omitempty"`
	Holder       *RoleLeaseHolder `json:"holder,omitempty"`
	RetryAfterMs uint64           `json:"retry_after_ms,omitempty"`
}

type RoleEndAnswer struct {
	Result       string `json:"result"`
	RetryAfterMs uint64 `json:"retry_after_ms,omitempty"`
}

var (
	claims = map[string]RoleClaimAnswer{}
	reads  = map[string]RoleLeaseRead{}
	ends   = map[string]RoleEndAnswer{}
)

func decoded[T any](known map[string]T, raw []byte) (T, error) {
	if a, ok := known[string(raw)]; ok {
		return a, nil
	}
	var a T
	err := json.Unmarshal(raw, &a)
	if err == nil {
		known[string(raw)] = a
	}
	return a, err
}

func DecodeRoleClaimAnswer(raw []byte) (RoleClaimAnswer, error) { return decoded(claims, raw) }
func DecodeRoleLeaseRead(raw []byte) (RoleLeaseRead, error)     { return decoded(reads, raw) }
func DecodeRoleEndAnswer(raw []byte) (RoleEndAnswer, error)     { return decoded(ends, raw) }
