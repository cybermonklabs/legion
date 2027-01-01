package natsgrant_test

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslevel"
)

type earlyFamilyRow struct {
	capture, deny       string
	hostOnly, unreached bool
	writers             []string
}

func earlyFamilyRows() []earlyFamilyRow {
	listeners := []string{"Listener", "ListenerHost", "WebhookListener", "WebhookListenerHost", "Dispatch", "DispatchListener"}
	statics := []string{"static:gke", "static:envoy-hub", "static:dispatch", "static:dispatch-stg"}
	const storage = "kind:role-storage"
	held := []string{"Operator(held)", "OperatorHeldIn"}
	const mailboxes = "notifications.envoy.mailbox.>"
	row := func(capture, deny string, writers ...string) earlyFamilyRow {
		return earlyFamilyRow{capture: capture, deny: deny, writers: writers}
	}
	same := func(pattern string, writers ...string) earlyFamilyRow { return row(pattern, pattern, writers...) }
	written := func(pattern string, first, last []string) earlyFamilyRow {
		return earlyFamilyRow{capture: pattern, deny: pattern, hostOnly: true, writers: slices.Concat(first, listeners, last, statics)}
	}
	unpublished := func(pattern string, first []string) earlyFamilyRow {
		row := written(pattern, first, nil)
		row.unreached = true
		return row
	}
	bucket := func(pattern string, writers ...string) earlyFamilyRow {
		return earlyFamilyRow{capture: pattern, deny: pattern, unreached: true, writers: writers}
	}
	return []earlyFamilyRow{
		same(mailboxes, slices.Concat([]string{storage, "kind:fanout"}, held)...),
		row("notifications.envoy.mailbox.session.>", mailboxes, "kind:fanout"),
		row("notifications.envoy.mailbox.fence.>", mailboxes, "kind:fanout"),
		row("notifications.envoy.mailbox.hold.barrier", mailboxes, held...),
		row("notifications.envoy.mailbox.role.>", mailboxes, slices.Concat([]string{storage}, held)...),
		row("notifications.envoy.mailbox.role.hold.barrier", mailboxes, held...),
		same("notifications.envoy.agentinput.cut", held...),
		same("notifications.envoy.context.>"),
		row("notifications.envoy.retire.*", "notifications.envoy.retire.>", "kind:fanout"),
		same("notifications.envoy.list.>", "kind:catchup-store"),
		row("notifications.envoy.fanout.owner.>", "notifications.envoy.fanout.>", "kind:fanout"),
		same("notifications.envoy.authority.>", "kind:fanout"),
		same("notifications.envoy.deadletter.*.*", "kind:catchup-store"),
		same("notifications.envoy.deadletter.r.*.*"),
		same("notifications.envoy.catchup.visibility", "kind:catchup-store"),
		same("notifications.envoy.catchup.witness", "kind:catchup-store"),
		same("notifications.envoy.hold.barrier", held...),
		same("notifications.envoy.brokerwake.>", "kind:broker-wake"),
		same("notifications.envoy.mark.owner.>"),
		same("notifications.envoy.mark.*.*"),
		same("notifications.envoy.ownerwake.>"),
		same("notifications.envoy.control.>", "kind:catchup-store", "kind:fanout"),
		same("notifications.envoy.kept.session.>"),
		same("notifications.envoy.kept.daemon.>", storage),
		written("notifications.envoy.kept.fence.>", nil, nil),
		written("notifications.envoy.notice.>", []string{"kind:catchup-store", storage}, nil),
		unpublished("envoy.dispatch.marked-expiry.v1", nil),
		unpublished("envoy.controller-feed.receipt.>", nil),
		written("notifications.envoy.kept.delivery-permit.*", nil, nil),
		written("notifications.envoy.kept.delivery-duplicate.*", nil, nil),
		unpublished("envoy.dispatch.controller-delivery.*", nil),
		unpublished("envoy.dispatch.controller-delivery-reply.*", nil),
		unpublished("envoy.dispatch.edge-controller-claim.*.*", []string{"Edge"}),
		unpublished("envoy.dispatch.edge-controller-claim-reply.>", nil),
		unpublished("envoy.controller-feed.intake.*.*", []string{"Edge"}),
		unpublished("envoy.controller-feed.intake-answers.>", nil),
		{capture: "envoy.dispatch.controller-projection.*", deny: "envoy.dispatch.controller-projection.*", unreached: true, writers: []string{"ControllerCutoverOperator"}},
		written("notifications.legion.*.wake", nil, []string{"kind:fanout", storage}),
		written("private.*.notifications.legion.*.wake", nil, []string{"kind:fanout", storage}),
		bucket("$KV.envoy_role_leases.>", slices.Concat([]string{storage}, held)...),
		bucket("$KV.envoy_role_succession.>", storage),
		bucket("$KV.envoy_role_groups.>", storage),
		bucket("$KV.envoy_role_outcomes.>", storage),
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
	case "CatchupStore":
		return "kind:catchup-store"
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
		requireEarlyFamilyDenies(t, name, built, natsgrant.FamilyDeny(built, natsgrant.FamilyGrantListener), false)
	}
	requireEarlyFamilyDenies(t, "Host", host, natsgrant.FamilyDeny(host, natsgrant.FamilyGrantHost), true)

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
	require.Equal(t, pinned.PublishDeny, earlyFamilyBuilder(t, "Edge").PublishDeny)
	require.Equal(t, []string{"notifications.envoy.resume.>"}, natsgrant.Dispatch(machine, storeWords).PublishDeny, "a pin rule compares the builder's own list")

	grants, err := natsgrant.Grants("ses_a", []string{machine}, []string{"FIXTURE"}, storeWords, tableDaemonAccount)
	require.NoError(t, err)
	for label, grant := range grants {
		name := earlyFamilyName(label)
		exported := earlyFamilyBuilder(t, name)
		if _, listener := listeners[name]; listener || name == "Host" {
			requireEarlyFamilyDenies(t, name, grant, exported, name == "Host")
			continue
		}
		require.Equal(t, grant.PublishDeny, exported.PublishDeny, "%s takes no row", name)
		require.Equal(t, grant.SubscribeDeny, exported.SubscribeDeny, "%s takes no row", name)
		require.Equal(t, grant, natsgrant.FamilyDeny(grant, natsgrant.FamilyGrantNone), "%s", name)
	}
}

func requireEarlyFamilyDenies(t *testing.T, name string, built, denied natsgrant.Permissions, host bool) {
	t.Helper()
	require.Equal(t, built.PublishDeny, denied.PublishDeny[:len(built.PublishDeny)], "%s keeps its own denies", name)
	added := make(map[string]bool)
	for _, row := range earlyFamilyRows() {
		count := 0
		for _, deny := range denied.PublishDeny {
			if deny == row.deny {
				count++
			}
		}
		want := 1
		if row.hostOnly && !host || row.unreached {
			want = 0
		}
		require.Equal(t, want, count, "%s's deny of %s", name, row.deny)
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

func TestEarlyFamilyExports(t *testing.T) {
	var want []natsgrant.ProtectedFamily
	for _, row := range earlyFamilyRows() {
		level, known := natslevel.FirstDeny(row.deny)
		require.True(t, known, "no level denies %s", row.deny)
		want = append(want, natsgrant.ProtectedFamily{Capture: row.capture, Writers: row.writers, Level: level})
	}
	families := natsgrant.ProtectedFamilies()
	require.Equal(t, want, families)
	families[0].Writers[0] = "changed"
	require.Equal(t, want, natsgrant.ProtectedFamilies(), "each call returns lists of its own")

	builders := natsgrant.Builders()
	var names []string
	for _, builder := range builders {
		names = append(names, builder.Name)
	}
	require.Equal(t, []string{
		"AuditDrill", "AuditDrillControl", "AuditRead",
		"CaptureRead", "CatchupAnswer", "ClickHouse", "ConnectionCut", "ConsumerAge", "ConsumerDrill", "ControllerCutoverOperator", "Daemon",
		"Dispatch", "DispatchListener", "Edge",
		"HeldAPI(JSRead)", "HeldAPI(Measure)", "HeldAPI(StepDown)", "HeldClientsOperator", "HeldDaemon", "HeldSession", "HoldCensus", "HoldProbe", "Host",
		"IntakeReceiver", "JSRead", "Listener", "ListenerHost", "Measure", "NativeSession", "OSSVFind", "OSSVFindConsumers",
		"Operator(held)", "Operator(prepare)", "Operator(released)", "OperatorHeldIn", "ProofFrontier",
		"RoleDispatch", "RoleListener", "RolePassListener", "RoleService", "RoleSession", "Session", "SessionMove", "SessionPattern",
		"StepDown", "Topology", "WebhookListener", "WebhookListenerHost", "WithFlowControlDeny(HoldProbe)", "WithRoleLeaseKeyDeny(HoldProbe)",
		"WithinProjects(Daemon)", "kind:broker-wake", "kind:catchup-store", "kind:role-storage",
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

func TestEarlyFamilyDenyWritesInNoListOfItsCaller(t *testing.T) {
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
	builders := natsgrant.Builders()
	writers := 0
	for _, builder := range builders {
		if builder.Name == "ControllerCutoverOperator" {
			writers++
			require.False(t, natsgrant.PassesFamily(builder.Grant, family), "the cutover operator cannot ask a worker")
			require.Equal(t, []string{bus.ControllerProjectionReplyPrefix + "*"}, builder.Grant.Subscribe)
			continue
		}
		require.True(t, natsgrant.PassesFamily(builder.Grant, family), "%s may ask a worker for a projection install", builder.Name)
	}
	require.Equal(t, 1, writers, "Builders() holds no ControllerCutoverOperator")
	dispatch := natsgrant.Dispatch("m", storeWords)
	require.Contains(t, dispatch.Subscribe, family)
	require.Contains(t, dispatch.Publish, bus.ControllerProjectionReplyPrefix+"*")
}
