package natsgrant_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

// A deployment copies its edge user's lists from the golden, so the golden writes a grant as Edge does.
func TestTheEdgeGoldenIsTheEdgeGrant(t *testing.T) {
	t.Parallel()
	const path = "testdata/edge.golden.json"
	var golden struct {
		MachineID     string   `json:"machine_id"`
		Projects      []string `json:"projects"`
		Publish       []string `json:"publish"`
		Subscribe     []string `json:"subscribe"`
		PublishDeny   []string `json:"publish_deny"`
		SubscribeDeny []string `json:"subscribe_deny"`
	}
	readJSON(t, path, &golden)
	require.Equal(t, edge(t, golden.MachineID, golden.Projects...), natsgrant.Permissions{
		Publish: golden.Publish, Subscribe: golden.Subscribe,
		PublishDeny: golden.PublishDeny, SubscribeDeny: golden.SubscribeDeny,
	}, "%s is not natsgrant.Edge(%q, %q)", path, golden.MachineID, golden.Projects)
}

func TestTheTestListenersGrantIsTheListenerGrant(t *testing.T) {
	t.Parallel()
	const machine = "example-host-a"
	require.Equal(t, streamNamesServerGrant(natsgrant.Listener(machine, storeWords)), testnats.ListenerGrant(t, machine),
		"internal/testnats/testdata/%s is not natsgrant.Listener", testnats.ListenerGrantFixture)
}
