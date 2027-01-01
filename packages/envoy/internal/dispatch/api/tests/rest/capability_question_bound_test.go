//go:build testhooks

package rest_test

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestAQuestionWhoseOptionsAlonePassTheWordingBoundIsDeniedBeforeItsWordsAreKnown(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCapabilityRig(t, testserver.TestServerOptions{})
	writer := rig.Class(t, "person-broker")
	const what = "a question with options past the bound"
	targets := map[string]string{"issue": apitest.CapabilityTitled}
	options := []any{map[string]any{"label": "This way", "description": strings.Repeat("x", contracts.DispatchEventBodyMax)}}
	step := apitest.OneStep(t, what, rig.Ask(t, writer, "dispatch_ask", targets, map[string]any{"options": options}).Answer)
	if step.Verdict != "denied" || step.Code != "CAP_EXCEEDED" {
		t.Errorf("the check of %s, its words left out, answered %+v, want denied CAP_EXCEEDED", what, step)
	}
	asked := callArguments(targets, map[string]any{"question": "Which way?", "options": options})
	requirePairedWithCall(t, what, step, rig.MakeCall(t, writer, "dispatch_ask", asked, nil))
}
