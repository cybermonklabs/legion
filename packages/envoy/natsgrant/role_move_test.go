package natsgrant_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

func TestRoleMoveIsItsExactGrant(t *testing.T) {
	t.Parallel()
	require.Equal(t, natsgrant.Permissions{
		Publish: []string{
			"$JS.API.STREAM.INFO.KV_envoy_known_sessions",
			"$JS.API.STREAM.INFO.KV_envoy_role_leases",
			"$JS.API.STREAM.INFO.KV_envoy_role_succession",
			"$JS.API.STREAM.INFO.KV_envoy_role_outcomes",
			"$JS.API.STREAM.INFO.ENVOY_ROLE_MAILBOXES_0",
			"$JS.API.STREAM.INFO.ENVOY_ROLE_MAILBOXES_1",
			"$JS.API.STREAM.INFO.ENVOY_ROLE_MAILBOXES_2",
			"$JS.API.STREAM.INFO.ENVOY_ROLE_MAILBOXES_3",
		},
		Subscribe: []string{"_INBOX_envoy.role-move.service.>"},
	}, natsgrant.RoleMove())
}

func TestRoleMoveAsksForEachStoreThatTheRoleServiceKeepsOnTheNewServers(t *testing.T) {
	t.Parallel()
	asked := 0
	for _, stream := range natsgrant.RoleServiceStores() {
		servers, err := topology.ServersOf(stream)
		require.NoError(t, err)
		if servers == topology.NativeServers {
			require.Contains(t, natsgrant.RoleMove().Publish, "$JS.API.STREAM.INFO."+stream)
			asked++
		}
	}
	require.Equal(t, 7, asked, "the role service's stores on the new servers")
}

func TestRoleMoveCensusIsItsExactGrant(t *testing.T) {
	t.Parallel()
	require.Equal(t, natsgrant.Permissions{
		Publish:   []string{"$SYS.REQ.SERVER.PING.CONNZ"},
		Subscribe: []string{"_INBOX_envoy.role-move.census.>"},
	}, natsgrant.RoleMoveCensus())
	require.True(t, natsgrant.IsRoleMoveCensus(natsgrant.RoleMoveCensus()))
}

func TestIsRoleMoveCensusRefusesAnyOtherGrant(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*natsgrant.Permissions){
		"kick":             func(p *natsgrant.Permissions) { p.Publish = append(p.Publish, "$SYS.REQ.SERVER.*.KICK") },
		"accountz":         func(p *natsgrant.Permissions) { p.Publish = append(p.Publish, "$SYS.REQ.SERVER.PING.ACCOUNTZ") },
		"jsz":              func(p *natsgrant.Permissions) { p.Publish = append(p.Publish, "$SYS.REQ.SERVER.PING.JSZ") },
		"one-server":       func(p *natsgrant.Permissions) { p.Publish[0] = "$SYS.REQ.SERVER.*.CONNZ" },
		"wildcard-request": func(p *natsgrant.Permissions) { p.Publish[0] = "$SYS.REQ.SERVER.PING.*" },
		"no-request":       func(p *natsgrant.Permissions) { p.Publish = nil },
		"a-store":          func(p *natsgrant.Permissions) { p.Publish = append(p.Publish, natsgrant.RoleMove().Publish[0]) },
		"system-events":    func(p *natsgrant.Permissions) { p.Subscribe = append(p.Subscribe, "$SYS.ACCOUNT.>") },
		"the-cuts-inbox":   func(p *natsgrant.Permissions) { p.Subscribe = []string{natsgrant.ConnectionCutInbox + ".>"} },
		"publish-deny":     func(p *natsgrant.Permissions) { p.PublishDeny = []string{"$SYS.REQ.SERVER.*.LDM"} },
		"subscribe-deny":   func(p *natsgrant.Permissions) { p.SubscribeDeny = []string{"_INBOX.>"} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			grant := natsgrant.RoleMoveCensus()
			change(&grant)
			require.False(t, natsgrant.IsRoleMoveCensus(grant), "%v", grant)
		})
	}
	for name, grant := range map[string]natsgrant.Permissions{
		"the hold's census": natsgrant.HoldCensus(), "the connection cut": natsgrant.ConnectionCut(), "the same tool's first login": natsgrant.RoleMove(),
	} {
		require.False(t, natsgrant.IsRoleMoveCensus(grant), name)
	}
	require.False(t, natsgrant.IsHoldCensus(natsgrant.RoleMoveCensus()))
	require.False(t, natsgrant.IsConnectionCut(natsgrant.RoleMoveCensus()))
}
