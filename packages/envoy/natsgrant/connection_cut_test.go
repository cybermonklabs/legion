package natsgrant_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func TestConnectionCutIsItsExactGrant(t *testing.T) {
	t.Parallel()
	require.Equal(t, "_INBOX_envoy._connection_cut", natsgrant.ConnectionCutInbox)
	require.Equal(t, natsgrant.Permissions{
		Publish:   []string{"$SYS.REQ.SERVER.PING.CONNZ", "$SYS.REQ.SERVER.*.KICK"},
		Subscribe: []string{"_INBOX_envoy._connection_cut.>"},
	}, natsgrant.ConnectionCut())
	require.True(t, natsgrant.IsConnectionCut(natsgrant.ConnectionCut()))
}

func TestIsConnectionCutRefusesAnyOtherGrant(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*natsgrant.Permissions){
		"another-system-request": func(p *natsgrant.Permissions) { p.Publish = append(p.Publish, "$SYS.REQ.SERVER.PING.JSZ") },
		"wildcard-request":       func(p *natsgrant.Permissions) { p.Publish[0] = "$SYS.REQ.SERVER.PING.*" },
		"without-kick":           func(p *natsgrant.Permissions) { p.Publish = p.Publish[:1] },
		"system-events":          func(p *natsgrant.Permissions) { p.Subscribe = append(p.Subscribe, "$SYS.ACCOUNT.>") },
		"census-inbox":           func(p *natsgrant.Permissions) { p.Subscribe = []string{natsgrant.HoldCensusInbox + ".>"} },
		"publish-deny":           func(p *natsgrant.Permissions) { p.PublishDeny = []string{"$SYS.REQ.SERVER.*.LDM"} },
		"subscribe-deny":         func(p *natsgrant.Permissions) { p.SubscribeDeny = []string{"_INBOX.>"} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			grant := natsgrant.ConnectionCut()
			change(&grant)
			require.False(t, natsgrant.IsConnectionCut(grant), "%v", grant)
		})
	}
	require.False(t, natsgrant.IsConnectionCut(natsgrant.HoldCensus()))
	require.False(t, natsgrant.IsHoldCensus(natsgrant.ConnectionCut()))
}
