package apirefusal_test

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
)

func TestAgentBodyKeepsTheCompactProtocol(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		code    apicode.Code
		message string
		want    string
	}{
		{"frame", apicode.AgentRowSkipped, "required row 1 did not land", `{"code":"ROW_SKIPPED","message":"required row 1 did not land"}`},
		{"canonical v2 name", apicode.ParentCycle, "the write route refused the approved change", `{"code":"ISSUE_CYCLE","message":"the write route refused the approved change"}`},
		{"escaped message", apicode.AgentCallRefused, "a <b> & \"c\" é\u2028\n", `{"code":"CALL_REFUSED","message":"a \u003cb\u003e \u0026 \"c\" é\u2028\n"}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := apirefusal.AgentBody(row.code, row.message); string(got) != row.want {
				t.Errorf("body = %q, want %q", got, row.want)
			}
		})
	}
}

func TestAgentFramesKeepTheirProtocolBytes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		body    any
		refusal *apirefusal.AgentRefusal
		want    string
	}{
		{"success", json.RawMessage(`{"freed":2}`), nil, `{"body":{"freed":2}}`},
		{"empty body", struct{}{}, nil, `{"body":{}}`},
		{"empty reason", nil, apirefusal.AgentError(apicode.Unauthorized, "no secret", ""), `{"error":{"code":"UNAUTHORIZED","message":"no secret"}}`},
		{"reason", nil, apirefusal.AgentError(apicode.AgentGrantEnded, "signed out", "SESSION_ENDED"), `{"error":{"code":"GRANT_ENDED","message":"signed out","reason":"SESSION_ENDED"}}`},
		{"refusal takes precedence", func() {}, apirefusal.AgentError(apicode.Unauthorized, "no secret", ""), `{"error":{"code":"UNAUTHORIZED","message":"no secret"}}`},
		{"unencodable success", func() {}, nil, `{"error":{"code":"INTERNAL","message":"encode the agent answer"}}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := apirefusal.AgentFrame(row.body, row.refusal, 4096)
			if err != nil || string(got) != row.want {
				t.Errorf("frame = %q, %v; want %q", got, err, row.want)
			}
		})
	}
}

func TestAgentFrameBoundsTheEncodedEnvelope(t *testing.T) {
	t.Parallel()
	const limit = 128
	padding := strings.Repeat("x", limit-len(`{"body":{"pad":""}}`))
	atLimit := `{"body":{"pad":"` + padding + `"}}`
	got, err := apirefusal.AgentFrame(json.RawMessage(`{"pad":"`+padding+`"}`), nil, limit)
	if err != nil || len(got) != limit || string(got) != atLimit {
		t.Fatalf("frame at the limit = %q, %v; want %q", got, err, atLimit)
	}
	for _, row := range []struct {
		name    string
		body    any
		refusal *apirefusal.AgentRefusal
	}{
		{"success one byte over", json.RawMessage(`{"pad":"` + padding + `x"}`), nil},
		{"refusal over", nil, apirefusal.AgentError(apicode.AgentGrantEnded, strings.Repeat("x", limit), "SESSION_ENDED")},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := apirefusal.AgentFrame(row.body, row.refusal, limit)
			const want = `{"error":{"code":"TOO_LARGE","message":"answer exceeds 128 bytes"}}`
			if err != nil || string(got) != want {
				t.Errorf("oversized frame = %q, %v; want %q", got, err, want)
			}
		})
	}
}

func TestAnAgentRefusalHasTheCodeItWasWrittenWith(t *testing.T) {
	t.Parallel()
	for _, code := range []apicode.Code{apicode.AgentRowWaits, apicode.ParentCycle} {
		refusal := apirefusal.AgentError(code, "refused", "")
		if !refusal.HasCode(code) || refusal.HasCode(apicode.AgentCallFailed) || refusal.HasCode(apicode.SigninFailed) {
			t.Errorf("a refusal of %s has its own code %t, another frame code %t and a server code %t; want its own alone",
				code, refusal.HasCode(code), refusal.HasCode(apicode.AgentCallFailed), refusal.HasCode(apicode.SigninFailed))
		}
	}
	var none *apirefusal.AgentRefusal
	if none.HasCode(apicode.AgentCallFailed) || (&apirefusal.AgentRefusal{}).HasCode(apicode.SigninFailed) {
		t.Error("no refusal, or one with no code, has a code")
	}
}

//nolint:paralleltest // each of its subtests swaps the default logger (recordLogs, logtest.SetDefault).
func TestAgentRefusalRejectsCodesWithNoAgentName(t *testing.T) {
	const canary = "credential-from-invalid-agent-refusal"
	for _, row := range []struct {
		name string
		code apicode.Code
	}{
		{"zero", apicode.Code{}},
		{"v1 only", apicode.APIV1Ended},
		{"server", apicode.SigninFailed},
		{"relayed", apicode.Relayed("PEER_FAILURE", 502)},
	} {
		t.Run(row.name, func(t *testing.T) {
			records := recordLogs(t)
			got, err := apirefusal.AgentFrame(nil, apirefusal.AgentError(row.code, canary, canary), 4096)
			const want = `{"error":{"code":"INTERNAL","message":"internal server error"}}`
			if err != nil || string(got) != want {
				t.Errorf("invalid refusal = %q, %v; want %q", got, err, want)
			}
			logged := records.Records()
			if len(logged) != 1 {
				t.Fatalf("logged %d records, want one invalid-code record", len(logged))
			}
			attrs := attrsOf(logged[0])
			if logged[0].Level != slog.LevelError || !strings.Contains(attrs["site"].String(), "agent_test.go:") {
				t.Errorf("invalid-code log = %s %q %v, want ERROR with the caller's site", logged[0].Level, logged[0].Message, attrs)
			}
			if strings.Contains(logged[0].Message+fmt.Sprint(attrs), canary) {
				t.Error("invalid-code log contains the refused message or reason")
			}
		})
	}
}
