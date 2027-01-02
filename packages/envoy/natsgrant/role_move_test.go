package natsgrant_test

import (
	"slices"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

func TestRoleMoveIsItsExactGrant(t *testing.T) {
	t.Parallel()
	want := []string{
		"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS", "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.*",
		"$JS.API.STREAM.INFO.KV_envoy_role_succession",
		"$KV.envoy_role_groups.group.*", "$KV.envoy_role_groups_copy.group.*", "$KV.envoy_roles.>", "$KV.envoy_role_leases.>", "$KV.envoy_role_outcomes.>",
		"notifications.envoy.kept.role.>", "notifications.envoy.kept.cursor.>", "notifications.envoy.kept.for.*.cursor.>", "notifications.envoy.kept.cutoff.>",
		"notifications.envoy.kept.expired.*", "notifications.envoy.kept.expired.*.*",
		"notifications.envoy.kept.daemon.*.*", "notifications.envoy.kept.daemon.*.*.*",
		"notifications.envoy.notice.*.*", "notifications.agent.*", "notifications.legion.*.reports",
	}
	for _, bucket := range []string{
		"envoy_known_sessions", "envoy_private_projects", "envoy_session_consumers", "envoy_role_groups", "envoy_role_groups_copy",
		"envoy_roles", "envoy_role_leases", "envoy_role_outcomes",
	} {
		want = append(want, "$JS.API.STREAM.INFO.KV_"+bucket, "$JS.API.STREAM.MSG.GET.KV_"+bucket)
	}
	for _, n := range []string{"0", "1", "2", "3"} {
		want = append(want, "$JS.API.STREAM.INFO.ENVOY_ROLE_MAILBOXES_"+n, "$JS.API.STREAM.MSG.GET.ENVOY_ROLE_MAILBOXES_"+n, "$JS.API.STREAM.PURGE.ENVOY_ROLE_MAILBOXES_"+n,
			"notifications.envoy.mailbox.role."+n+".*.*.*", "notifications.envoy.mailbox.role."+n+".cutoff.*.n.*")
	}
	grant := natsgrant.RoleMove()
	require.ElementsMatch(t, want, grant.Publish)
	require.Equal(t, []string{"_INBOX_envoy.role-move.service.>"}, grant.Subscribe)
	require.Equal(t, []string{"$KV.envoy_role_leases.dropped.rebuilt.>", "$KV.envoy_role_leases.hold.barrier", "$KV.envoy_role_leases.accounts.moved"}, grant.PublishDeny)
	require.Empty(t, grant.SubscribeDeny)
}

func TestRoleMoveWritesEachSubjectThatAMoveWrites(t *testing.T) {
	t.Parallel()
	grant := natsgrant.FamilyDeny(natsgrant.RoleMove(), natsgrant.FamilyGrantRoleMove)
	subjects := append(engineNotices(t),
		bus.KeptRoleSubject(plainRole.Key()), bus.KeptRoleCursorSubject(legionRole.Key()), bus.KeptRoleForCursorSubject(time.Hour, legionRole.Key()),
		bus.KeptExpiredSubject("reviewer"), bus.KeptExpiredSubject(legionRole.Key()), contracts.AgentTopicPrefix+"ses_a", bus.LegionReportSubject("acme"),
		"$KV."+bus.RoleClaimBucket+"."+plainRole.Key(), "$KV."+bus.RoleLeasesBucket+"."+legionRole.Key(), "$KV."+bus.RoleOutcomesBucket+".c1",
	)
	for _, group := range []contracts.CutoffGroup{contracts.CutoffSmall, contracts.CutoffRest} {
		subjects = append(subjects, contracts.KeptCutoffSubject(group, 7),
			"$KV."+bus.RoleClaimBucket+"."+contracts.CutoffKey(group), "$KV."+bus.RoleLeasesBucket+"."+contracts.CutoffKey(group))
		for _, record := range []string{bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket} {
			subjects = append(subjects, "$KV."+record+".group."+string(group))
		}
		for n := range topology.RoleMailStreams {
			subjects = append(subjects, contracts.RoleMailboxCutoffSubject(uint64(n), group, 7, 12), n.Prefix()+plainRole.Key()+".c1")
		}
	}
	for _, subject := range subjects {
		allowed := func(entries []string) bool {
			return slices.ContainsFunc(entries, func(entry string) bool { return natsserver.SubjectMatchesFilter(subject, entry) })
		}
		require.True(t, allowed(grant.Publish), "no entry allows %s", subject)
		require.False(t, allowed(grant.PublishDeny), "a deny takes %s back", subject)
	}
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
