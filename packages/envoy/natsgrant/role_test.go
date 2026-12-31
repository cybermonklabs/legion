package natsgrant_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
)

func TestTheRoleServicesGrantIsItsSendsItsHandOverAndItsReplies(t *testing.T) {
	require.Equal(t, natsgrant.Permissions{
		Publish: []string{
			"envoy.roles.v1.pass.send",
			"_INBOX_envoy.session.*.*.roles.>",
			"_INBOX_envoy.dispatch.*.roles.>",
			"_INBOX_envoy.daemon.*.roles.>",
			"_INBOX_envoy.operator.*.roles.>",
			"$SYS.REQ.USER.INFO",
		},
		Subscribe: []string{
			"_INBOX_envoy.role-service.>",
			"envoy.roles.v1.send.> envoy-roles",
			"envoy.roles.v1.holders.> envoy-roles",
			"envoy.roles.v1.successors.> envoy-roles",
			"envoy.roles.v1.claim.> envoy-roles",
			"envoy.roles.v1.read.> envoy-roles",
			"envoy.roles.v1.catchup.> envoy-roles",
			"envoy.roles.v1.receipt.> envoy-roles",
			"envoy.roles.v1.refuse.> envoy-roles",
			"envoy.roles.v1.release.> envoy-roles",
			"$SRV.PING", "$SRV.PING.envoy-roles", "$SRV.PING.envoy-roles.*",
			"$SRV.INFO", "$SRV.INFO.envoy-roles", "$SRV.INFO.envoy-roles.*",
			"$SRV.STATS", "$SRV.STATS.envoy-roles", "$SRV.STATS.envoy-roles.*",
		},
	}, natsgrant.RoleService())
}

func TestARoleSessionIsBoundToItsSessionAndItsContext(t *testing.T) {
	contextID := strings.Repeat("a", 64)
	grant, err := natsgrant.RoleSession("ses_a", contextID)
	require.NoError(t, err)
	own := ".session.ses_a." + contextID
	require.Equal(t, natsgrant.Permissions{
		Publish: []string{
			"envoy.roles.v1.send" + own, "envoy.roles.v1.claim" + own, "envoy.roles.v1.read" + own, "envoy.roles.v1.catchup" + own,
			"envoy.roles.v1.receipt" + own, "envoy.roles.v1.refuse" + own, "envoy.roles.v1.release" + own,
		},
		Subscribe: []string{"_INBOX_envoy" + own + ".roles.>", "envoy.live" + own},
	}, grant)
	other := strings.Repeat("b", 64)
	for _, verb := range []string{"claim", "read", "catchup", "receipt", "refuse", "release"} {
		require.True(t, serverPublishes(grant, "envoy.roles.v1."+verb+own), "the session's own %s", verb)
		for _, foreign := range []string{".session.ses_b." + contextID, ".session.ses_a." + other, ".dispatch.ses_a", own + ".more"} {
			require.False(t, serverPublishes(grant, "envoy.roles.v1."+verb+foreign), "%s%s", verb, foreign)
		}
	}
	for _, verb := range []string{"holders", "successors", "pass", "steal"} {
		require.False(t, serverPublishes(grant, "envoy.roles.v1."+verb+own), "a verb that is no session's: %s", verb)
	}
	for _, foreign := range []string{"envoy.live.session.ses_b." + contextID, "envoy.live.session.ses_a." + other} {
		require.False(t, serverAllows(grant.Subscribe, foreign), "%s", foreign)
	}
	for _, row := range [][2]string{{"*", contextID}, {"ses.a", contextID}, {"ses:a", contextID}, {"", contextID}, {"ses_a", "*"}, {"ses_a", ""}, {"ses_a", "projects"}} {
		_, err := natsgrant.RoleSession(row[0], row[1])
		require.Error(t, err, row)
	}
}

func TestARoleDispatchIsBoundToItsMachineID(t *testing.T) {
	grant, err := natsgrant.RoleDispatch("example-dispatch")
	require.NoError(t, err)
	require.Equal(t, natsgrant.Permissions{
		Publish:   []string{"envoy.roles.v1.send.dispatch.example-dispatch"},
		Subscribe: []string{"_INBOX_envoy.dispatch.example-dispatch.roles.>"},
	}, grant)
	for _, id := range []string{"", "*", ">", "example.dispatch"} {
		_, err := natsgrant.RoleDispatch(id)
		require.Error(t, err, id)
	}
}

func TestOnlyASessionUnderItsContextPublishesAHoldersCall(t *testing.T) {
	calls := []string{"envoy.roles.v1.claim.>", "envoy.roles.v1.read.>", "envoy.roles.v1.catchup.>", "envoy.roles.v1.receipt.>", "envoy.roles.v1.refuse.>", "envoy.roles.v1.release.>"}
	for name, grant := range grantTable(t) {
		published := collisions(grant, calls)
		switch {
		case strings.HasPrefix(name, "RoleSession("), strings.HasPrefix(name, "NativeSession("):
			require.Len(t, published, len(calls), "the holder's calls that %s publishes", name)
		case strings.HasPrefix(name, "WithinProjects(Daemon(), PRIV,"):
			require.Equal(t, []string{"envoy.roles.v1.read.daemon.priv collides with envoy.roles.v1.read.>"}, published, "%s asks who holds a role, and no more", name)
		default:
			require.Empty(t, published, "the holder's calls that %s publishes", name)
		}
	}
}

func TestOnlyACallersOwnGrantPublishesItsSend(t *testing.T) {
	kinds := map[string]string{"RoleSession": "session", "NativeSession": "session", "RoleDispatch": "dispatch", "WithinProjects": "daemon"}
	var daemons []string
	for _, project := range tableProjects {
		daemons = append(daemons, strings.ToLower(project))
	}
	callers := map[string]bool{}
	for name, grant := range grantTable(t) {
		for _, entry := range grant.Publish {
			if !natsgrant.SubjectsOverlap(entry, "envoy.roles.v1.send.>") {
				continue
			}
			builder, caller, _ := strings.Cut(strings.TrimSuffix(name, ")"), "(")
			require.Contains(t, kinds, builder, "%s publishes a role send by %q", name, entry)
			own := []string{strings.ReplaceAll(caller, ", ", ".")}
			if builder == "WithinProjects" {
				require.True(t, strings.HasPrefix(caller, "Daemon(), "), "%s publishes a role send by %q", name, entry)
				own = daemons
			}
			require.Contains(t, own, strings.TrimPrefix(entry, "envoy.roles.v1.send."+kinds[builder]+"."), name)
			callers[builder] = true
		}
	}
	for _, builder := range []string{"RoleSession", "NativeSession", "RoleDispatch"} {
		require.True(t, callers[builder], "%s publishes its own send", builder)
	}
}

func TestOnlyRolePassListenerTakesTheHandOverAndOnlyInItsQueue(t *testing.T) {
	require.Equal(t, natsgrant.Permissions{
		Publish:   []string{"_INBOX_envoy.role-service.>"},
		Subscribe: []string{"envoy.roles.v1.pass.send envoy-role-pass"},
	}, natsgrant.RolePassListener())
	for name, grant := range grantTable(t) {
		if name == "RolePassListener()" {
			continue
		}
		for _, entry := range grant.Subscribe {
			subject, _, _ := strings.Cut(entry, " ")
			require.False(t, natsgrant.SubjectsOverlap(subject, "envoy.roles.v1.pass.send"), "%s subscribes the hand-over by %q", name, entry)
		}
		require.False(t, publishes(grant, "_INBOX_envoy.role-service.reply"), "%s answers a hand-over", name)
		if name != "RoleService()" {
			require.False(t, publishes(grant, "envoy.roles.v1.pass.send"), "%s hands a send over", name)
		}
	}
}
