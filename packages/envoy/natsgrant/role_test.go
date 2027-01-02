package natsgrant_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestTheRoleServicesGrantIsItsSendsItsHandOverAndItsReplies(t *testing.T) {
	require.Equal(t, natsgrant.Permissions{
		Publish: []string{
			"envoy.roles.v1.pass.send",
			"envoy.roles.v1.pass.read",
			"_INBOX_envoy.session.*.*.roles.>",
			"_INBOX_envoy.listener.*.roles.>",
			"_INBOX_envoy.dispatch.*.roles.>",
			"_INBOX_envoy.daemon.*.roles.>",
			"_INBOX_envoy.operator.*.roles.>",
			"envoy.live.session.*.*",
			"envoy.roles.v1.pass.mail",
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
	for id, spelled := range map[string]string{"example-dispatch": "example-dispatch", "a/b": "a%2Fb", `a\b`: "a%5Cb"} {
		grant, err := natsgrant.RoleDispatch(id)
		require.NoError(t, err)
		require.Equal(t, natsgrant.Permissions{
			Publish:   []string{"envoy.roles.v1.send.dispatch." + spelled, "envoy.roles.v1.read.dispatch." + spelled},
			Subscribe: []string{"_INBOX_envoy.dispatch." + spelled + ".roles.>"},
		}, grant)
	}
	for _, id := range []string{"", "*", ">", "example.dispatch", "example dispatch"} {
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
		case strings.HasPrefix(name, "RoleListener("):
			require.Len(t, published, 6, "%s claims, releases, asks who holds a role, reads its mail and confirms or refuses it, and no more: %q", name, published)
		case strings.HasPrefix(name, "RoleDispatchListener("):
			require.Len(t, published, 3, "%s claims, releases and asks who holds a role, and no more: %q", name, published)
		case strings.HasPrefix(name, "RoleDispatch("):
			require.Len(t, published, 1, "%s asks who holds a role, and no more: %q", name, published)
		case strings.HasPrefix(name, "WithinProjects(Daemon(), PRIV,"):
			require.Equal(t, []string{"envoy.roles.v1.read.daemon.priv collides with envoy.roles.v1.read.>"}, published, "%s asks who holds a role, and no more", name)
		default:
			require.Empty(t, published, "the holder's calls that %s publishes", name)
		}
	}
}

const (
	allProjectsContext = "3a14edafba75b8f9ba8d40e483c8fd0d0246bad61192c02750be067d4b4fd9ff"
	twoProjectsContext = "d3c8077c3cd012c2e6f472a51389a5152f18c899f1a78a58d0ebca5095113f91"
)

func roleListenerPublishes(identity, contextID string) []string {
	return []string{
		"envoy.roles.v1.send.listener." + identity + "." + contextID,
		"envoy.roles.v1.claim.listener." + identity + "." + contextID,
		"envoy.roles.v1.release.listener." + identity + "." + contextID,
		"envoy.roles.v1.read.listener." + identity + "." + contextID,
		"envoy.roles.v1.holders.listener." + identity + "." + contextID,
		"envoy.roles.v1.catchup.listener." + identity + "." + contextID,
		"envoy.roles.v1.receipt.listener." + identity + "." + contextID,
		"envoy.roles.v1.refuse.listener." + identity + "." + contextID,
		"$JS.API.STREAM.INFO.KV_envoy_role_groups",
		"$JS.API.STREAM.MSG.GET.KV_envoy_role_groups",
		"$JS.API.STREAM.INFO.KV_envoy_role_groups_copy",
		"$JS.API.STREAM.MSG.GET.KV_envoy_role_groups_copy",
		"$JS.API.STREAM.INFO.KV_envoy_role_leases",
		"$JS.API.STREAM.INFO.KV_envoy_role_succession",
		"$JS.API.STREAM.INFO.KV_envoy_role_outcomes",
		"$JS.API.STREAM.INFO.ENVOY_ROLE_MAILBOXES_0",
		"$JS.API.STREAM.INFO.ENVOY_ROLE_MAILBOXES_1",
		"$JS.API.STREAM.INFO.ENVOY_ROLE_MAILBOXES_2",
		"$JS.API.STREAM.INFO.ENVOY_ROLE_MAILBOXES_3",
	}
}

func TestARoleListenerIsBoundToItsMachineIDAndItsScope(t *testing.T) {
	for _, row := range []struct {
		name, machineID, identity string
		projects                  []string
		contextID                 string
	}{
		{"every project", "example-hub", "example-hub", nil, allProjectsContext},
		{"two projects", "example-edge", "example-edge", []string{"PRIV", "OTHER"}, twoProjectsContext},
	} {
		t.Run(row.name, func(t *testing.T) {
			scope, err := natsgrant.RoleListenerScope(row.machineID, row.projects == nil, row.projects)
			require.NoError(t, err)
			grant, err := natsgrant.RoleListener(row.machineID, scope)
			require.NoError(t, err)
			require.Equal(t, natsgrant.Permissions{
				Publish:   roleListenerPublishes(row.identity, row.contextID),
				Subscribe: []string{"_INBOX_envoy.listener." + row.identity + ".roles." + row.contextID + ".>"},
			}, grant)
		})
	}
	scope, err := natsgrant.RoleListenerScope("host.example.internal", true, nil)
	require.NoError(t, err)
	grant, err := natsgrant.RoleListener("host.example.internal", scope)
	require.NoError(t, err)
	require.Contains(t, grant.Subscribe[0], "_INBOX_envoy.listener.host%2Eexample%2Einternal.roles.")
	_, err = natsgrant.RoleListener("example-hub", native.CanonicalScope{})
	require.Error(t, err, "no scope")
}

func TestAListenersScopeIsTheOneOfItsEntryWhateverTheOrderOfItsProjects(t *testing.T) {
	all, err := natsgrant.RoleListenerScope("example-hub", true, nil)
	require.NoError(t, err)
	require.Equal(t, native.CanonicalScope{Scope: "all", Projects: []string{}, OnBehalfOf: "listener:example-hub"}, all)

	configured := []string{"PRIV", "OTHER"}
	named, err := natsgrant.RoleListenerScope("host.example.internal", false, configured)
	require.NoError(t, err)
	require.Equal(t, native.CanonicalScope{Scope: "named", Projects: []string{"OTHER", "PRIV"}, OnBehalfOf: "listener:host%2Eexample%2Einternal"}, named)
	require.Equal(t, []string{"PRIV", "OTHER"}, configured, "the caller's list")

	for name, row := range map[string]struct {
		machineID   string
		allProjects bool
		projects    []string
	}{
		"no project and not every one": {"example-hub", false, nil},
		"every project beside a list":  {"example-hub", true, []string{"PRIV"}},
		"a project twice":              {"example-hub", false, []string{"PRIV", "PRIV"}},
		"a project in lower case":      {"example-hub", false, []string{"priv"}},
		"no machine id":                {"", true, nil},
		"a machine id outside ASCII":   {"example-h\u00fcb", true, nil},
	} {
		scope, err := natsgrant.RoleListenerScope(row.machineID, row.allProjects, row.projects)
		require.Error(t, err, name)
		require.Zero(t, scope, name)
	}
}

func TestOnlyACallersOwnGrantPublishesItsCalls(t *testing.T) {
	kinds := map[string]string{"RoleSession": "session", "NativeSession": "session", "RoleDispatch": "dispatch", "RoleListener": "listener", "RoleDispatchListener": "listener", "WithinProjects": "daemon", "Dispatch": "dispatch"}
	var daemons []string
	for _, project := range tableProjects {
		daemons = append(daemons, strings.ToLower(project))
	}
	calls := map[string][]string{}
	for name, grant := range grantTable(t) {
		for _, verb := range []string{"send", "claim", "release", "read", "holders"} {
			for _, entry := range grant.Publish {
				if !natsgrant.SubjectsOverlap(entry, "envoy.roles.v1."+verb+".>") {
					continue
				}
				builder, caller, _ := strings.Cut(strings.TrimSuffix(name, ")"), "(")
				require.Contains(t, kinds, builder, "%s publishes a role call by %q", name, entry)
				own := []string{strings.ReplaceAll(caller, ", ", ".")}
				if builder == "WithinProjects" {
					require.True(t, strings.HasPrefix(caller, "Daemon(), "), "%s publishes a role call by %q", name, entry)
					own = daemons
				}
				require.Contains(t, own, strings.TrimPrefix(entry, "envoy.roles.v1."+verb+"."+kinds[builder]+"."), name)
				if !slices.Contains(calls[builder], verb) {
					calls[builder] = append(calls[builder], verb)
				}
			}
		}
	}
	require.Equal(t, []string{"send", "claim", "release", "read"}, calls["RoleSession"])
	require.Equal(t, []string{"send", "claim", "release", "read"}, calls["NativeSession"])
	require.Equal(t, []string{"send", "read"}, calls["RoleDispatch"])
	require.Equal(t, []string{"holders"}, calls["Dispatch"])
	require.Equal(t, []string{"send", "claim", "release", "read", "holders"}, calls["RoleListener"])
	require.Equal(t, calls["RoleListener"], calls["RoleDispatchListener"])
}

func TestOnlyAListenersOwnGrantReadsTheRoleGroupsAndNoneWritesAStoreOfTheRoleService(t *testing.T) {
	stores := []string{"KV_envoy_role_groups", "KV_envoy_role_groups_copy", "KV_envoy_role_leases", "KV_envoy_role_succession", "KV_envoy_role_outcomes",
		"ENVOY_ROLE_MAILBOXES_0", "ENVOY_ROLE_MAILBOXES_1", "ENVOY_ROLE_MAILBOXES_2", "ENVOY_ROLE_MAILBOXES_3"}
	readers := map[string]bool{}
	for name, grant := range grantTable(t) {
		builder, _, _ := strings.Cut(name, "(")
		if slices.Contains([]string{"Operator", "OperatorHeldIn", "HeldAPI"}, builder) {
			continue
		}
		for _, store := range stores {
			if publishes(grant, "$JS.API.STREAM.MSG.GET."+store) {
				readers[builder] = true
			}
			if bucket, ok := strings.CutPrefix(store, "KV_"); ok && strings.HasSuffix(builder, "Listener") {
				require.False(t, publishes(grant, "$KV."+bucket+".group.small"), "%s writes a key of %s", name, bucket)
			}
		}
	}
	require.Equal(t, map[string]bool{"RoleListener": true, "RoleDispatchListener": true, "RoleStorage": true}, readers)
}

func TestOnlyRolePassListenerTakesTheHandOverAndOnlyInItsQueue(t *testing.T) {
	require.Equal(t, natsgrant.Permissions{
		Publish:   []string{"_INBOX_envoy.role-service.>"},
		Subscribe: []string{"envoy.roles.v1.pass.send envoy-role-pass", "envoy.roles.v1.pass.read envoy-role-pass", "envoy.roles.v1.pass.mail"},
	}, natsgrant.RolePassListener())
	publishers := map[string]string{"envoy.roles.v1.pass.send": "RoleService()", "envoy.roles.v1.pass.read": "RoleService()", "envoy.roles.v1.pass.mail": "RoleService()"}
	for name, grant := range grantTable(t) {
		if name == "RolePassListener()" {
			continue
		}
		for _, entry := range grant.Subscribe {
			subject, _, _ := strings.Cut(entry, " ")
			for handOver := range publishers {
				require.False(t, natsgrant.SubjectsOverlap(subject, handOver), "%s subscribes %s by %q", name, handOver, entry)
			}
		}
		require.False(t, publishes(grant, "_INBOX_envoy.role-service.reply"), "%s answers a hand-over", name)
		for handOver, publisher := range publishers {
			require.Equal(t, name == publisher, publishes(grant, handOver), "%s publishes %s", name, handOver)
		}
	}
}

func TestAListenersEntryIsRefusedForAnotherKindAndForAnEdgeOfNoProject(t *testing.T) {
	for _, kind := range []string{natsgrant.KindDaemon, natsgrant.KindRoleService, "", natsgrant.KindEdgeListener} {
		grant, err := natsgrant.ListenerEntry(kind, "example-hub", storeWords, true, nil)
		require.Error(t, err, kind)
		require.Zero(t, grant, kind)
	}
}
