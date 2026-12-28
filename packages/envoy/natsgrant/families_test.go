package natsgrant_test

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
)

type earlyFamilyRow struct {
	capture, deny string
	hostOnly      bool
	writers       []string
}

func earlyFamilyRows() []earlyFamilyRow {
	listeners := []string{"Listener", "ListenerHost", "WebhookListener", "WebhookListenerHost", "Dispatch"}
	statics := []string{"static:gke", "static:envoy-hub", "static:dispatch", "static:dispatch-stg"}
	writers := func(first string, last ...string) []string {
		var all []string
		if first != "" {
			all = append(all, first)
		}
		return slices.Concat(all, listeners, last, statics)
	}
	return []earlyFamilyRow{
		{"notifications.envoy.mailbox.>", "notifications.envoy.mailbox.>", false, []string{"kind:role-service", "kind:fanout", "Operator(held)", "OperatorHeldIn"}},
		{"notifications.envoy.agentinput.cut", "notifications.envoy.agentinput.cut", false, []string{"Operator(held)", "OperatorHeldIn"}},
		{"notifications.envoy.context.>", "notifications.envoy.context.>", false, nil},
		{"notifications.envoy.retire.*", "notifications.envoy.retire.>", false, []string{"kind:fanout"}},
		{"notifications.envoy.fanout.owner.>", "notifications.envoy.fanout.>", false, []string{"kind:fanout"}},
		{"notifications.envoy.authority.>", "notifications.envoy.authority.>", false, []string{"kind:fanout"}},
		{"notifications.envoy.deadletter.*.*", "notifications.envoy.deadletter.*.*", false, []string{"kind:catchup-store"}},
		{"notifications.envoy.deadletter.r.*.*", "notifications.envoy.deadletter.r.*.*", false, []string{"kind:role-service"}},
		{"notifications.envoy.catchup.visibility", "notifications.envoy.catchup.visibility", false, []string{"kind:catchup-store"}},
		{"notifications.envoy.catchup.witness", "notifications.envoy.catchup.witness", false, []string{"kind:catchup-store"}},
		{"notifications.envoy.hold.barrier", "notifications.envoy.hold.barrier", false, []string{"Operator(held)", "OperatorHeldIn"}},
		{"notifications.envoy.brokerwake.>", "notifications.envoy.brokerwake.>", false, []string{"kind:broker-wake"}},
		{"notifications.envoy.mark.owner.>", "notifications.envoy.mark.owner.>", false, []string{"kind:owner"}},
		{"notifications.envoy.mark.*.*", "notifications.envoy.mark.*.*", false, nil},
		{"notifications.envoy.ownerwake.>", "notifications.envoy.ownerwake.>", false, []string{"kind:fanout", "kind:role-service"}},
		{"notifications.envoy.control.>", "notifications.envoy.control.>", false, []string{"kind:catchup-store", "kind:fanout"}},
		{"notifications.envoy.kept.session.>", "notifications.envoy.kept.session.>", false, []string{"kind:role-service"}},
		{"notifications.envoy.kept.daemon.>", "notifications.envoy.kept.daemon.>", false, []string{"kind:role-service"}},
		{"notifications.envoy.kept.fence.>", "notifications.envoy.kept.fence.>", true, writers("kind:role-service")},
		{"notifications.envoy.notice.>", "notifications.envoy.notice.>", true, writers("kind:catchup-store")},
		{"notifications.legion.*.wake", "notifications.legion.*.wake", true, writers("", "kind:fanout")},
		{"private.*.notifications.legion.*.wake", "private.*.notifications.legion.*.wake", true, writers("", "kind:fanout")},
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
	require.Equal(t, []string{"notifications.envoy.resume.>"}, natsgrant.Dispatch(machine).PublishDeny, "a pin rule compares the builder's own list")
}
