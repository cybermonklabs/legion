package store

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestARoleClaimsEpochIsReadFromItsGrantIDElseItsBoundField(t *testing.T) {
	t.Parallel()
	const (
		plainID = "0123456789abcdef0123456789abcdef"
		otherID = "fedcba9876543210fedcba9876543210"
	)

	rows := []struct {
		name           string
		raw            string
		wantEpoch      uint64
		wantBound      uint64
		wantBoundGrant string
		wantGrant      string
		wantHold       string
	}{
		{
			name:      "a 32-character id",
			raw:       fmt.Sprintf(`{"holder_session_id":"ses_a","claimed_at":1000,"grant_id":%q}`, plainID),
			wantEpoch: 0,
			wantBound: 0,
			wantGrant: plainID,
			wantHold:  "ses_a",
		},
		{
			name:      "an empty id",
			raw:       `{"holder_session_id":"ses_a","claimed_at":1000}`,
			wantEpoch: 0,
			wantBound: 0,
			wantGrant: "",
			wantHold:  "ses_a",
		},
		{
			name:      "<epoch>-<id>",
			raw:       fmt.Sprintf(`{"holder_session_id":"ses_a","claimed_at":1000,"grant_id":"1764758400000123-%s"}`, plainID),
			wantEpoch: 1764758400000123,
			wantBound: 0,
			wantGrant: "1764758400000123-" + plainID,
			wantHold:  "ses_a",
		},
		{
			name:      "a leading zero",
			raw:       fmt.Sprintf(`{"holder_session_id":"ses_a","claimed_at":1000,"grant_id":"0176475840000123-%s"}`, plainID),
			wantEpoch: 0,
			wantBound: 0,
			wantGrant: "0176475840000123-" + plainID,
			wantHold:  "ses_a",
		},
		{
			name:      "a hyphen with no digits",
			raw:       fmt.Sprintf(`{"holder_session_id":"ses_a","claimed_at":1000,"grant_id":"-%s"}`, plainID),
			wantEpoch: 0,
			wantBound: 0,
			wantGrant: "-" + plainID,
			wantHold:  "ses_a",
		},
		{
			name:      "upper-case hexadecimal in the id",
			raw:       `{"holder_session_id":"ses_a","claimed_at":1000,"grant_id":"1764758400000123-0123456789ABCDEF0123456789abcdef"}`,
			wantEpoch: 0,
			wantBound: 0,
			wantGrant: "1764758400000123-0123456789ABCDEF0123456789abcdef",
			wantHold:  "ses_a",
		},
		{
			name:           "a bound field beside a plain id with matching holder_epoch_grant_id",
			raw:            fmt.Sprintf(`{"holder_session_id":"ses_a","claimed_at":1000,"grant_id":%q,"holder_epoch":1764758400000456,"holder_epoch_grant_id":%q}`, plainID, plainID),
			wantEpoch:      1764758400000456,
			wantBound:      1764758400000456,
			wantBoundGrant: plainID,
			wantGrant:      plainID,
			wantHold:       "ses_a",
		},
		{
			name:           "a bound field beside a plain id with holder_epoch_grant_id naming another grant",
			raw:            fmt.Sprintf(`{"holder_session_id":"ses_a","claimed_at":1000,"grant_id":%q,"holder_epoch":1764758400000456,"holder_epoch_grant_id":%q}`, plainID, otherID),
			wantEpoch:      0,
			wantBound:      1764758400000456,
			wantBoundGrant: otherID,
			wantGrant:      plainID,
			wantHold:       "ses_a",
		},
		{
			name:           "a bound field beside a plain id with holder_epoch_grant_id absent",
			raw:            fmt.Sprintf(`{"holder_session_id":"ses_a","claimed_at":1000,"grant_id":%q,"holder_epoch":1764758400000456}`, plainID),
			wantEpoch:      0,
			wantBound:      1764758400000456,
			wantBoundGrant: "",
			wantGrant:      plainID,
			wantHold:       "ses_a",
		},
		{
			name:           "a bound field beside an empty id with holder_epoch_grant_id absent",
			raw:            `{"holder_session_id":"ses_a","claimed_at":1000,"holder_epoch":1764758400000456}`,
			wantEpoch:      1764758400000456,
			wantBound:      1764758400000456,
			wantBoundGrant: "",
			wantGrant:      "",
			wantHold:       "ses_a",
		},
		{
			name:           "both forms at once (the id wins)",
			raw:            fmt.Sprintf(`{"holder_session_id":"ses_a","claimed_at":1000,"grant_id":"1764758400000789-%s","holder_epoch":1764758400000456}`, plainID),
			wantEpoch:      1764758400000789,
			wantBound:      1764758400000456,
			wantBoundGrant: "",
			wantGrant:      "1764758400000789-" + plainID,
			wantHold:       "ses_a",
		},
		{
			name:      "a bare session id",
			raw:       "ses_bare_legacy",
			wantEpoch: 0,
			wantBound: 0,
			wantGrant: "",
			wantHold:  "ses_bare_legacy",
		},
	}

	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			claim, err := DecodeRoleClaim([]byte(tc.raw))
			if err != nil {
				t.Fatalf("DecodeRoleClaim(%s): %v", tc.raw, err)
			}
			if claim.HolderSessionID != tc.wantHold {
				t.Fatalf("HolderSessionID = %q, want %q", claim.HolderSessionID, tc.wantHold)
			}
			if claim.GrantID != tc.wantGrant {
				t.Fatalf("GrantID = %q, want %q", claim.GrantID, tc.wantGrant)
			}
			if claim.BoundEpoch != tc.wantBound {
				t.Fatalf("BoundEpoch = %d, want %d", claim.BoundEpoch, tc.wantBound)
			}
			if claim.BoundGrantID != tc.wantBoundGrant {
				t.Fatalf("BoundGrantID = %q, want %q", claim.BoundGrantID, tc.wantBoundGrant)
			}
			if got := claim.HolderEpoch(); got != tc.wantEpoch {
				t.Fatalf("HolderEpoch() = %d, want %d (claim %+v)", got, tc.wantEpoch, claim)
			}
		})
	}

	for _, bad := range []string{
		"0-" + plainID,
		"1764758400000123-" + strings.ToUpper(plainID),
		"1764758400000123-0123456789abcdef",
		"1764758400000123-" + plainID + "0",
	} {
		claim := RoleClaim{HolderSessionID: "ses_a", GrantID: bad}
		if got := claim.HolderEpoch(); got != 0 {
			t.Fatalf("HolderEpoch() for malformed grant_id %q = %d, want 0", bad, got)
		}
	}

	noBound, err := json.Marshal(RoleClaim{HolderSessionID: "ses_a", ClaimedAt: 1000, GrantID: "1764758400000123-" + plainID})
	if err != nil {
		t.Fatalf("marshal without BoundEpoch: %v", err)
	}
	if strings.Contains(string(noBound), "holder_epoch") {
		t.Fatalf("marshaled claim without BoundEpoch contains holder_epoch: %s", noBound)
	}
	withBound, err := json.Marshal(RoleClaim{HolderSessionID: "ses_a", ClaimedAt: 1000, GrantID: plainID, BoundEpoch: 1764758400000456, BoundGrantID: plainID})
	if err != nil {
		t.Fatalf("marshal with BoundEpoch: %v", err)
	}
	if !strings.Contains(string(withBound), `"holder_epoch":1764758400000456`) || !strings.Contains(string(withBound), fmt.Sprintf(`"holder_epoch_grant_id":%q`, plainID)) {
		t.Fatalf("marshaled claim with BoundEpoch = %s, want holder_epoch and holder_epoch_grant_id fields", withBound)
	}
}

func TestARecordWithNoProcessOrRenewalDecodesWithBothZero(t *testing.T) {
	t.Parallel()
	claimed := time.Date(2026, 11, 6, 9, 30, 0, 0, time.UTC).UnixMilli()
	for name, older := range map[string]string{
		"a structured claim an earlier build wrote":   fmt.Sprintf(`{"holder_session_id":"ses_older","claimed_at":%d,"previous_session_id":"ses_oldest"}`, claimed),
		"the bare session id an earlier build stored": "ses_older",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			claim, err := DecodeRoleClaim([]byte(older))
			if err != nil {
				t.Fatalf("decode %q: %v; want it read, since a missing field is not a record this build cannot read", older, err)
			}
			if claim.HolderSessionID != "ses_older" {
				t.Fatalf("the decoded claim is held by %q, want ses_older", claim.HolderSessionID)
			}
			if claim.ClientInstanceID != "" || claim.RenewedAt != 0 {
				t.Fatalf("the decoded claim names instance %q and renewal %d, want both zero: the record carries neither", claim.ClientInstanceID, claim.RenewedAt)
			}
		})
	}
}
