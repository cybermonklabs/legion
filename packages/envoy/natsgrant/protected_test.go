package natsgrant_test

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
)

type protectedTestName struct {
	name, family, key string
	generation        int
	stream            string
}

type protectedTestCall struct {
	kind  string
	forms []string
}

func protectedTestNames() []protectedTestName {
	var names []protectedTestName
	pair := func(name, family, key string) {
		names = append(names, protectedTestName{name: name, family: family, key: key}, protectedTestName{name: name + "%2", family: family, key: key})
	}
	for _, name := range []string{"delivery-events", "delivery-jobs", "legion-state-events"} {
		pair(name, "dispatch", "")
	}
	names = append(names,
		protectedTestName{name: "dispatch-ci", family: "dispatch-ci"},
		protectedTestName{name: "dispatch-ci-notifications", family: "dispatch-reader"},
		protectedTestName{name: "dispatch-ci", family: "provisioned", stream: "ENVOY_CI_COPIES"},
		protectedTestName{name: "dispatch-ci-receipts", family: "provisioned", stream: "ENVOY_CI_RECEIPTS"},
		protectedTestName{name: "merge-bot-runner-events", family: "dispatch-reader"},
		protectedTestName{name: "listener-ci-repairs", family: "ci-repairs"},
		protectedTestName{name: "clickhouse-notifications", family: "clickhouse"},
		protectedTestName{name: "ossv-find-builder", family: "ossv-find"},
	)
	for generation := 1; generation <= 32; generation++ {
		names = append(names, protectedTestName{name: fmt.Sprintf("keep-to-max-age-g%d", generation), family: "retention", generation: generation})
	}
	for _, machine := range []struct{ id, spelling string }{{"hub-a", "hub-a"}, {"host.example", "host%2Eexample"}} {
		pair("listener-"+machine.spelling, "listener", machine.id)
	}
	for _, project := range []struct{ key, token string }{{"INFRA", "infra"}, {"AB2", "ab2"}} {
		for _, kind := range []string{"dispatch", "github", "wake", "ready"} {
			pair("legion-go-"+project.key+"-"+kind, "daemon", project.key)
		}
		pair("legion-go-"+project.token+"-answers", "daemon", project.key)
	}
	for _, project := range []string{"INFRA", "AB2"} {
		pair("legion-go-"+project+"-wake-project", "daemon", project)
	}
	for _, project := range []string{"INFRA", "AB2"} {
		names = append(names, protectedTestName{name: "proof-frontier-dispatch-" + project, family: "proof-frontier", key: project})
	}
	return names
}

func protectedTestCalls(name protectedTestName) []protectedTestCall {
	const api = "$JS.API.CONSUMER."
	stream := "ENVOY_NOTIFICATIONS."
	if name.stream != "" {
		stream = name.stream + "."
	}
	durable := stream + name.name
	return []protectedTestCall{
		{"create", []string{api + "CREATE." + durable, api + "CREATE." + durable + ".>", api + "DURABLE.CREATE." + durable}},
		{"delete", []string{api + "DELETE." + durable}},
		{"pause", []string{api + "PAUSE." + durable}},
		{"reset", []string{api + "RESET." + durable}},
		{"pull", []string{api + "MSG.NEXT." + durable}},
		{"ack", []string{"$JS.ACK." + durable + ".>", "$JS.ACK._.*." + durable + ".>"}},
	}
}

func protectedTestReaches(publish, forms []string) bool {
	if len(publish) == 0 {
		return true
	}
	for _, allow := range publish {
		for _, form := range forms {
			if natsserver.SubjectsCollide(allow, form) {
				return true
			}
		}
	}
	return false
}

func protectedTestKeeps(owner, key string, name protectedTestName, call string, current int) bool {
	switch owner {
	case "webhook-listener":
		if name.family == "ci-repairs" {
			return call == "create" || call == "pull" || call == "ack"
		}
		fallthrough
	case "session-listener":
		if name.family == "clickhouse" && call == "create" || name.family == "retention" && (call == "create" || call == "delete") {
			return true
		}
		fallthrough
	case "listener-pair":
		return name.family == "listener" && name.key == key && (call == "create" || call == "delete" || call == "pull" || call == "ack")
	case "dispatch":
		if name.family == "dispatch" {
			return call == "create" || call == "delete" || call == "pull" || call == "ack"
		}
		if name.family == "dispatch-reader" || name.family == "dispatch-ci" {
			return call == "create" || call == "pull" || call == "ack"
		}
		if name.family == "provisioned" {
			return call == "pull" || call == "ack"
		}
		return protectedTestKeeps("listener-pair", key, name, call, current)
	case "daemon":
		return name.family == "daemon" && (call == "create" || call == "pull" || call == "ack")
	case "held":
		return call == "delete" && (name.family == "dispatch-ci" || name.family == "clickhouse" || name.family == "retention" && name.generation < current)
	case "clickhouse":
		return name.family == "clickhouse" && (call == "pull" || call == "ack")
	case "proof-frontier":
		return name.family == "proof-frontier" && slices.Contains(strings.Split(key, ","), name.key) && (call == "create" || call == "pull" || call == "ack")
	case "ossv-find":
		return name.family == "ossv-find" && (call == "pull" || call == "ack")
	case "ossv-find-consumers":
		return name.family == "ossv-find" && call == "create"
	case "topology":
		return (name.family == "provisioned" || name.family == "clickhouse") && call == "create"
	}
	return false
}

func protectedTestGeneration(t *testing.T, name string) int {
	t.Helper()
	generation, err := strconv.Atoi(strings.TrimPrefix(name, "keep-to-max-age-g"))
	require.NoError(t, err)
	return generation
}

func protectedTestExpected(p natsgrant.Permissions, owner, key string, current int) []string {
	var added []string
	seen := make(map[string]bool)
	for _, deny := range p.PublishDeny {
		seen[deny] = true
	}
	for _, name := range protectedTestNames() {
		for _, call := range protectedTestCalls(name) {
			if protectedTestKeeps(owner, key, name, call.kind, current) || !protectedTestReaches(p.Publish, call.forms) {
				continue
			}
			for _, form := range call.forms {
				if !seen[form] {
					added = append(added, form)
					seen[form] = true
				}
			}
		}
	}
	return added
}

func protectedTestCheck(want, got []string) []string {
	var problems []string
	expected := make(map[string]bool, len(want))
	counts := make(map[string]int, len(got))
	for _, subject := range got {
		counts[subject]++
	}
	for _, subject := range want {
		expected[subject] = true
		if counts[subject] == 0 {
			problems = append(problems, "missing "+subject)
		}
	}
	for _, subject := range got {
		if !expected[subject] {
			problems = append(problems, "unexpected "+subject)
		}
		if counts[subject] > 1 {
			problems = append(problems, "duplicate "+subject)
			counts[subject] = 1
		}
	}
	return problems
}

func TestProtectedConsumerGrantsDenyEachNameTheOwnerDoesNotOwn(t *testing.T) {
	projects, machines := []string{"INFRA", "AB2"}, []string{"hub-a", "host.example"}
	pc, err := natsgrant.NewProtectedConsumers(projects, machines)
	require.NoError(t, err)
	grants, err := natsgrant.Grants("ses_a", machines, []string{"AB2", "INFRA"})
	require.NoError(t, err)
	current := protectedTestGeneration(t, bus.RetentionDurable)
	for label, grant := range grants {
		t.Run(label, func(t *testing.T) {
			var owner natsgrant.ConsumerOwner
			var kind, key string
			switch label {
			case "Daemon()":
				owner, kind = natsgrant.DaemonOwner(), "daemon"
			case "ClickHouse()":
				owner, kind = natsgrant.ClickHouseOwner(), "clickhouse"
			case "OSSVFind()":
				owner, kind = natsgrant.OSSVFindOwner(), "ossv-find"
			case "OSSVFindConsumers()":
				owner, kind = natsgrant.OSSVFindConsumersOwner(), "ossv-find-consumers"
			case "Topology()":
				owner, kind = natsgrant.TopologyOwner(), "topology"
			case "ProofFrontier(AB2, INFRA)":
				owner, kind, key = natsgrant.ProofFrontierOwner([]string{"AB2", "INFRA"}), "proof-frontier", "AB2,INFRA"
			case "Operator(held)":
				owner, kind = natsgrant.OperatorOwner(natsgrant.OperatorPhaseHeld), "held"
			case "Operator(prepare)":
				owner = natsgrant.OperatorOwner(natsgrant.OperatorPhasePrepare)
			case "Operator(released)":
				owner = natsgrant.OperatorOwner(natsgrant.OperatorPhaseReleased)
			default:
				for _, machine := range machines {
					switch label {
					case "Listener(" + machine + ")", "ListenerHost(" + machine + ")":
						owner, kind, key = natsgrant.SessionListenerOwner(machine), "session-listener", machine
					case "WebhookListener(" + machine + ")", "WebhookListenerHost(" + machine + ")":
						owner, kind, key = natsgrant.WebhookListenerOwner(machine), "webhook-listener", machine
					case "Host(" + machine + ")", "Edge(" + machine + ", AB2, INFRA)":
						owner, kind, key = natsgrant.ListenerPairOwner(machine), "listener-pair", machine
					case "Dispatch(" + machine + ")":
						owner, kind, key = natsgrant.DispatchOwner(machine), "dispatch", machine
					}
				}
			}
			got := pc.Deny(grant, owner)
			require.Equal(t, grant.Publish, got.Publish)
			require.Equal(t, grant.Subscribe, got.Subscribe)
			require.Equal(t, grant.SubscribeDeny, got.SubscribeDeny)
			require.GreaterOrEqual(t, len(got.PublishDeny), len(grant.PublishDeny))
			require.True(t, slices.Equal(grant.PublishDeny, got.PublishDeny[:len(grant.PublishDeny)]))
			want := protectedTestExpected(grant, kind, key, current)
			added := got.PublishDeny[len(grant.PublishDeny):]
			require.Empty(t, protectedTestCheck(want, added))
			require.True(t, slices.Equal(want, added), "name, call and form order; each added subject once")
			for _, call := range protectedTestCalls(protectedTestName{name: "s-ses_a"}) {
				for _, form := range call.forms {
					for _, deny := range added {
						require.False(t, natsserver.SubjectsCollide(form, deny), "session call %s denied by %s", form, deny)
					}
				}
			}
		})
	}
	for _, publish := range [][]string{nil, {">"}, {"$JS.*.CONSUMER.*.*.*"}, {"$JS.ACK._.*.ENVOY_NOTIFICATIONS.*.>"}} {
		grant := natsgrant.Permissions{Publish: publish}
		got := pc.Deny(grant, natsgrant.ConsumerOwner{})
		require.Equal(t, protectedTestExpected(grant, "", "", current), got.PublishDeny)
	}
	for _, project := range []string{"INFRA", "AB2"} {
		grant, err := natsgrant.ProofFrontier([]string{project})
		require.NoError(t, err)
		create := "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.proof-frontier-dispatch-" + project + ".notifications.dispatch.issue." + project + ".>"
		var creates []string
		for _, subject := range grant.Publish {
			if strings.HasPrefix(subject, "$JS.API.CONSUMER.CREATE.") || strings.HasPrefix(subject, "$JS.API.CONSUMER.DURABLE.CREATE.") {
				creates = append(creates, subject)
			}
		}
		require.Equal(t, []string{create}, creates)
		require.Empty(t, pc.Deny(grant, natsgrant.ProofFrontierOwner([]string{project})).PublishDeny)
	}
	all := natsgrant.Permissions{Publish: []string{">"}}
	require.Equal(t, protectedTestExpected(all, "proof-frontier", "INFRA", current), pc.Deny(all, natsgrant.ProofFrontierOwner([]string{"INFRA"})).PublishDeny)
	for _, row := range []struct {
		kind, key string
		owner     natsgrant.ConsumerOwner
	}{
		{"session-listener", "hub-a", natsgrant.SessionListenerOwner("hub-a")},
		{"webhook-listener", "host.example", natsgrant.WebhookListenerOwner("host.example")},
		{"listener-pair", "host.example", natsgrant.ListenerPairOwner("host.example")},
		{"dispatch", "hub-a", natsgrant.DispatchOwner("hub-a")},
		{"daemon", "", natsgrant.DaemonOwner()},
		{"held", "", natsgrant.OperatorOwner(natsgrant.OperatorPhaseHeld)},
		{"", "", natsgrant.OperatorOwner(natsgrant.OperatorPhasePrepare)},
		{"", "", natsgrant.OperatorOwner(natsgrant.OperatorPhaseReleased)},
		{"", "", natsgrant.OperatorOwner("unknown")},
		{"clickhouse", "", natsgrant.ClickHouseOwner()},
		{"ossv-find", "", natsgrant.OSSVFindOwner()},
		{"ossv-find-consumers", "", natsgrant.OSSVFindConsumersOwner()},
		{"topology", "", natsgrant.TopologyOwner()},
	} {
		require.Equal(t, protectedTestExpected(all, row.kind, row.key, current), pc.Deny(all, row.owner).PublishDeny, "%s %s", row.kind, row.key)
	}
}

func TestProtectedConsumerGrantsKeepOnlyTheHeldOperatorsListedPause(t *testing.T) {
	pc, err := natsgrant.NewProtectedConsumers([]string{"INFRA", "AB2"}, []string{"hub-a", "host.example"})
	require.NoError(t, err)
	current := protectedTestGeneration(t, bus.RetentionDurable)
	all := natsgrant.Permissions{Publish: []string{">"}}
	baseHeld := protectedTestExpected(all, "held", "", current)
	baseNone := protectedTestExpected(all, "", "", current)

	clickhouse := signedrecord.PausedConsumer{Stream: "ENVOY_NOTIFICATIONS", Consumer: "clickhouse-notifications"}
	ciCopies := signedrecord.PausedConsumer{Stream: "ENVOY_CI_COPIES", Consumer: "dispatch-ci"}

	for _, row := range []struct {
		name   string
		paused []signedrecord.PausedConsumer
		omits  string
	}{
		{"exact notification consumer", []signedrecord.PausedConsumer{clickhouse}, "$JS.API.CONSUMER.PAUSE.ENVOY_NOTIFICATIONS.clickhouse-notifications"},
		{"same consumer name on another stream stays denied", []signedrecord.PausedConsumer{ciCopies}, "$JS.API.CONSUMER.PAUSE.ENVOY_CI_COPIES.dispatch-ci"},
	} {
		t.Run(row.name, func(t *testing.T) {
			want := slices.DeleteFunc(slices.Clone(baseHeld), func(subject string) bool { return subject == row.omits })
			require.Len(t, want, len(baseHeld)-1)
			got := pc.Deny(all, natsgrant.OperatorOwner(natsgrant.OperatorPhaseHeld, row.paused...)).PublishDeny
			require.Equal(t, want, got)
		})
	}

	for _, phase := range []natsgrant.OperatorPhase{natsgrant.OperatorPhasePrepare, natsgrant.OperatorPhaseReleased, "unknown"} {
		require.Equal(t, baseNone, pc.Deny(all, natsgrant.OperatorOwner(phase, clickhouse, ciCopies)).PublishDeny, "phase %s", phase)
	}

	wildcards := []signedrecord.PausedConsumer{
		{Stream: "ENVOY_NOTIFICATIONS", Consumer: "*"},
		{Stream: "ENVOY_NOTIFICATIONS", Consumer: ">"},
		{Stream: "*", Consumer: "clickhouse-notifications"},
	}
	require.Equal(t, baseHeld, pc.Deny(all, natsgrant.OperatorOwner(natsgrant.OperatorPhaseHeld, wildcards...)).PublishDeny)
}

func TestProtectedConsumerGrantsCoverTheNextRetentionGeneration(t *testing.T) {
	pc, err := natsgrant.NewProtectedConsumers([]string{"INFRA"}, []string{"hub-a"})
	require.NoError(t, err)
	next := protectedTestGeneration(t, bus.NextRetentionDurable)
	require.Equal(t, protectedTestGeneration(t, bus.RetentionDurable)+1, next)
	require.LessOrEqual(t, next, 32)
	require.Contains(t, pc.Deny(natsgrant.Daemon(), natsgrant.DaemonOwner()).PublishDeny, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS."+bus.NextRetentionDurable)
}

func TestProtectedConsumerGrantsCheckNamesEachDroppedDeny(t *testing.T) {
	pc, err := natsgrant.NewProtectedConsumers([]string{"INFRA", "AB2"}, []string{"hub-a", "host.example"})
	require.NoError(t, err)
	grant := natsgrant.Listener("hub-a")
	got := pc.Deny(grant, natsgrant.SessionListenerOwner("hub-a"))
	added := got.PublishDeny[len(grant.PublishDeny):]
	want := protectedTestExpected(grant, "session-listener", "hub-a", protectedTestGeneration(t, bus.RetentionDurable))
	require.Empty(t, protectedTestCheck(want, added))
	for index, subject := range added {
		mutant := append(slices.Clone(added[:index]), added[index+1:]...)
		require.Equal(t, []string{"missing " + subject}, protectedTestCheck(want, mutant))
	}
	owned := "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.listener-hub-a"
	require.Equal(t, []string{"unexpected " + owned}, protectedTestCheck(want, append(slices.Clone(added), owned)))
}

func TestProtectedConsumerGrantsRefuseAListTheyCannotName(t *testing.T) {
	key, err := nkeys.CreateUser()
	require.NoError(t, err)
	seed, err := key.Seed()
	require.NoError(t, err)
	for _, row := range []struct {
		name, field        string
		projects, machines []string
		seed               bool
	}{
		{"nil projects", "projects:", nil, []string{"hub-a"}, false},
		{"empty projects", "projects:", []string{}, []string{"hub-a"}, false},
		{"nil machines", "listenerMachineIds:", []string{"INFRA"}, nil, false},
		{"empty machines", "listenerMachineIds:", []string{"INFRA"}, []string{}, false},
		{"lowercase project", "projects:", []string{"infra"}, []string{"hub-a"}, false},
		{"short project", "projects:", []string{"I"}, []string{"hub-a"}, false},
		{"wildcard project", "projects:", []string{"INFRA", "AB*"}, []string{"hub-a"}, false},
		{"duplicate project", "projects:", []string{"INFRA", "INFRA"}, []string{"hub-a"}, false},
		{"empty machine", "listenerMachineIds:", []string{"INFRA"}, []string{""}, false},
		{"wildcard machine", "listenerMachineIds:", []string{"INFRA"}, []string{"hub.*"}, false},
		{"space machine", "listenerMachineIds:", []string{"INFRA"}, []string{"host a"}, false},
		{"escaped machine", "listenerMachineIds:", []string{"INFRA"}, []string{"host%2Eexample"}, false},
		{"slash machine", "listenerMachineIds:", []string{"INFRA"}, []string{"host/a"}, false},
		{"long machine", "listenerMachineIds:", []string{"INFRA"}, []string{strings.Repeat("a", 256)}, false},
		{"duplicate machine", "listenerMachineIds:", []string{"INFRA"}, []string{"hub-a", "hub-a"}, false},
		{"seed project", "projects:", []string{"INFRA", "prefix " + string(seed)}, []string{"hub-a"}, true},
		{"seed machine", "listenerMachineIds:", []string{"INFRA"}, []string{"hub-a", "prefix " + string(seed)}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			pc, err := natsgrant.NewProtectedConsumers(row.projects, row.machines)
			require.Error(t, err)
			require.Nil(t, pc)
			require.True(t, strings.HasPrefix(err.Error(), row.field), "%s", err)
			if row.seed {
				require.Contains(t, err.Error(), "entry 2")
				require.NotContains(t, err.Error(), string(seed))
			}
		})
	}
	for _, pc := range []*natsgrant.ProtectedConsumers{nil, {}} {
		grant := natsgrant.Permissions{Publish: []string{"notifications.>"}, PublishDeny: []string{"already-denied"}}
		require.Equal(t, []string{"already-denied", ">"}, pc.Deny(grant, natsgrant.ConsumerOwner{}).PublishDeny)
	}
	projects, machines := []string{"INFRA", "AB2"}, []string{"hub-a", "host.example"}
	pc, err := natsgrant.NewProtectedConsumers(projects, machines)
	require.NoError(t, err)
	projects[0], machines[0] = "OTHER", "other"
	gotProjects, gotMachines := pc.Projects(), pc.ListenerMachineIDs()
	require.Equal(t, []string{"INFRA", "AB2"}, gotProjects)
	require.Equal(t, []string{"hub-a", "host.example"}, gotMachines)
	gotProjects[0], gotMachines[0] = "OTHER", "other"
	require.Equal(t, []string{"INFRA", "AB2"}, pc.Projects())
	require.Equal(t, []string{"hub-a", "host.example"}, pc.ListenerMachineIDs())
	backing := []string{"existing", "untouched"}
	grant := natsgrant.Permissions{Publish: []string{">"}, PublishDeny: backing[:1]}
	first := pc.Deny(grant, natsgrant.ConsumerOwner{})
	require.Equal(t, []string{"existing", "untouched"}, backing)
	first.PublishDeny[0] = "changed"
	require.Equal(t, "existing", grant.PublishDeny[0])
	second := pc.Deny(first, natsgrant.ConsumerOwner{})
	require.Equal(t, first.PublishDeny, second.PublishDeny)
	unchanged := natsgrant.Permissions{Publish: []string{"notifications.>"}, PublishDeny: []string{"existing"}}
	narrowed := pc.Deny(unchanged, natsgrant.ConsumerOwner{})
	narrowed.PublishDeny[0] = "changed"
	require.Equal(t, "existing", unchanged.PublishDeny[0], "Deny must return a fresh deny list even when it adds nothing")
	preexisting := "$JS.API.CONSUMER.PAUSE.ENVOY_NOTIFICATIONS.delivery-events"
	withExisting := natsgrant.Permissions{Publish: []string{">"}, PublishDeny: []string{preexisting}}
	wantExisting := append([]string{preexisting}, protectedTestExpected(withExisting, "", "", protectedTestGeneration(t, bus.RetentionDurable))...)
	require.Equal(t, wantExisting, pc.Deny(withExisting, natsgrant.ConsumerOwner{}).PublishDeny)
	ownerProjects := []string{"INFRA"}
	owner := natsgrant.ProofFrontierOwner(ownerProjects)
	ownerProjects[0] = "AB2"
	all := natsgrant.Permissions{Publish: []string{">"}}
	require.Equal(t, protectedTestExpected(all, "proof-frontier", "INFRA", protectedTestGeneration(t, bus.RetentionDurable)), pc.Deny(all, owner).PublishDeny)
}

func TestHostWakeLaneGrantDeniesEachProjectsLane(t *testing.T) {
	grant := natsgrant.Host("hub-a")
	require.Contains(t, grant.PublishDeny, "notifications.legion.*.wake")
	require.Contains(t, grant.PublishDeny, "private.*.notifications.legion.*.wake")
	for _, project := range []string{"INFRA", "AB2"} {
		for _, private := range []bool{false, true} {
			subject, err := listenerwire.ProjectWakeSubject(project, private)
			require.NoError(t, err)
			require.True(t, slices.ContainsFunc(grant.PublishDeny, func(deny string) bool { return natsserver.SubjectMatchesFilter(subject, deny) }), "%s", subject)
		}
	}
	for _, deny := range grant.PublishDeny {
		require.False(t, natsserver.SubjectMatchesFilter("notifications.legion.wake", deny), "%s", deny)
	}
}
