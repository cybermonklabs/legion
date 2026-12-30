//go:build testhooks

package routes_test

import (
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"testing"
)

func callerReleaseProof(t *testing.T, mount callerfixture.CallerMount, kind callerfixture.CapturedCaller, send callerfixture.CallerSend) callerfixture.CallerSend {
	t.Helper()
	if mount.Name() != "POST /api/v2/issues/{key}/tasks/{task}/release/open" {
		return send
	}
	switch kind.Id {
	case "cookie", "cookie-changed-login", "iap", "outsider", "restricted":
		// A person must attest the team's stop even when the held task never launched.
		return callerBodyEdited(t, send, func(body map[string]any) { body["verified_team_stop"] = true })
	default:
		return send
	}
}
