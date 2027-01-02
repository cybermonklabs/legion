//go:build testhooks

package routes_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
)

var _ = apitest.AppendRows(&callerWholeMounts, "callerWholeMounts", apitest.Itself, []string{
	"GET /api/v2/events/{id}",
})

func callerReleaseProof(t *testing.T, mount callerfixture.CallerMount, kind callerfixture.CapturedCaller, send callerfixture.CallerSend) callerfixture.CallerSend {
	t.Helper()
	if mount.Name() != "POST /api/v2/issues/{key}/tasks/{task}/release/open" {
		return send
	}
	switch kind.Id {
	case "cookie", "cookie-changed-login", "iap", "outsider", "restricted":
		return callerBodyEdited(t, send, func(body map[string]any) { body["verified_team_stop"] = true })
	default:
		return send
	}
}
