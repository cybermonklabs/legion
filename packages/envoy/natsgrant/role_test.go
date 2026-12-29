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
		},
		Subscribe: []string{
			"envoy.roles.v1.send.> envoy-roles",
			"_INBOX_envoy.role-service.>",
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
	require.Equal(t, natsgrant.Permissions{
		Publish:   []string{"envoy.roles.v1.send.session.ses_a." + contextID},
		Subscribe: []string{"_INBOX_envoy.session.ses_a." + contextID + ".roles.>"},
	}, grant)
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

func TestOnlyACallersOwnGrantPublishesItsSend(t *testing.T) {
	kinds := map[string]string{"RoleSession": "session", "RoleDispatch": "dispatch", "WithinProjects": "daemon"}
<<<<<<< 1b715259d087008afa7cf5feed51e24b11cc3b57
	var daemons []string
	for _, project := range tableProjects {
		daemons = append(daemons, strings.ToLower(project))
=======
	var ofProjects []string
	for _, project := range tableProjects {
		ofProjects = append(ofProjects, strings.ToLower(project))
>>>>>>> cb8c4c864fda51178dbda6f9ad8cbad93a602a63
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
<<<<<<< 1b715259d087008afa7cf5feed51e24b11cc3b57
				require.True(t, strings.HasPrefix(caller, "Daemon(), "), "%s publishes a role send by %q", name, entry)
				own = daemons
=======
				own = ofProjects
>>>>>>> cb8c4c864fda51178dbda6f9ad8cbad93a602a63
			}
			require.Contains(t, own, strings.TrimPrefix(entry, "envoy.roles.v1.send."+kinds[builder]+"."), name)
			callers[builder] = true
		}
	}
	for _, builder := range []string{"RoleSession", "RoleDispatch"} {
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
