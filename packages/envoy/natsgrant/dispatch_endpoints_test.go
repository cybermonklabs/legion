package natsgrant_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

func endpointSubject(t *testing.T, endpoint, machineID string) string {
	t.Helper()
	subject, err := native.DispatchEndpointSubject(endpoint, bus.ListenerSpelling(machineID))
	require.NoError(t, err)
	return subject
}

func TestDispatchAloneAsksItsOwnEndpointsAndNoGrantServesThem(t *testing.T) {
	t.Parallel()
	machines := []string{"example-host-a", "example-dispatch", "example-hub", "host.example"}
	grants := grantTable(t)
	grants["Dispatch(host.example)"] = natsgrant.Dispatch("host.example", storeWords)
	require.Len(t, native.DispatchEndpoints(), 5)
	for name, grant := range grants {
		for _, machine := range machines {
			t.Run(name+"/"+machine, func(t *testing.T) {
				t.Parallel()
				asks := name == "Dispatch("+machine+")"
				for _, endpoint := range native.DispatchEndpoints() {
					subject := endpointSubject(t, endpoint, machine)
					var want []string
					if asks {
						want = []string{subject}
					}
					require.Equal(t, want, reachingEntries(grant.Publish, subject), "%s's publish entries that reach %s", name, subject)
					require.Empty(t, reachingEntries(grant.Subscribe, subject), "%s's subscribe entries that reach %s", name, subject)
				}
				replies := natsgrant.DispatchEndpointsReplyPrefix(machine) + ".>"
				require.Empty(t, reachingEntries(grant.Publish, replies), "%s's publish entries that reach %s", name, replies)
			})
		}
	}
}
