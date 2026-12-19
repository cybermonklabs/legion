package natsgrant_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

// withDispatchCIDurable is dispatch, a Dispatch set of the merge-base fixture after
// withLegionStateDurable, with the calls Dispatch's CI-lane intake and repair gained after it
// (dispatchCILaneCalls): ENVOY_CI_EVENTS's info and its durable dispatch-ci's info, pulls and
// acknowledgements, after legion-state-events' acknowledgement. They hold no create or delete of
// the durable. It sits in a file of its own, with no build constraint, since
// TestEachGrantMatchesTheSetItReplaces reads it on every platform.
func withDispatchCIDurable(t *testing.T, dispatch set) set {
	t.Helper()
	after := slices.Index(dispatch.Publish, "$JS.ACK.ENVOY_NOTIFICATIONS.legion-state-events.>")
	require.GreaterOrEqual(t, after, 0, "the Dispatch set holds no legion-state-events acknowledgement")
	return set{
		Publish: slices.Insert(slices.Clone(dispatch.Publish), after+1,
			"$JS.API.STREAM.INFO.ENVOY_CI_EVENTS",
			"$JS.API.CONSUMER.INFO.ENVOY_CI_EVENTS.dispatch-ci",
			"$JS.API.CONSUMER.MSG.NEXT.ENVOY_CI_EVENTS.dispatch-ci",
			"$JS.ACK.ENVOY_CI_EVENTS.dispatch-ci.>",
		),
		Subscribe: dispatch.Subscribe,
	}
}
