package natsgrant_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslevel"
)

type earlyFamilyRow struct {
	capture, deny string
	writers       []string
}

func barrierStores() []string {
	return []string{
		"envoy_interests", "envoy_roles", "envoy_sessions", "envoy_known_sessions", "legion_agents", "envoy_ci_state",
		"envoy_merge_state", "envoy_dpop_proofs", "envoy_session_consumers", "envoy_consumer_repairs", "envoy_webhook_redelivery", "envoy_context_records",
		"envoy_presence", "envoy_waiting_items", "envoy_session_records", "envoy_fanout", "envoy_fanout_liveness", "envoy_role_leases", "envoy_role_succession",
		"envoy_role_outcomes", "envoy_role_groups", "envoy_role_groups_copy", "envoy_transfers", "envoy_private_projects",
		"envoy_privacy_answer",
	}
}

func earlyFamilyRows() []earlyFamilyRow {
	listeners := []string{"Listener", "ListenerHost", "WebhookListener", "WebhookListenerHost", "Dispatch", "DispatchListener"}
	statics := []string{"static:gke", "static:envoy-hub", "static:dispatch", "static:dispatch-stg"}
	writers := func(first []string, last ...string) []string { return slices.Concat(first, listeners, last, statics) }
	edge := []string{"Edge", "static:edge-a", "static:edge-b"}
	sessionListeners := []string{"Listener", "ListenerHost", "WebhookListener", "WebhookListenerHost", "static:gke", "static:envoy-hub"}
	rows := []earlyFamilyRow{
		{"notifications.envoy.mailbox.>", "notifications.envoy.mailbox.>", []string{"kind:role-storage", "kind:fanout", "Operator(held)", "OperatorHeldIn", "kind:role-move"}},
		{"notifications.envoy.agentinput.cut", "notifications.envoy.agentinput.cut", []string{"Operator(held)", "OperatorHeldIn"}},
		{"notifications.envoy.context.>", "notifications.envoy.context.>", nil},
		{"notifications.envoy.retire.*", "notifications.envoy.retire.>", []string{"kind:fanout"}},
		{"notifications.envoy.list.>", "notifications.envoy.list.>", []string{"kind:catchup-store"}},
		{"notifications.envoy.fanout.owner.>", "notifications.envoy.fanout.>", []string{"kind:fanout"}},
		{"notifications.envoy.authority.>", "notifications.envoy.authority.>", []string{"kind:fanout"}},
		{"notifications.envoy.deadletter.*.*", "notifications.envoy.deadletter.*.*", []string{"kind:catchup-store"}},
		{"notifications.envoy.deadletter.r.*.*", "notifications.envoy.deadletter.r.*.*", nil},
		{"notifications.envoy.catchup.visibility", "notifications.envoy.catchup.visibility", []string{"kind:catchup-store"}},
		{"notifications.envoy.catchup.witness", "notifications.envoy.catchup.witness", []string{"kind:catchup-store"}},
		{"notifications.envoy.hold.barrier", "notifications.envoy.hold.barrier", []string{"Operator(held)", "OperatorHeldIn"}},
		{"notifications.envoy.brokerwake.>", "notifications.envoy.brokerwake.>", []string{"kind:broker-wake"}},
		{"notifications.envoy.mark.owner.>", "notifications.envoy.mark.owner.>", nil},
		{"notifications.envoy.mark.*.*", "notifications.envoy.mark.*.*", nil},
		{"notifications.envoy.ownerwake.>", "notifications.envoy.ownerwake.>", nil},
		{"notifications.envoy.control.>", "notifications.envoy.control.>", []string{"kind:catchup-store", "kind:fanout"}},
		{"notifications.envoy.control.catchup.>", "notifications.envoy.control.catchup.>", []string{"kind:catchup-store"}},
		{"notifications.envoy.control.fanout.>", "notifications.envoy.control.fanout.>", []string{"kind:fanout"}},
		{"notifications.envoy.kept.session.>", "notifications.envoy.kept.session.>", nil},
		{"notifications.envoy.kept.daemon.>", "notifications.envoy.kept.daemon.>", []string{"kind:role-storage", "kind:role-move"}},
		{"notifications.envoy.kept.cutoff.>", "notifications.envoy.kept.cutoff.>", []string{"kind:role-move"}},
		{"notifications.envoy.kept.fence.>", "notifications.envoy.kept.fence.>", writers(nil)},
		{"notifications.envoy.kept.role.>", "notifications.envoy.kept.role.>", writers(nil, "kind:role-move")},
		{"notifications.envoy.kept.expired.>", "notifications.envoy.kept.expired.>", writers(nil, "kind:role-storage", "kind:role-move")},
		{"notifications.envoy.kept.for.>", "notifications.envoy.kept.for.>", writers(nil, "kind:role-move")},
		{"notifications.envoy.kept.for.*.role.>", "notifications.envoy.kept.for.*.role.>", writers(nil)},
		{"notifications.envoy.kept.cursor.>", "notifications.envoy.kept.cursor.>", writers(nil, "kind:role-move")},
		{"notifications.envoy.kept.for.*.cursor.>", "notifications.envoy.kept.for.*.cursor.>", writers(nil, "kind:role-move")},
		{"notifications.envoy.kept.unseen", "notifications.envoy.kept.unseen", []string{"Dispatch", "static:dispatch", "static:dispatch-stg"}},
		{"notifications.envoy.resume.>", "notifications.envoy.resume.>", slices.Concat(edge, sessionListeners)},
		{"notifications.envoy.takeover.>", "notifications.envoy.takeover.>", writers(nil)},
		{"notifications.envoy.exceptions.notifications.agent.>", "notifications.envoy.exceptions.notifications.agent.>", writers(edge)},
		{"notifications.envoy.exceptions.notifications.team.>", "notifications.envoy.exceptions.notifications.team.>", writers(nil)},
		{"notifications.envoy.exceptions.notifications.role.>", "notifications.envoy.exceptions.notifications.role.>", writers(edge)},
		{"notifications.envoy.deliver.>", "notifications.envoy.deliver.>", writers(edge)},
		{"notifications.envoy.relayreply.>", "notifications.envoy.relayreply.>", edge},
		{"notifications.envoy.notice.>", "notifications.envoy.notice.>", writers([]string{"kind:catchup-store", "kind:role-storage", "kind:role-move"})},
		{"envoy.dispatch.marked-expiry.v1", "envoy.dispatch.marked-expiry.v1", writers(nil)},
		{"envoy.controller-feed.receipt.>", "envoy.controller-feed.receipt.>", sessionListeners},
		{"notifications.envoy.kept.delivery-permit.>", "notifications.envoy.kept.delivery-permit.>", writers(nil)},
		{"notifications.envoy.kept.delivery-duplicate.>", "notifications.envoy.kept.delivery-duplicate.>", writers(nil)},
		{"envoy.dispatch.controller-delivery.*", "envoy.dispatch.controller-delivery.*", writers(nil)},
		{"envoy.dispatch.controller-delivery-reply.*", "envoy.dispatch.controller-delivery-reply.*", []string{"Dispatch", "static:dispatch", "static:dispatch-stg"}},
		{"envoy.dispatch.edge-controller-claim.*.*", "envoy.dispatch.edge-controller-claim.*.*", writers(edge)},
		{"envoy.dispatch.edge-controller-claim-reply.>", "envoy.dispatch.edge-controller-claim-reply.>", sessionListeners},
		{"envoy.controller-feed.intake.*.*", "envoy.controller-feed.intake.*.*", writers(edge)},
		{"envoy.controller-feed.intake-answers.>", "envoy.controller-feed.intake-answers.>", []string{"Listener", "WebhookListener", "static:gke", "static:envoy-hub"}},
		{"envoy.dispatch.controller-projection.*", "envoy.dispatch.controller-projection.*", []string{"ControllerCutoverOperator"}},
		{"envoy.dispatch.controller-projection-reply.*", "envoy.dispatch.controller-projection-reply.*", []string{"Dispatch", "static:dispatch", "static:dispatch-stg"}},
		{"envoy.dispatch.historical-mail-floor.v1", "envoy.dispatch.historical-mail-floor.v1", []string{"Dispatch", "static:dispatch", "static:dispatch-stg"}},
		{"envoy.dispatch.historical-mail-floor-reply.*", "envoy.dispatch.historical-mail-floor-reply.*", []string{"Listener", "WebhookListener", "static:gke", "static:envoy-hub"}},
		{"notifications.legion.wake", "notifications.legion.wake", writers(nil, "kind:fanout", "kind:role-storage")},
		{"notifications.legion.*.wake", "notifications.legion.*.wake", writers(nil, "kind:fanout", "kind:role-storage")},
		{"private.*.notifications.legion.*.wake", "private.*.notifications.legion.*.wake", writers(nil, "kind:fanout", "kind:role-storage")},
		{"private.*.notifications.legion.wake", "private.*.notifications.legion.wake", writers(nil, "kind:fanout", "kind:role-storage")},
		{"notifications.legion.*.input.v1.>", "notifications.legion.*.input.v1.>", []string{"WithinProjects(Daemon)"}},
		{"notifications.envoy.github_rate.>", "notifications.envoy.github_rate.>", []string{"Daemon", "WithinProjects(Daemon)", "Dispatch", "static:legion-daemon", "static:dispatch", "static:dispatch-stg"}},
		{"notifications.envoy.refused_message_end.*", "notifications.envoy.refused_message_end.>", slices.Concat(edge, sessionListeners)},
		{"notifications.envoy.mailbox.fence.>", "notifications.envoy.mailbox.fence.>", []string{"kind:fanout"}},
		{"notifications.envoy.mailbox.hold.barrier", "notifications.envoy.mailbox.hold.barrier", []string{"Operator(held)", "OperatorHeldIn"}},
		{"notifications.envoy.mailbox.session.>", "notifications.envoy.mailbox.session.>", []string{"kind:fanout"}},
		{"notifications.envoy.mailbox.role.>", "notifications.envoy.mailbox.role.>", []string{"kind:role-storage", "kind:role-move", "Operator(held)", "OperatorHeldIn"}},
		{"notifications.envoy.mailbox.role.*.*.*.>", "notifications.envoy.mailbox.role.*.*.*.>", []string{"kind:role-storage", "kind:role-move"}},
		{"notifications.envoy.mailbox.role.*.cutoff.>", "notifications.envoy.mailbox.role.*.cutoff.>", []string{"kind:role-move"}},
		{"notifications.envoy.mailbox.role.hold.barrier", "notifications.envoy.mailbox.role.hold.barrier", []string{"Operator(held)", "OperatorHeldIn"}},
		{"notifications.envoy.mailbox.role.*.hold.barrier", "notifications.envoy.mailbox.role.*.hold.barrier", []string{"Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_presence.>", "$KV.envoy_presence.>", slices.Concat([]string{"kind:catchup-store", "Operator(held)", "OperatorHeldIn"}, edge, sessionListeners)},
		{"$KV.envoy_presence._read_service", "$KV.envoy_presence._read_service", []string{"kind:catchup-store", "Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_presence._listeners", "$KV.envoy_presence._listeners", slices.Concat([]string{"Operator(held)", "OperatorHeldIn"}, edge, sessionListeners)},
		{"$KV.envoy_waiting_items.>", "$KV.envoy_waiting_items.>", slices.Concat([]string{"Operator(held)", "OperatorHeldIn"}, sessionListeners)},
		{"$KV.envoy_session_records.>", "$KV.envoy_session_records.>", []string{"kind:catchup-store", "Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_fanout.>", "$KV.envoy_fanout.>", []string{"kind:fanout", "Operator(held)", "OperatorHeldIn", "Operator(prepare)", "Operator(released)"}},
		{"$KV.envoy_fanout_liveness.>", "$KV.envoy_fanout_liveness.>", []string{"kind:fanout", "Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_role_leases.>", "$KV.envoy_role_leases.>", []string{"kind:role-storage", "kind:role-move", "Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_role_leases.cutoff.>", "$KV.envoy_role_leases.cutoff.>", []string{"kind:role-move"}},
		{"$KV.envoy_roles.cutoff.>", "$KV.envoy_roles.cutoff.>", []string{"kind:role-move"}},
		{"$KV.envoy_role_succession.>", "$KV.envoy_role_succession.>", []string{"kind:role-storage", "kind:role-move", "Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_role_outcomes.>", "$KV.envoy_role_outcomes.>", []string{"kind:role-storage", "kind:role-move", "Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_role_groups.>", "$KV.envoy_role_groups.>", []string{"kind:role-storage", "kind:role-move", "Topology", "Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_role_groups_copy.>", "$KV.envoy_role_groups_copy.>", []string{"kind:role-storage", "kind:role-move", "Topology", "Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_role_groups.proof.pod_logins", "$KV.envoy_role_groups.proof.pod_logins", []string{"kind:role-move", "Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_transfers.>", "$KV.envoy_transfers.>", []string{"kind:session-move", "Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_private_projects.>", "$KV.envoy_private_projects.>", []string{"Dispatch", "Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_privacy_answer.>", "$KV.envoy_privacy_answer.>", []string{"Dispatch", "Topology", "Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_fanout.newest.>", "$KV.envoy_fanout.newest.>", []string{"kind:fanout", "Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_fanout.behind.>", "$KV.envoy_fanout.behind.>", []string{"kind:fanout", "Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_fanout.place.>", "$KV.envoy_fanout.place.>", []string{"kind:fanout", "Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_fanout.owner.>", "$KV.envoy_fanout.owner.>", []string{"kind:fanout", "Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_fanout.loss.>", "$KV.envoy_fanout.loss.>", []string{"kind:fanout", "Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_fanout.mail.>", "$KV.envoy_fanout.mail.>", []string{"kind:fanout", "Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_fanout.projects.>", "$KV.envoy_fanout.projects.>", []string{"kind:fanout", "Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_fanout.checkpoint.>", "$KV.envoy_fanout.checkpoint.>", []string{"kind:fanout", "Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_fanout.readiness", "$KV.envoy_fanout.readiness", []string{"kind:fanout", "Operator(held)", "OperatorHeldIn"}},
	}
	for _, store := range barrierStores() {
		for _, key := range []string{"$KV." + store + ".hold.barrier", "$KV." + store + ".hold.barrier.*"} {
			if key != "$KV.envoy_role_leases.hold.barrier" {
				rows = append(rows, earlyFamilyRow{key, key, []string{"Operator(held)", "OperatorHeldIn"}})
			}
		}
	}
	return rows
}

func TestEarlyFamilyListenerLanesAreLostByTheStatedGrantsAlone(t *testing.T) {
	const relayReceipts = "notifications.envoy.relayreply.>"
	grants, err := natsgrant.Grants("ses_a", []string{"m"}, []string{"FIXTURE"}, storeWords, jetStreamWord, tableDaemonAccount)
	require.NoError(t, err)
	for _, lane := range []string{
		"notifications.envoy.kept.role.>", "notifications.envoy.kept.expired.>", "notifications.envoy.kept.for.>", "notifications.envoy.kept.for.*.role.>",
		"notifications.envoy.kept.cursor.>", "notifications.envoy.kept.for.*.cursor.>", "notifications.envoy.resume.>", "notifications.envoy.takeover.>",
		"notifications.envoy.exceptions.notifications.agent.>", "notifications.envoy.exceptions.notifications.team.>",
		"notifications.envoy.exceptions.notifications.role.>", "notifications.envoy.deliver.>", relayReceipts, "notifications.legion.wake",
	} {
		want := []string{"Host"}
		if lane == relayReceipts {
			want = []string{"Dispatch", "DispatchListener", "Host", "Listener", "ListenerHost", "WebhookListener", "WebhookListenerHost"}
		}
		var lost []string
		for label, grant := range grants {
			name := earlyFamilyName(label)
			if !natsgrant.PassesFamily(grant, lane) && natsgrant.PassesFamily(earlyFamilyBuilder(t, name), lane) {
				lost = append(lost, name)
			}
		}
		require.ElementsMatch(t, want, lost, "the grants that %s is taken from", lane)
	}
}

func earlyFamilyCaptures() []string {
	var captures []string
	for _, row := range earlyFamilyRows() {
		captures = append(captures, row.capture)
	}
	return captures
}

func earlyFamilyName(label string) string {
	switch label {
	case "Operator(released)", "Operator(prepare)", "Operator(held)":
		return label
	case "HeldAPI(Measure())", "HeldAPI(JSRead())", "HeldAPI(StepDown())", "WithFlowControlDeny(HoldProbe())", "WithRoleLeaseKeyDeny(HoldProbe())":
		return strings.Replace(label, "())", ")", 1)
	}
	name, _, _ := strings.Cut(label, "(")
	switch name {
	case "WithinProjects":
		return "WithinProjects(Daemon)"
	case "BrokerWake":
		return "kind:broker-wake"
	case "RoleStorage":
		return "kind:role-storage"
	case "RoleMove":
		return "kind:role-move"
	case "CatchupStore":
		return "kind:catchup-store"
	case "Fanout":
		return "kind:fanout"
	case "SessionMove":
		return "kind:session-move"
	}
	return name
}

func earlyFamilyBuilder(t *testing.T, name string) natsgrant.Permissions {
	t.Helper()
	for _, builder := range natsgrant.Builders() {
		if builder.Name == name {
			return builder.Grant
		}
	}
	t.Fatalf("Builders() holds no %s", name)
	return natsgrant.Permissions{}
}

func narrowedBuilders(deny, narrower string) []natsgrant.Builder {
	builders := natsgrant.Builders()
	for index := range builders {
		builders[index].Grant.PublishDeny = slices.Clone(builders[index].Grant.PublishDeny)
		for entry, subject := range builders[index].Grant.PublishDeny {
			if subject == deny {
				builders[index].Grant.PublishDeny[entry] = narrower
			}
		}
	}
	return builders
}

func TestEarlyFamilyGrants(t *testing.T) {
	const machine = "m"
	listeners := map[string]natsgrant.Permissions{
		"Listener":            natsgrant.Listener(machine, storeWords),
		"ListenerHost":        natsgrant.ListenerHost(machine, storeWords),
		"WebhookListener":     natsgrant.WebhookListener(machine, storeWords),
		"WebhookListenerHost": natsgrant.WebhookListenerHost(machine, storeWords),
		"Dispatch":            natsgrant.Dispatch(machine, storeWords),
		"DispatchListener":    natsgrant.DispatchListener(machine, storeWords),
	}
	host := natsgrant.Host(machine)
	for name, built := range listeners {
		class := natsgrant.FamilyGrantListener
		switch name {
		case "Dispatch":
			class = natsgrant.FamilyGrantDispatch
		case "DispatchListener":
			class = natsgrant.FamilyGrantDispatchListener
		}
		requireEarlyFamilyDenies(t, name, built, natsgrant.FamilyDeny(built, class))
	}
	requireEarlyFamilyDenies(t, "Host", host, natsgrant.FamilyDeny(host, natsgrant.FamilyGrantHost))

	golden, err := os.ReadFile("testdata/edge.golden.json")
	require.NoError(t, err)
	var pinned struct {
		PublishDeny []string `json:"publish_deny"`
	}
	require.NoError(t, json.Unmarshal(golden, &pinned))
	require.Equal(t, []string{
		"notifications.dispatch.>", "notifications.github.>", "notifications.ci.>",
		"notifications.envoy.hold.barrier", "notifications.envoy.mailbox.hold.barrier",
	}, pinned.PublishDeny)
	built, err := natsgrant.Edge(machine, []string{"PRIV"})
	require.NoError(t, err)
	require.Equal(t, pinned.PublishDeny, built.PublishDeny)
	require.Equal(t, pinned.PublishDeny, natsgrant.FamilyDeny(built, natsgrant.FamilyGrantNone).PublishDeny)
	requireEarlyFamilyDenies(t, "Edge", built, earlyFamilyBuilder(t, "Edge"))
	require.Equal(t, []string{"notifications.envoy.resume.>"}, natsgrant.Dispatch(machine, storeWords).PublishDeny, "a pin rule compares the builder's own list")

	grants, err := natsgrant.Grants("ses_a", []string{machine}, []string{"FIXTURE"}, storeWords, jetStreamWord, tableDaemonAccount)
	require.NoError(t, err)
	for label, grant := range grants {
		name := earlyFamilyName(label)
		exported := earlyFamilyBuilder(t, name)
		if _, listener := listeners[name]; listener || slices.Contains([]string{"Host", "Edge", "kind:role-storage", "kind:role-move", "kind:catchup-store", "kind:session-move"}, name) {
			requireEarlyFamilyDenies(t, name, grant, exported)
			continue
		}
		require.Equal(t, grant.PublishDeny, exported.PublishDeny, "%s takes no row", name)
		require.Equal(t, grant.SubscribeDeny, exported.SubscribeDeny, "%s takes no row", name)
		require.Equal(t, grant, natsgrant.FamilyDeny(grant, natsgrant.FamilyGrantNone), "%s", name)
	}
}

func requireEarlyFamilyDenies(t *testing.T, name string, built, denied natsgrant.Permissions) {
	t.Helper()
	require.True(t, slices.Equal(built.PublishDeny, denied.PublishDeny[:len(built.PublishDeny)]), "%s keeps its own denies: %q", name, denied.PublishDeny)
	added := make(map[string]bool)
	for _, row := range earlyFamilyRows() {
		count := 0
		for _, deny := range denied.PublishDeny {
			if deny == row.deny {
				count++
			}
		}
		want := 1
		covered := slices.ContainsFunc(slices.Concat(built.PublishDeny, slices.Collect(maps.Keys(added))), func(deny string) bool {
			return natsserver.SubjectMatchesFilter(row.deny, deny)
		})
		reached := slices.ContainsFunc(built.Publish, func(allow string) bool { return natsserver.SubjectsCollide(allow, row.deny) })
		if slices.Contains(row.writers, name) || covered || !reached {
			want = 0
		}
		if slices.Contains(built.PublishDeny, row.deny) {
			want = 1
		}
		t.Run(name+"/"+row.capture, func(t *testing.T) {
			require.Equal(t, want, count, "%s's deny of %s", name, row.deny)
		})
		if want == 1 && !slices.Contains(built.PublishDeny, row.deny) {
			added[row.deny] = true
		}
	}
	require.Len(t, denied.PublishDeny, len(built.PublishDeny)+len(added), "%s", name)
	unheard := slices.Clone(built.SubscribeDeny)
	if slices.Contains(built.Subscribe, "notifications.>") {
		unheard = append(unheard, "notifications.envoy.list.>")
	}
	require.Equal(t, unheard, denied.SubscribeDeny, "%s", name)
}

func sortedFamilies() []natsgrant.ProtectedFamily {
	families := natsgrant.ProtectedFamilies()
	for index := range families {
		families[index].Writers = slices.Sorted(slices.Values(families[index].Writers))
	}
	return families
}

func TestEarlyFamilyExports(t *testing.T) {
	var want []natsgrant.ProtectedFamily
	for _, row := range earlyFamilyRows() {
		level, known := natslevel.FirstDeny(row.deny)
		require.True(t, known, "no level denies %s", row.deny)
		want = append(want, natsgrant.ProtectedFamily{Capture: row.capture, Writers: slices.Sorted(slices.Values(row.writers)), Level: level})
	}
	families := sortedFamilies()
	require.Equal(t, want, families)
	natsgrant.ProtectedFamilies()[0].Writers[0] = "changed"
	require.Equal(t, want, sortedFamilies(), "each call returns lists of its own")

	builders := natsgrant.Builders()
	var names []string
	for _, builder := range builders {
		names = append(names, builder.Name)
	}
	require.Equal(t, []string{
		"AuditDrill", "AuditDrillControl", "AuditRead",
		"CaptureRead", "CatchupAnswer", "ClickHouse", "ConnectionCut", "ConsumerAge", "ConsumerDrill", "ControllerCutoverOperator", "Daemon",
		"Dispatch", "DispatchListener", "Edge", "FanoutAnswer",
		"HeldAPI(JSRead)", "HeldAPI(Measure)", "HeldAPI(StepDown)", "HeldClientsOperator", "HeldDaemon", "HeldSession", "HoldCensus", "HoldProbe", "Host",
		"IntakeReceiver", "JSRead", "Listener", "ListenerHost", "Measure", "NativeSession", "OSSVFind", "OSSVFindConsumers",
		"Operator(held)", "Operator(prepare)", "Operator(released)", "OperatorHeldIn", "OperatorReleasedIn", "Program", "ProofFrontier",
		"RoleDispatch", "RoleDispatchListener", "RoleListener", "RoleMoveCensus", "RolePassListener", "RoleService", "RoleSession", "Session", "SessionPattern", "SessionWatch",
		"StepDown", "Topology", "WakeAdvisories", "WebhookListener", "WebhookListenerHost", "WithFlowControlDeny(HoldProbe)", "WithRoleLeaseKeyDeny(HoldProbe)",
		"WithinProjects(Daemon)", "kind:broker-wake", "kind:catchup-store", "kind:fanout", "kind:role-move", "kind:role-storage", "kind:session-move",
	}, names)
	for _, row := range earlyFamilyRows() {
		for _, builder := range builders {
			if !slices.Contains(row.writers, builder.Name) {
				require.True(t, natsgrant.PassesFamily(builder.Grant, row.capture), "%s reaches %s", builder.Name, row.capture)
			}
		}
	}

	for _, builder := range builders {
		hears := len(builder.Grant.Subscribe) == 0 || slices.ContainsFunc(builder.Grant.Subscribe, func(entry string) bool {
			return natsgrant.SubjectsOverlap(strings.Fields(entry)[0], "notifications.envoy.list.>")
		})
		if hears {
			require.Contains(t, builder.Grant.SubscribeDeny, "notifications.envoy.list.>", "%s hears a session's list", builder.Name)
		}
	}

	require.ElementsMatch(t, earlyFamilyCaptures(), natsgrant.DeniedFamilies(natsgrant.ProtectedFamilies(), builders))
	for _, narrow := range []struct {
		deny, narrower string
		open           []string
	}{
		{"notifications.envoy.ownerwake.>", "notifications.envoy.ownerwake.*", []string{"notifications.envoy.ownerwake.>"}},
		{"notifications.envoy.mailbox.>", "notifications.envoy.mailbox.role.>", []string{
			"notifications.envoy.mailbox.>", "notifications.envoy.mailbox.session.>", "notifications.envoy.mailbox.fence.>", "notifications.envoy.mailbox.hold.barrier",
		}},
		{"notifications.envoy.notice.>", "notifications.envoy.notice._.*", []string{"notifications.envoy.notice.>"}},
	} {
		wantDenied := slices.DeleteFunc(earlyFamilyCaptures(), func(capture string) bool { return slices.Contains(narrow.open, capture) })
		require.ElementsMatch(t, wantDenied, natsgrant.DeniedFamilies(natsgrant.ProtectedFamilies(), narrowedBuilders(narrow.deny, narrow.narrower)))
	}

	for _, row := range []struct {
		name, capture string
		allow, deny   []string
		passes        bool
	}{
		{"no allow of the capture", "a.b.>", []string{"a.c.>"}, nil, true},
		{"the capture allowed", "a.b.>", []string{"a.>"}, nil, false},
		{"an empty allow admits every subject", "a.b.>", nil, nil, false},
		{"an empty allow under a covering deny", "a.b.>", nil, []string{"a.>"}, true},
		{"a literal allow inside a wildcard capture", "a.*.c", []string{"a.b.c"}, nil, false},
		{"a longer deny than the capture", "a.b", []string{"a.>"}, []string{"a.b.>"}, false},
		{"a deny one token too short", "a.b.>", []string{"a.>"}, []string{"a.b.*"}, false},
		{"two denies that cover together", "a.b.>", []string{"a.>"}, []string{"a.b.*", "a.b.*.>"}, true},
		{"two denies that leave a hole", "a.b.>", []string{"a.>"}, []string{"a.b.*", "a.b.c.>"}, false},
		{"a deny of one literal of a wildcard token", "a.*", []string{"a.*"}, []string{"a.b"}, false},
	} {
		grant := natsgrant.Permissions{Publish: row.allow, PublishDeny: row.deny}
		require.Equal(t, row.passes, natsgrant.PassesFamily(grant, row.capture), row.name)
	}
}

func TestNoDenyOfAProtectedConsumerMeetsAFamily(t *testing.T) {
	t.Parallel()
	const jetStream = "$JS."
	consumers := natsgrant.LevelExample().Deny(natsgrant.Permissions{}, natsgrant.ConsumerOwner{}).PublishDeny
	require.NotEmpty(t, consumers)
	for _, consumer := range consumers {
		require.True(t, strings.HasPrefix(consumer, jetStream), "the protected consumer's %s lies outside %s, so each sign-in compares every deny of that form with every family", consumer, jetStream)
	}
	for _, family := range natsgrant.FamilyDenies() {
		require.False(t, natsgrant.SubjectsOverlap(family, jetStream+">"), "the family %s meets %s, whose denies FamilyDeny does not read", family, jetStream)
	}
}

func TestAProtectedConsumerAddsNoComparisonForEachFamily(t *testing.T) {
	t.Parallel()
	const machine = "example-hub"
	inventory := func(projects int) *natsgrant.ProtectedConsumers {
		keys := make([]string, projects)
		for index := range keys {
			keys[index] = fmt.Sprintf("P%d", index)
		}
		protected, err := natsgrant.NewProtectedConsumers(keys, []string{machine})
		require.NoError(t, err)
		return protected
	}
	few, many := inventory(1), inventory(24)
	edge, err := natsgrant.Edge(machine, []string{"P0"})
	require.NoError(t, err)
	for _, row := range []struct {
		name   string
		grant  natsgrant.Permissions
		owner  natsgrant.ConsumerOwner
		family natsgrant.FamilyGrant
	}{
		{"listener", natsgrant.Listener(machine, storeWords), natsgrant.SessionListenerOwner(machine), natsgrant.FamilyGrantListener},
		{"edge", edge, natsgrant.ListenerPairOwner(machine), natsgrant.FamilyGrantEdge},
	} {
		small, large := few.Deny(row.grant, row.owner), many.Deny(row.grant, row.owner)
		added := len(large.PublishDeny) - len(small.PublishDeny)
		require.Greater(t, added, 100, "%s: the larger inventory adds too few denies to show their cost", row.name)
		before := natsgrant.FamilyDenyComparisons(small, row.family)
		require.Positive(t, before, "%s", row.name)
		require.Equal(t, before, natsgrant.FamilyDenyComparisons(large, row.family), "%s: the comparisons with %d further denies", row.name, added)
	}
}

//nolint:paralleltest // testing.AllocsPerRun counts the allocations of the whole process.
func TestASignInDoesNotBuildTheFamiliesAgain(t *testing.T) {
	reachesNoFamily := natsgrant.Permissions{Publish: []string{"_INBOX.reply"}}
	require.LessOrEqual(t, testing.AllocsPerRun(20, func() { natsgrant.FamilyDeny(reachesNoFamily, natsgrant.FamilyGrantListener) }), 4.0)
}

func TestAnAllowOfAnyFirstTokenIsDeniedEachFamily(t *testing.T) {
	t.Parallel()
	denies := natsgrant.FamilyDeny(natsgrant.Permissions{}, natsgrant.FamilyGrantListener).PublishDeny
	require.NotEmpty(t, denies)
	for _, allow := range []string{">", "*.>"} {
		require.Equal(t, denies, natsgrant.FamilyDeny(natsgrant.Permissions{Publish: []string{allow}}, natsgrant.FamilyGrantListener).PublishDeny, "allow %s", allow)
	}
}

func TestAStandingDenyOfAnyFirstTokenIsNotAddedAgain(t *testing.T) {
	t.Parallel()
	owners := natsgrant.Permissions{Publish: []string{"notifications.envoy.ownerwake.>"}}
	require.Equal(t, []string{"notifications.envoy.ownerwake.>"}, natsgrant.FamilyDeny(owners, natsgrant.FamilyGrantListener).PublishDeny)
	for _, standing := range []string{">", "*.>", "*.envoy.ownerwake.>"} {
		owners.PublishDeny = []string{standing}
		require.Equal(t, []string{standing}, natsgrant.FamilyDeny(owners, natsgrant.FamilyGrantListener).PublishDeny)
	}
}

func TestALoginThatPublishesOnNoFamilyDoesNotHearTheLists(t *testing.T) {
	t.Parallel()
	hears := natsgrant.Permissions{Publish: []string{"_INBOX.reply"}, Subscribe: []string{"notifications.>"}}
	denied := natsgrant.FamilyDeny(hears, natsgrant.FamilyGrantListener)
	require.Empty(t, denied.PublishDeny)
	require.Equal(t, []string{"notifications.envoy.list.>"}, denied.SubscribeDeny)
}

func TestEarlyFamilyDenyWritesInNoListOfItsCaller(t *testing.T) {
	t.Parallel()
	publish, subscribe := append(make([]string, 0, 64), "a.>", "unread"), append(make([]string, 0, 64), "b.>", "unread")
	grant := natsgrant.Permissions{Subscribe: []string{"notifications.>"}, PublishDeny: publish[:1], SubscribeDeny: subscribe[:1]}
	denied := natsgrant.FamilyDeny(grant, natsgrant.FamilyGrantHost)
	require.Greater(t, len(denied.PublishDeny), 1)
	require.Greater(t, len(denied.SubscribeDeny), 1)
	require.Equal(t, []string{"a.>", "unread"}, publish)
	require.Equal(t, []string{"b.>", "unread"}, subscribe)
}

func TestOnlyTheCutoverOperatorMayAskForAProjectionInstall(t *testing.T) {
	const family = bus.ControllerProjectionOperatorPrefix + "*"
	require.Equal(t, "envoy.dispatch.controller-projection.*", family)
	writers := 0
	for _, builder := range natsgrant.Builders() {
		if builder.Name == "ControllerCutoverOperator" {
			writers++
			require.False(t, natsgrant.PassesFamily(builder.Grant, family), "the cutover operator cannot ask a worker")
			require.Equal(t, []string{bus.ControllerProjectionReplyPrefix + "*"}, builder.Grant.Subscribe)
			continue
		}
		require.True(t, natsgrant.PassesFamily(builder.Grant, family), "%s may ask a worker for a projection install", builder.Name)
	}
	require.Equal(t, 1, writers, "Builders() holds no ControllerCutoverOperator")
	entry, err := natsgrant.ListenerEntry(natsgrant.KindDispatch, "m", storeWords, true, nil)
	require.NoError(t, err)
	for name, grant := range map[string]natsgrant.Permissions{"DispatchStaged": natsgrant.DispatchStaged(), "the dispatch entry": entry} {
		require.True(t, natsgrant.PassesFamily(grant, family), "%s may ask a worker for a projection install", name)
		require.Contains(t, grant.Subscribe, family, "%s hears no request of the cutover operator", name)
		require.Contains(t, grant.Publish, bus.ControllerProjectionReplyPrefix+"*", "%s cannot answer the cutover operator", name)
	}
	dispatch := natsgrant.Dispatch("m", storeWords)
	require.NotContains(t, dispatch.Subscribe, family, "dispatch-grant.json changes")
	require.NotContains(t, dispatch.Publish, bus.ControllerProjectionReplyPrefix+"*", "dispatch-grant.json changes")
}
