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

func TestListenerSendGrantHoldsItsOwnSendAndReplyAlone(t *testing.T) {
	grant, err := natsgrant.ListenerSend("listener.a")
	require.NoError(t, err)
	contextID, err := native.ListenerContextID("listener%2Ea", native.CanonicalScope{Scope: "all"})
	require.NoError(t, err)
	send := "envoy.roles.v1.send.listener.listener%2Ea." + contextID
	require.Equal(t, []string{send}, grant.Publish)
	require.Equal(t, []string{"_INBOX_envoy.listener.listener%2Ea." + contextID + ".>"}, grant.Subscribe)
	executor, err := natsgrant.ListenerExecutor("listener.a")
	require.NoError(t, err)
	require.True(t, rolePublishes(executor, send))
	for _, base := range []natsgrant.Permissions{natsgrant.Listener("listener.a"), natsgrant.WebhookListener("listener.a"), natsgrant.Dispatch("listener.a"), natsgrant.Host("listener.a"), edge(t, "listener.a", "PRIV")} {
		require.False(t, rolePublishes(base, send))
	}
	for _, invalid := range []string{"", "*", ">", "a%2Eb", "a b"} {
		_, err := natsgrant.ListenerSend(invalid)
		require.Error(t, err, invalid)
	}
}

func TestListenerClaimReleaseGrantsBindOwnListenerID(t *testing.T) {
	edgeGrant, err := natsgrant.Edge("listener.a", []string{"PRIV"})
	require.NoError(t, err)
	session, err := natsgrant.RoleSession("ses_a", strings.Repeat("a", 64))
	require.NoError(t, err)
	for name, grant := range map[string]natsgrant.Permissions{
		"listener":              natsgrant.Listener("listener.a"),
		"listener-host":         natsgrant.ListenerHost("listener.a"),
		"webhook-listener":      natsgrant.WebhookListener("listener.a"),
		"webhook-listener-host": natsgrant.WebhookListenerHost("listener.a"),
		"edge":                  edgeGrant,
	} {
		t.Run(name, func(t *testing.T) {
			for _, verb := range []string{"claim", "release"} {
				for _, contextID := range []string{strings.Repeat("a", 64), strings.Repeat("b", 64)} {
					own := "envoy.roles.v1." + verb + ".listener.listener%2Ea." + contextID
					require.True(t, rolePublishes(grant, own), own)
					for _, suffix := range []string{
						"listener.other." + contextID,
						"listener.listener.a." + contextID,
						"listener.listener%2Ea",
						"listener.listener%2Ea." + contextID + ".extra",
						"session.listener%2Ea." + contextID,
						"dispatch.listener%2Ea",
					} {
						subject := "envoy.roles.v1." + verb + "." + suffix
						require.False(t, rolePublishes(grant, subject), subject)
					}
				}
			}
		})
	}
	for name, grant := range map[string]natsgrant.Permissions{
		"host":     natsgrant.Host("listener.a"),
		"dispatch": natsgrant.Dispatch("listener.a"),
		"daemon":   natsgrant.Daemon(),
		"session":  session,
	} {
		t.Run(name, func(t *testing.T) {
			for _, verb := range []string{"claim", "release"} {
				subject := "envoy.roles.v1." + verb + ".listener.listener%2Ea." + strings.Repeat("a", 64)
				require.False(t, rolePublishes(grant, subject), subject)
			}
		})
	}
}

func TestRoleRPCReceivesOnlyListenerClaimReleaseForms(t *testing.T) {
	rpc, storage := natsgrant.RoleRPC(), natsgrant.RoleStorage()
	for _, verb := range []string{"claim", "release"} {
		for _, id := range []string{"listener-a", "listener%2Ea"} {
			subject := "envoy.roles.v1." + verb + ".listener." + id + "." + strings.Repeat("a", 64)
			require.True(t, subscribes(t, rpc, subject), subject)
			require.False(t, subscribes(t, storage, subject), subject)
		}
		for _, suffix := range []string{
			"session.ses_a." + strings.Repeat("a", 64),
			"dispatch.dispatch-a",
			"daemon.daemon-a",
			"operator.operator-a",
		} {
			subject := "envoy.roles.v1." + verb + "." + suffix
			require.False(t, subscribes(t, rpc, subject), subject)
		}
	}
}

func TestRoleStorageMarksGrantIsExact(t *testing.T) {
	rpc, storage := natsgrant.RoleRPC(), natsgrant.RoleStorage()
	for _, subject := range []string{
		"$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.marks-reconciled",
		"$KV.envoy_session_marks.roles-fence",
		"$JS.API.STREAM.INFO.KV_envoy_session_marks",
		"$JS.API.STREAM.MSG.GET.KV_envoy_session_marks",
		"$JS.API.DIRECT.GET.KV_envoy_session_marks",
		"$JS.API.CONSUMER.INFO.KV_envoy_session_marks.envoy-roles-envoy_session_marks",
		"$JS.API.CONSUMER.MSG.NEXT.KV_envoy_session_marks.envoy-roles-envoy_session_marks",
		"notifications.envoy.ownerwake.owner",
		"$KV.envoy_role_leases.gen.ses_marks",
		"$KV.envoy_role_leases.wake-key",
	} {
		t.Run("allowed/"+subject, func(t *testing.T) {
			require.True(t, rolePublishes(storage, subject), subject)
			require.False(t, rolePublishes(rpc, subject), subject)
		})
	}
	for _, subject := range []string{
		"$JS.API.STREAM.INFO.KV_envoy_fanout",
		"$JS.API.STREAM.MSG.GET.KV_envoy_fanout",
		"$JS.API.DIRECT.GET.KV_envoy_fanout",
		"$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.checkpoint.0",
		"$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.wake-key",
		"$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.marks-identity",
		"$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.marks-reconciled.extra",
		"$KV.envoy_fanout.marks-reconciled",
		"$KV.envoy_fanout.wake-key",
		"$KV.envoy_session_marks.mark.ses_marks",
		"$KV.envoy_session_marks.held.ses_marks",
		"$KV.envoy_session_marks.reconcile-gen",
		"$KV.envoy_session_marks.fanout-fence",
		"$KV.envoy_session_marks.hold.barrier",
		"$KV.envoy_session_marks.roles-fence.extra",
		"$JS.API.DIRECT.GET.KV_envoy_session_marks.$KV.envoy_session_marks.mark.ses_marks",
		"$JS.API.CONSUMER.INFO.KV_envoy_session_marks.other",
		"$JS.API.CONSUMER.MSG.NEXT.KV_envoy_session_marks.other",
		"$JS.API.CONSUMER.CREATE.KV_envoy_session_marks",
		"$JS.API.CONSUMER.CREATE.KV_envoy_session_marks.rogue",
		"$JS.API.CONSUMER.CREATE.KV_envoy_session_marks.envoy-roles-envoy_session_marks",
		"$JS.API.CONSUMER.DURABLE.CREATE.KV_envoy_session_marks.rogue",
		"$JS.API.CONSUMER.RESET.KV_envoy_session_marks.envoy-roles-envoy_session_marks",
		"$JS.API.CONSUMER.DELETE.KV_envoy_session_marks.envoy-roles-envoy_session_marks",
		"$JS.ACK.KV_envoy_session_marks.envoy-roles-envoy_session_marks.1.1.1.1.0",
		"$JS.ACK._.account.KV_envoy_session_marks.envoy-roles-envoy_session_marks.1.1.1.1.0",
		"$JS.API.STREAM.CREATE.KV_envoy_session_marks",
		"$JS.API.STREAM.UPDATE.KV_envoy_session_marks",
		"$JS.API.STREAM.PURGE.KV_envoy_session_marks",
		"$JS.API.STREAM.MSG.DELETE.KV_envoy_session_marks",
		"$JS.API.STREAM.INFO.KV_envoy_session_ends",
		"$JS.API.STREAM.MSG.GET.KV_envoy_session_ends",
		"$JS.API.DIRECT.GET.KV_envoy_session_ends",
		"$JS.API.DIRECT.GET.KV_envoy_session_ends.$KV.envoy_session_ends.end.owner.ses_marks",
		"$JS.API.CONSUMER.INFO.KV_envoy_session_ends.reader",
		"$JS.API.CONSUMER.MSG.NEXT.KV_envoy_session_ends.reader",
		"notifications.envoy.ownerwake.owner.extra",
		"$JS.alias.API.STREAM.INFO.KV_envoy_session_marks",
	} {
		t.Run("refused/"+subject, func(t *testing.T) {
			require.False(t, rolePublishes(storage, subject), subject)
			require.False(t, rolePublishes(rpc, subject), subject)
		})
	}
}
