package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

type RoleClaim struct {
	HolderSessionID       string `json:"holder_session_id"`
	ClaimedAt             int64  `json:"claimed_at"`
	PreviousSessionID     string `json:"previous_session_id"`
	GrantID               string `json:"grant_id,omitempty"`
	BoundEpoch            uint64 `json:"holder_epoch,omitempty"`
	BoundGrantID          string `json:"holder_epoch_grant_id,omitempty"`
	ClientInstanceID      string `json:"client_instance_id,omitempty"`
	RenewedAt             int64  `json:"renewed_at,omitempty"`
	RenewedWithoutProcess bool   `json:"renewed_without_process,omitempty"`
	HandedBack            bool   `json:"handed_back,omitempty"`
	Revision              uint64 `json:"-"`
}

func (c RoleClaim) HolderEpoch() uint64 {
	if ep, ok := parseEpochGrantID(c.GrantID); ok {
		return ep
	}
	if c.BoundGrantID == c.GrantID {
		return c.BoundEpoch
	}
	return 0
}

var ErrMalformedRoleClaim = errors.New("malformed role claim")

func DecodeRoleClaim(value []byte) (RoleClaim, error) {
	var claim RoleClaim
	err := json.Unmarshal(value, &claim)
	if err == nil {
		if strings.TrimSpace(claim.HolderSessionID) == "" {
			return RoleClaim{}, fmt.Errorf("%w: it names no holder", ErrMalformedRoleClaim)
		}
		return claim, nil
	}
	if json.Valid(value) {
		return RoleClaim{}, fmt.Errorf("%w: %w", ErrMalformedRoleClaim, err)
	}
	holder := strings.TrimSpace(string(value))
	if holder == "" {
		return RoleClaim{}, fmt.Errorf("%w: a legacy record with an empty holder", ErrMalformedRoleClaim)
	}
	return RoleClaim{HolderSessionID: holder}, nil
}
