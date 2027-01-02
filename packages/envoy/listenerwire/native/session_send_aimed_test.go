package native

import "testing"

// A session names the address for the log's answer to its send, and nothing stops it from naming another's.
func TestWhoeverIsAimedAnAnswerOfTheLogReadsNothingInIt(t *testing.T) {
	t.Parallel()
	for _, answer := range []string{
		`{"stream":"ENVOY_NOTIFICATIONS","seq":5}`,
		`{"stream":"ENVOY_NOTIFICATIONS","seq":5,"duplicate":true}`,
		`{"error":{"code":503,"err_code":10077,"description":"maximum messages exceeded"},"stream":"ENVOY_NOTIFICATIONS","seq":0}`,
	} {
		for name, read := range map[string]func(raw []byte) error{
			"heartbeat":     func(raw []byte) error { _, err := DecodeHeartbeatRequest(raw, "ses-other"); return err },
			"list":          func(raw []byte) error { _, err := DecodeSessionListRequest(raw); return err },
			"mail":          func(raw []byte) error { _, err := DecodeSessionMailRequest(raw); return err },
			"receipt":       func(raw []byte) error { _, err := DecodeSessionReceiptRequest(raw); return err },
			"refuse":        func(raw []byte) error { _, err := DecodeSessionRefuseRequest(raw); return err },
			"read-one":      func(raw []byte) error { _, err := DecodeSessionReadOneRequest(raw); return err },
			"read":          func(raw []byte) error { _, err := DecodeSessionReadRequest(raw); return err },
			"role-claim":    func(raw []byte) error { _, err := DecodeRoleClaimRequest(raw); return err },
			"role-catchup":  func(raw []byte) error { _, err := DecodeRoleCatchupRequest(raw); return err },
			"role-receipt":  func(raw []byte) error { _, err := DecodeRoleReceiptRequest(raw); return err },
			"role-refuse":   func(raw []byte) error { _, err := DecodeRoleRefuseRequest(raw); return err },
			"role-release":  func(raw []byte) error { _, err := DecodeRoleReleaseRequest(raw); return err },
			"role-holders":  func(raw []byte) error { _, err := DecodeRoleHoldersRequest(raw); return err },
			"role-chain":    func(raw []byte) error { _, err := DecodeRoleChainRequest(raw); return err },
			"role-pass":     func(raw []byte) error { _, err := DecodeRolePassRequest(raw); return err },
			"role-send":     func(raw []byte) error { _, err := DecodeRoleSendRequest(raw); return err },
			"role-push":     func(raw []byte) error { _, err := DecodeRolePush(raw); return err },
			"move-end":      func(raw []byte) error { _, err := DecodeMoveEndRequest(raw); return err },
			"session-frame": func(raw []byte) error { _, err := DecodeFrame(nil, raw); return err },
			"live-copy":     func(raw []byte) error { _, err := DecodeSessionLiveCopy("ses-other", nil, raw); return err },
		} {
			if err := read([]byte(answer)); err == nil {
				t.Errorf("%s reads %s as its own", name, answer)
			}
		}
	}
}
