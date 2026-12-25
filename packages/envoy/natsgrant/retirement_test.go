package natsgrant_test

import (
	"slices"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const (
	retirementKey  = "$KV.envoy_retirements.legacy-relay"
	retirementGet  = "$JS.API.DIRECT.GET.KV_envoy_retirements.$KV.envoy_retirements.legacy-relay"
	retirementInfo = "$JS.API.STREAM.INFO.KV_envoy_retirements"
)

func reaching(publish []string, subject string) []string {
	return slices.DeleteFunc(slices.Clone(publish), func(entry string) bool { return !natsserver.SubjectsCollide(entry, subject) })
}

func TestOnlyTheOpenRetirementWindowGrantsAWriteOnTheRetirementsBucket(t *testing.T) {
	released := natsgrant.Operator(natsgrant.OperatorPhaseReleased)
	require.Equal(t, natsgrant.Permissions{Publish: append(slices.Clone(released.Publish), retirementKey), Subscribe: released.Subscribe},
		natsgrant.Operator(natsgrant.OperatorPhaseRetirement))

	grants := grantTable(t)
	require.Contains(t, grants, "Operator(retirement)")
	for name, grant := range grants {
		want := []string{}
		if name == "Operator(retirement)" {
			want = []string{retirementKey}
		}
		require.Equal(t, want, reaching(grant.Publish, "$KV.envoy_retirements.>"), "what %s writes in the bucket", name)
	}
}

func TestTheHeldOperatorReadsTheRetirementKeyAndNoOtherOperatorDoes(t *testing.T) {
	for phase, held := range map[natsgrant.OperatorPhase]bool{
		natsgrant.OperatorPhaseReleased:   false,
		natsgrant.OperatorPhaseRetirement: false,
		natsgrant.OperatorPhasePrepare:    false,
		natsgrant.OperatorPhaseHeld:       true,
	} {
		// The table's own rows give held the stream's info too: the read-back's rows stand without them.
		publish := natsgrant.OperatorPublish(phase, []topology.Store{})
		for _, read := range []string{retirementGet, retirementInfo} {
			require.Equal(t, held, slices.Contains(publish, read), "%s holds %s", phase, read)
		}
		require.Empty(t, reaching(publish, "$JS.API.DIRECT.GET.KV_envoy_retirements.$KV.envoy_retirements.another"), "%s reads another key of the bucket", phase)
	}
}
