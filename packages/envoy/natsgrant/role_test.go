package natsgrant_test

import (
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

func rolePublishes(grant natsgrant.Permissions, subject string) bool {
	for _, deny := range grant.PublishDeny {
		if natsserver.SubjectMatchesFilter(subject, deny) {
			return false
		}
	}
	for _, allow := range grant.Publish {
		if natsserver.SubjectMatchesFilter(subject, allow) {
			return true
		}
	}
	return false
}

func TestRoleRPCAndStorageHaveSeparateAuthority(t *testing.T) {
	rpc, storage := natsgrant.RoleRPC(), natsgrant.RoleStorage()
	for _, subject := range []string{
		"$KV.envoy_role_leases.adm.1.abc",
		"$KV.envoy_role_succession.link.a.b",
		"$JS.API.STREAM.INFO.KV_envoy_role_leases",
		"$JS.API.DIRECT.GET.KV_envoy_role_leases",
		"$JS.API.STREAM.MSG.GET.ENVOY_MAILBOXES",
		"notifications.envoy.mailbox.role.INFRA.worker",
		"notifications.envoy.kept.session.INFRA.ses_a",
		"envoy.roles.v1.execute",
	} {
		require.True(t, rolePublishes(storage, subject), subject)
		require.False(t, rolePublishes(rpc, subject), subject)
	}
	for _, subject := range []string{"_R_.response", "_INBOX_envoy.session.ses_a." + strings.Repeat("a", 64) + ".reply"} {
		require.True(t, rolePublishes(rpc, subject), subject)
		require.False(t, rolePublishes(storage, subject), subject)
	}
	for _, subject := range []string{"envoy.roles.v1.read.session.ses_a." + strings.Repeat("a", 64), "envoy.roles.v1.send.dispatch.dispatch-a", "envoy.roles.v1.complete.listener.listener-a." + strings.Repeat("b", 64)} {
		require.True(t, subscribes(t, rpc, subject), subject)
		require.False(t, subscribes(t, storage, subject), subject)
	}
	for _, subject := range []string{"$JS.API.STREAM.CREATE.KV_envoy_role_leases", "$JS.API.STREAM.UPDATE.KV_envoy_role_leases", "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.untrusted", "$JS.API.DIRECT.GET.KV_envoy_role_succession", "notifications.envoy.mailbox.session.ses_a.ctx", "notifications.dispatch.issue.INFRA.INFRA-1.changed", "notifications.envoy.fanout.owner.1"} {
		require.False(t, rolePublishes(storage, subject), subject)
		require.False(t, rolePublishes(rpc, subject), subject)
	}
	require.True(t, subscribes(t, storage, "_INBOX_envoy.role-storage.service.reply"))
	require.False(t, subscribes(t, storage, "_INBOX_envoy.role-rpc.service.reply"))
	require.False(t, subscribes(t, rpc, "_R_.response"))
	for _, verb := range []string{"PING", "INFO", "STATS"} {
		for _, suffix := range []string{"", ".envoy-roles", ".envoy-roles.instance"} {
			require.True(t, subscribes(t, rpc, "$SRV."+verb+suffix))
		}
		require.False(t, rolePublishes(rpc, "$SRV."+verb))
	}
}

func TestRoleServingGrantsCarryLeaseAndFlowDenies(t *testing.T) {
	context := strings.Repeat("a", 64)
	session, err := natsgrant.RoleSession("ses_a", context)
	require.NoError(t, err)
	executor, err := natsgrant.ListenerExecutor("listener-a")
	require.NoError(t, err)
	for _, grant := range []natsgrant.Permissions{natsgrant.RoleRPC(), natsgrant.RoleStorage(), session, executor} {
		for _, subject := range []string{
			"$KV.envoy_role_leases.dropped.rebuilt.1",
			"$KV.envoy_role_leases.hold.barrier",
			"$KV.envoy_role_leases.accounts.moved",
			"$KV.envoy_role_leases.dropped.stream",
			"$JS.FC.KV_envoy_context_records.reply",
			"$JS.FC._.account.KV_envoy_context_records.reply",
		} {
			require.False(t, rolePublishes(grant, subject), subject)
		}
	}
	require.Equal(t, []string{
		"$KV.envoy_role_leases.dropped.>",
		"$KV.envoy_role_leases.dropped.rebuilt.>",
		"$KV.envoy_role_leases.hold.barrier",
		"$KV.envoy_role_leases.accounts.moved",
	}, natsgrant.RoleStorage().PublishDeny)
	control := natsgrant.Permissions{Publish: []string{"$KV.envoy_role_leases.>", "$JS.FC.>"}, Subscribe: []string{"_INBOX_envoy.control.>"}}
	require.True(t, rolePublishes(control, "$KV.envoy_role_leases.accounts.moved"))
	guarded := natsgrant.WithFlowControlDeny(natsgrant.WithRoleLeaseKeyDeny(control))
	for _, subject := range []string{"$KV.envoy_role_leases.accounts.moved", "$KV.envoy_role_leases.hold.barrier", "$KV.envoy_role_leases.dropped.rebuilt.1", "$JS.FC.KV_envoy_context_records.reply", "$JS.FC._.account.KV_envoy_context_records.reply"} {
		require.False(t, rolePublishes(guarded, subject), subject)
	}
	require.True(t, rolePublishes(guarded, "$KV.envoy_role_leases.stamp"))
	require.True(t, rolePublishes(guarded, "$KV.envoy_role_leases.dropped.stream"))
	for _, account := range []string{"mailboxes", "notifications", "legacy", "roleclaims", "cistate", "roleleases", "rolesuccession", "presence", "redelivery", "store"} {
		require.False(t, rolePublishes(natsgrant.RoleRPC(), "_INBOX_envoy.listener.listener-a."+account+".reply"), account)
	}
}

func TestRoleSessionBindsBothSessionAndContext(t *testing.T) {
	ctx := strings.Repeat("a", 64)
	grant, err := natsgrant.RoleSession("ses_a", ctx)
	require.NoError(t, err)
	for _, verb := range []string{"read", "send"} {
		require.True(t, rolePublishes(grant, "envoy.roles.v1."+verb+".session.ses_a."+ctx))
		for _, suffix := range []string{"session.ses_b." + ctx, "session.ses_a." + strings.Repeat("b", 64), "dispatch.ses_a", "session.ses_a." + ctx + ".extra"} {
			require.False(t, rolePublishes(grant, "envoy.roles.v1."+verb+"."+suffix), suffix)
		}
	}
	require.True(t, subscribes(t, grant, "_INBOX_envoy.session.ses_a."+ctx+".reply"))
	require.False(t, subscribes(t, grant, "_INBOX_envoy.session.ses_b."+ctx+".reply"))
	require.False(t, subscribes(t, grant, "_INBOX_envoy.session.ses_a."+strings.Repeat("b", 64)+".reply"))
	for _, row := range [][2]string{{"*", ctx}, {"ses_a", "*"}, {"ses_a", ""}, {"ses.a", ctx}} {
		_, err := natsgrant.RoleSession(row[0], row[1])
		require.Error(t, err)
	}
}

func TestListenerExecutorGrantDoesNotReachHostOrEdge(t *testing.T) {
	grant, err := natsgrant.ListenerExecutor("listener.a")
	require.NoError(t, err)
	ctx, err := native.ListenerContextID("listener%2Ea", native.CanonicalScope{Scope: "all"})
	require.NoError(t, err)
	completion := "envoy.roles.v1.complete.listener.listener%2Ea." + ctx
	require.True(t, rolePublishes(grant, completion))
	require.False(t, rolePublishes(grant, "envoy.roles.v1.complete.listener.other."+ctx))
	require.False(t, rolePublishes(grant, "envoy.roles.v1.execute"))
	for _, subject := range []string{"$JS.API.STREAM.INFO.KV_envoy_role_leases", "$JS.API.STREAM.MSG.GET.KV_envoy_role_leases"} {
		require.True(t, rolePublishes(grant, subject), subject)
		for _, base := range []natsgrant.Permissions{natsgrant.Listener("listener.a"), natsgrant.Host("listener.a"), edge(t, "listener.a", "PRIV"), natsgrant.Dispatch("listener.a")} {
			require.False(t, rolePublishes(base, subject), subject)
		}
	}
	require.False(t, rolePublishes(grant, "$JS.API.DIRECT.GET.KV_envoy_role_leases"))
	require.Contains(t, grant.Subscribe, "envoy.roles.v1.execute envoy-role-executors")
	for _, base := range []natsgrant.Permissions{natsgrant.Listener("listener.a"), natsgrant.Host("listener.a"), edge(t, "listener.a", "PRIV"), natsgrant.Dispatch("listener.a")} {
		require.False(t, rolePublishes(base, completion))
		require.NotContains(t, base.Subscribe, "envoy.roles.v1.execute envoy-role-executors")
	}
	for _, invalid := range []string{"", "*", "a%2Eb", "a b"} {
		_, err := natsgrant.ListenerExecutor(invalid)
		require.Error(t, err)
	}
}
