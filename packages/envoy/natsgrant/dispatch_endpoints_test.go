package natsgrant_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func endpointSubject(t *testing.T, endpoint, machineID string) string {
	t.Helper()
	subject, err := native.DispatchEndpointSubject(endpoint, bus.ListenerSpelling(machineID))
	require.NoError(t, err)
	return subject
}

// The endpoints act for whoever reaches them, on any session. So the Dispatch grant of a machine alone
// sends that machine's requests. That grant and the DispatchListener grant of the machine take them, in
// the endpoints' queue group alone, since a plain subscription would take a second copy of each
// request, and those two alone publish the answers.
func TestDispatchsGrantReachesOnlyItsOwnServiceSubjects(t *testing.T) {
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
				serves := asks || name == "DispatchListener("+machine+")"
				only := func(held bool, entry string) []string {
					if held {
						return []string{entry}
					}
					return nil
				}
				for _, endpoint := range native.DispatchEndpoints() {
					subject := endpointSubject(t, endpoint, machine)
					require.Equal(t, only(asks, subject), reachingEntries(grant.Publish, subject), "%s's publish entries that reach %s", name, subject)
					require.Equal(t, only(serves, subject+" "+bus.DispatchEndpointsQueue), reachingEntries(grant.Subscribe, subject), "%s's subscribe entries that reach %s", name, subject)
					require.False(t, admitsPlain(grant, subject), "%s subscribes %s outside the queue group", name, subject)
				}
				replies := natsgrant.DispatchEndpointsReplyPrefix(machine) + ".>"
				require.Equal(t, only(serves, replies), reachingEntries(grant.Publish, replies), "%s's publish entries that reach %s", name, replies)
			})
		}
	}
}
