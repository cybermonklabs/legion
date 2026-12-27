package natsgrant_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
)

func TestProtectedFamilyIssuedBuildersRefuseNonWriters(t *testing.T) {
	families, builders := natsgrant.ProtectedFamilies(), natsgrant.Builders()
	require.NotEmpty(t, families)
	require.NotEmpty(t, builders)
	for _, family := range families {
		for _, builder := range builders {
			if !slices.Contains(family.Writers, builder.Name) {
				require.True(t, natsgrant.PassesFamily(builder.Grant, family.Capture), "%s reaches %s", builder.Name, family.Capture)
			}
		}
	}
	var captures []string
	for _, family := range families {
		captures = append(captures, family.Capture)
	}
	require.ElementsMatch(t, captures, natsgrant.DeniedFamilies(families, builders))
}

func TestRoleTurnFamilyWriterAuthority(t *testing.T) {
	const fence = "notifications.envoy.kept.fence.INFRA.worker"
	const binding = "notifications.envoy.kept.binding.digest"
	for _, builder := range natsgrant.Builders() {
		fenceWriter := slices.Contains([]string{"Listener", "ListenerHost", "WebhookListener", "WebhookListenerHost", "Dispatch", "kind:role-service-storage"}, builder.Name)
		bindingWriter := slices.Contains([]string{"Listener", "ListenerHost", "WebhookListener", "WebhookListenerHost"}, builder.Name)
		require.Equal(t, fenceWriter, rolePublishes(builder.Grant, fence), "%s fence", builder.Name)
		require.Equal(t, bindingWriter, rolePublishes(builder.Grant, binding), "%s binding", builder.Name)
	}
	storage := natsgrant.RoleStorage()
	require.False(t, rolePublishes(storage, binding))
	require.True(t, rolePublishes(storage, "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS"))
	require.True(t, rolePublishes(storage, fence))
	require.False(t, rolePublishes(natsgrant.RoleRPC(), fence))
}

func TestProtectedFamilyDenyLeavesApprovedStaticWriters(t *testing.T) {
	for _, name := range []string{"gke", "envoy-hub", "dispatch", "dispatch-stg", "host", "session", "custom"} {
		grant := natsgrant.FamilyDenyForWriter(natsgrant.Permissions{Publish: []string{"notifications.>"}}, "static:"+name)
		require.Equal(t, slices.Contains([]string{"gke", "envoy-hub", "dispatch", "dispatch-stg"}, name), rolePublishes(grant, "notifications.envoy.kept.fence.worker"), name)
		require.Equal(t, slices.Contains([]string{"gke", "envoy-hub"}, name), rolePublishes(grant, "notifications.envoy.kept.binding.digest"), name)
		require.True(t, natsgrant.PassesFamily(grant, "notifications.envoy.mailbox.>"), name)
		require.True(t, rolePublishes(grant, "notifications.agent.session"), name)
		require.Equal(t, grant, natsgrant.FamilyDenyForWriter(grant, "static:"+name), "idempotent %s", name)
	}
}

func TestPassesFamilyAccountsForCombinedDenies(t *testing.T) {
	for _, row := range []struct {
		name, capture string
		allow, deny   []string
		passes        bool
	}{
		{"no matching allow", "a.b.>", []string{"a.c.>"}, nil, true},
		{"open allow", "a.b.>", nil, nil, false},
		{"covered open allow", "a.b.>", nil, []string{"a.>"}, true},
		{"literal inside wildcard", "a.*.c", []string{"a.b.c"}, nil, false},
		{"longer deny", "a.b", []string{"a.>"}, []string{"a.b.>"}, false},
		{"short deny", "a.b.>", []string{"a.>"}, []string{"a.b.*"}, false},
		{"combined covering denies", "a.b.>", []string{"a.>"}, []string{"a.b.*", "a.b.*.>"}, true},
		{"combined denies with hole", "a.b.>", []string{"a.>"}, []string{"a.b.*", "a.b.c.>"}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			require.Equal(t, row.passes, natsgrant.PassesFamily(natsgrant.Permissions{Publish: row.allow, PublishDeny: row.deny}, row.capture))
		})
	}
}

func TestDeniedFamiliesRejectsNarrowedNonWriterDeny(t *testing.T) {
	families, builders := natsgrant.ProtectedFamilies(), natsgrant.Builders()
	for index := range builders {
		if builders[index].Name == "Host" {
			for entry, deny := range builders[index].Grant.PublishDeny {
				if deny == "notifications.envoy.kept.binding.>" {
					builders[index].Grant.PublishDeny[entry] = "notifications.envoy.kept.binding.*"
				}
			}
		}
	}
	require.NotContains(t, natsgrant.DeniedFamilies(families, builders), "notifications.envoy.kept.binding.>")
}

func TestParseDeniedFamiliesUsesLastCompleteRecord(t *testing.T) {
	const older = `{"message":"auth service denied families","denied_families":["a","b"]}` + "\n"
	const newer = `{"message":"auth service denied families","denied_families":["a"]}` + "\n"
	for _, row := range []struct {
		log  string
		want []string
	}{
		{older + newer, []string{"a"}},
		{older + newer[:len(newer)/2], []string{"a", "b"}},
		{older + `{"message":"auth service denied families","denied_families":[]}`, []string{}},
		{`{"message":"other","denied_families":["wrong"]}`, []string{}},
		{"", []string{}},
	} {
		require.Equal(t, row.want, natsgrant.ParseDeniedFamilies([]byte(row.log)))
	}
}
