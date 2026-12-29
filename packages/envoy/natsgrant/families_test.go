package natsgrant_test

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslevel"
)

type earlyFamilyRow struct {
	capture, deny string
	hostOnly      bool
	writers       []string
}

func earlyFamilyRows() []earlyFamilyRow {
	listeners := []string{"Listener", "ListenerHost", "WebhookListener", "WebhookListenerHost", "Dispatch"}
	statics := []string{"static:gke", "static:envoy-hub", "static:dispatch", "static:dispatch-stg"}
	writers := func(first []string, last ...string) []string { return slices.Concat(first, listeners, last, statics) }
	return []earlyFamilyRow{
		{"notifications.envoy.mailbox.>", "notifications.envoy.mailbox.>", false, []string{"kind:role-storage", "kind:fanout", "Operator(held)", "OperatorHeldIn", "kind:role-move"}},
		{"notifications.envoy.agentinput.cut", "notifications.envoy.agentinput.cut", false, []string{"Operator(held)", "OperatorHeldIn"}},
		{"notifications.envoy.context.>", "notifications.envoy.context.>", false, nil},
		{"notifications.envoy.retire.*", "notifications.envoy.retire.>", false, []string{"kind:fanout"}},
		{"notifications.envoy.list.*", "notifications.envoy.list.>", false, []string{"kind:catchup-store"}},
		{"notifications.envoy.fanout.owner.>", "notifications.envoy.fanout.>", false, []string{"kind:fanout"}},
		{"notifications.envoy.authority.>", "notifications.envoy.authority.>", false, []string{"kind:fanout"}},
		{"notifications.envoy.deadletter.*.*", "notifications.envoy.deadletter.*.*", false, []string{"kind:catchup-store"}},
		{"notifications.envoy.deadletter.r.*.*", "notifications.envoy.deadletter.r.*.*", false, nil},
		{"notifications.envoy.catchup.visibility", "notifications.envoy.catchup.visibility", false, []string{"kind:catchup-store"}},
		{"notifications.envoy.catchup.witness", "notifications.envoy.catchup.witness", false, []string{"kind:catchup-store"}},
		{"notifications.envoy.hold.barrier", "notifications.envoy.hold.barrier", false, []string{"Operator(held)", "OperatorHeldIn"}},
		{"notifications.envoy.brokerwake.>", "notifications.envoy.brokerwake.>", false, []string{"kind:broker-wake"}},
		{"notifications.envoy.mark.owner.>", "notifications.envoy.mark.owner.>", false, nil},
		{"notifications.envoy.mark.*.*", "notifications.envoy.mark.*.*", false, nil},
		{"notifications.envoy.ownerwake.>", "notifications.envoy.ownerwake.>", false, nil},
		{"notifications.envoy.control.>", "notifications.envoy.control.>", false, []string{"kind:catchup-store", "kind:fanout"}},
		{"notifications.envoy.kept.session.>", "notifications.envoy.kept.session.>", false, nil},
		{"notifications.envoy.kept.daemon.>", "notifications.envoy.kept.daemon.>", false, []string{"kind:role-storage"}},
		{"notifications.envoy.kept.fence.>", "notifications.envoy.kept.fence.>", true, writers(nil)},
		{"notifications.envoy.kept.cursor.>", "notifications.envoy.kept.cursor.>", true, writers(nil, "kind:role-move")},
		{"notifications.envoy.kept.for.*.cursor.>", "notifications.envoy.kept.for.*.cursor.>", true, writers(nil, "kind:role-move")},
		{"notifications.envoy.notice.>", "notifications.envoy.notice.>", true, writers([]string{"kind:catchup-store", "kind:role-storage"})},
		{"notifications.legion.*.wake", "notifications.legion.*.wake", true, writers(nil, "kind:fanout", "kind:role-storage")},
		{"private.*.notifications.legion.*.wake", "private.*.notifications.legion.*.wake", true, writers(nil, "kind:fanout", "kind:role-storage")},
		{"notifications.legion.*.input.v1.>", "notifications.legion.*.input.v1.>", false, []string{"WithinProjects(Daemon)"}},
		{"notifications.envoy.github_rate.>", "notifications.envoy.github_rate.>", false, []string{"Daemon", "WithinProjects(Daemon)", "Dispatch", "static:legion-daemon", "static:dispatch", "static:dispatch-stg"}},
		{"notifications.envoy.refused_message_end.*", "notifications.envoy.refused_message_end.>", true, []string{"Edge", "Listener", "ListenerHost", "WebhookListener", "WebhookListenerHost", "static:gke", "static:envoy-hub"}},
		{"notifications.envoy.mailbox.session.>", "notifications.envoy.mailbox.session.>", false, []string{"kind:fanout"}},
		{"notifications.envoy.mailbox.role.>", "notifications.envoy.mailbox.role.>", false, []string{"kind:role-storage", "kind:role-move"}},
		{"$KV.envoy_presence.>", "$KV.envoy_presence.>", true, []string{"kind:catchup-store", "Operator(held)", "OperatorHeldIn", "Edge", "Listener", "ListenerHost", "WebhookListener", "WebhookListenerHost", "static:gke", "static:envoy-hub"}},
		{"$KV.envoy_session_records.>", "$KV.envoy_session_records.>", false, []string{"kind:catchup-store", "Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_fanout.>", "$KV.envoy_fanout.>", false, []string{"kind:fanout", "Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_fanout_liveness.>", "$KV.envoy_fanout_liveness.>", false, []string{"kind:fanout", "Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_role_leases.>", "$KV.envoy_role_leases.>", false, []string{"kind:role-storage", "kind:role-move", "Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_role_succession.>", "$KV.envoy_role_succession.>", false, []string{"kind:role-storage", "kind:role-move", "Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_role_outcomes.>", "$KV.envoy_role_outcomes.>", false, []string{"kind:role-storage", "kind:role-move", "Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_role_groups.>", "$KV.envoy_role_groups.>", false, []string{"kind:role-storage", "kind:role-move", "Topology", "Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_role_groups_copy.>", "$KV.envoy_role_groups_copy.>", false, []string{"kind:role-storage", "kind:role-move", "Topology", "Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_role_groups.proof.pod_logins", "$KV.envoy_role_groups.proof.pod_logins", false, []string{"kind:role-move", "Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_transfers.>", "$KV.envoy_transfers.>", false, []string{"kind:session-move", "Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_private_projects.>", "$KV.envoy_private_projects.>", false, []string{"Dispatch", "Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_privacy_answer.>", "$KV.envoy_privacy_answer.>", false, []string{"Dispatch", "Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_access_list.>", "$KV.envoy_access_list.>", false, []string{"Dispatch", "Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_session_marks.>", "$KV.envoy_session_marks.>", false, []string{"kind:owner", "kind:fanout", "kind:end-tool", "Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_interests.hold.barrier", "$KV.envoy_interests.hold.barrier", false, []string{"Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_interests.hold.barrier.*", "$KV.envoy_interests.hold.barrier.*", false, []string{"Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_roles.hold.barrier", "$KV.envoy_roles.hold.barrier", false, []string{"Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_roles.hold.barrier.*", "$KV.envoy_roles.hold.barrier.*", false, []string{"Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_sessions.hold.barrier", "$KV.envoy_sessions.hold.barrier", false, []string{"Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_sessions.hold.barrier.*", "$KV.envoy_sessions.hold.barrier.*", false, []string{"Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_known_sessions.hold.barrier", "$KV.envoy_known_sessions.hold.barrier", false, []string{"Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_known_sessions.hold.barrier.*", "$KV.envoy_known_sessions.hold.barrier.*", false, []string{"Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_ci_state.hold.barrier", "$KV.envoy_ci_state.hold.barrier", false, []string{"Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_ci_state.hold.barrier.*", "$KV.envoy_ci_state.hold.barrier.*", false, []string{"Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_session_consumers.hold.barrier", "$KV.envoy_session_consumers.hold.barrier", false, []string{"Operator(held)", "OperatorHeldIn"}},
		{"$KV.envoy_session_consumers.hold.barrier.*", "$KV.envoy_session_consumers.hold.barrier.*", false, []string{"Operator(held)", "OperatorHeldIn"}},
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
	name, arguments, _ := strings.Cut(label, "(")
	switch name {
	case "WithinProjects":
		return "WithinProjects(Daemon)"
	case "DaemonGenerationGrant":
		connection := arguments[strings.LastIndex(arguments, " ")+1:]
		return name + "(" + strings.TrimSuffix(connection, "/"+tableGeneration+")") + ")"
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
		"Listener":            natsgrant.Listener(machine),
		"ListenerHost":        natsgrant.ListenerHost(machine),
		"WebhookListener":     natsgrant.WebhookListener(machine),
		"WebhookListenerHost": natsgrant.WebhookListenerHost(machine),
		"Dispatch":            natsgrant.Dispatch(machine),
	}
	host := natsgrant.Host(machine)
	for name, built := range listeners {
		class := natsgrant.FamilyGrantListener
		if name == "Dispatch" {
			class = natsgrant.FamilyGrantDispatch
		}
		requireEarlyFamilyDenies(t, name, built, natsgrant.FamilyDeny(built, class), false)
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
	requireEarlyFamilyDenies(t, "Edge", built, earlyFamilyBuilder(t, "Edge"), false)
	require.Equal(t, []string{"notifications.envoy.resume.>"}, natsgrant.Dispatch(machine).PublishDeny, "a pin rule compares the builder's own list")

	grants, err := natsgrant.Grants("ses_a", []string{machine}, []string{"FIXTURE"}, tableDaemonAccount, tableGeneration)
	require.NoError(t, err)
	for label, grant := range grants {
		name := earlyFamilyName(label)
		exported := earlyFamilyBuilder(t, name)
		if _, listener := listeners[name]; listener || name == "Host" || name == "Edge" {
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
	added := 0
	for _, row := range earlyFamilyRows() {
		count := 0
		for _, deny := range denied.PublishDeny {
			if deny == row.deny {
				count++
			}
		}
		want := 1
		if slices.Contains(row.writers, name) {
			want = 0
		}
		if slices.Contains(built.PublishDeny, row.deny) {
			want = 1
		}
		t.Run(name+"/"+row.capture, func(t *testing.T) {
			require.Equal(t, want, count, "%s's deny of %s", name, row.deny)
		})
		if want == 1 && !slices.Contains(built.PublishDeny, row.deny) {
			added++
		}
	}
	require.Len(t, denied.PublishDeny, len(built.PublishDeny)+added, "%s", name)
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
		"CaptureRead", "ClickHouse", "ConsumerAge", "ConsumerDrill", "Daemon",
		"DaemonGenerationGrant(legion-go-FIXTURE-dispatch)", "DaemonGenerationGrant(legion-go-FIXTURE-github)",
		"DaemonGenerationGrant(legion-go-FIXTURE-kept)",
		"DaemonGenerationGrant(legion-go-FIXTURE-private-dispatch)", "DaemonGenerationGrant(legion-go-FIXTURE-private-project)",
		"DaemonGenerationGrant(legion-go-FIXTURE-private-wake)", "DaemonGenerationGrant(legion-go-FIXTURE-project)",
		"DaemonGenerationGrant(legion-go-FIXTURE-project-access)", "DaemonGenerationGrant(legion-go-FIXTURE-wake)",
		"DaemonGenerationGrant(legion-go-FIXTURE-wake-project)", "DaemonGenerationGrant(legion-go-fixture-answers)",
		"Dispatch", "Edge",
		"HeldAPI(JSRead)", "HeldAPI(Measure)", "HeldAPI(StepDown)", "HeldDaemon", "HeldSession", "HoldCensus", "HoldProbe", "Host",
		"IntakeReceiver", "JSRead", "Listener", "ListenerHost", "Measure", "OSSVFind", "OSSVFindConsumers",
		"Operator(held)", "Operator(prepare)", "Operator(released)", "OperatorHeldIn", "ProofFrontier", "Session", "SessionPattern",
		"StepDown", "Topology", "WebhookListener", "WebhookListenerHost", "WithFlowControlDeny(HoldProbe)", "WithRoleLeaseKeyDeny(HoldProbe)",
		"WithinProjects(Daemon)",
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
			return natsgrant.SubjectsOverlap(strings.Fields(entry)[0], "notifications.envoy.list.*")
		})
		if hears {
			require.Contains(t, builder.Grant.SubscribeDeny, "notifications.envoy.list.>", "%s hears a session's list", builder.Name)
		}
	}

	require.ElementsMatch(t, earlyFamilyCaptures(), natsgrant.DeniedFamilies(natsgrant.ProtectedFamilies(), builders))
	for _, narrow := range []struct{ deny, narrower string }{
		{"notifications.envoy.ownerwake.>", "notifications.envoy.ownerwake.*"},
		{"notifications.envoy.mailbox.>", "notifications.envoy.mailbox.role.>"},
		{"notifications.envoy.notice.>", "notifications.envoy.notice._.*"},
	} {
		wantDenied := slices.DeleteFunc(earlyFamilyCaptures(), func(capture string) bool { return capture == narrow.deny })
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

	grants, err := natsgrant.Grants("ses_a", []string{"m"}, []string{"PRIV"}, tableDaemonAccount, tableGeneration)
	require.NoError(t, err)
	listed := make(map[string]bool)
	for label := range grants {
		name, _, _ := strings.Cut(label, "(")
		listed[name] = true
	}
	functions := exportedGrantFunctions(t, ".")
	require.NotEmpty(t, functions, "the read of the package's sources found no grant function")
	for _, function := range functions {
		require.True(t, listed[function], "natsgrant.%s builds a grant that natsgrant.Grants leaves out", function)
	}
}

func exportedGrantFunctions(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	require.NoError(t, err)
	var functions []string
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
		require.NoError(t, err)
		for _, declaration := range parsed.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Recv != nil || !function.Name.IsExported() || function.Type.Results == nil || !isPermissions(function.Type.Results.List[0].Type) {
				continue
			}
			if !slices.ContainsFunc(function.Type.Params.List, func(field *ast.Field) bool { return isPermissions(field.Type) }) {
				functions = append(functions, function.Name.Name)
			}
		}
	}
	return functions
}

func isPermissions(expression ast.Expr) bool {
	name, ok := expression.(*ast.Ident)
	return ok && name.Name == "Permissions"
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
