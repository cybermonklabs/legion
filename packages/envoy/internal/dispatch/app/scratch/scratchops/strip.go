//go:build testhooks

package scratchops

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type StripPaintsInput struct{ routing.Chain }

// StripPaints is a test hook, which a server serves only with its test-hooks flag.
var StripPaints = routing.Declare(Operations, routing.Operation[StripPaintsInput, PaintOutput]{
	Huma: huma.Operation{Method: http.MethodPost, Path: "/scratch/_test/strip", Description: "Test hook: strip every paint."},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightDeployment, Scope: routing.ScopeNoWrite, TestHook: true,
	},
})
