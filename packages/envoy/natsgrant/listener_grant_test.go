package natsgrant_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

func TestAListenersLoginReachesWhatItKeepsAndNothingOfTheOldDelivery(t *testing.T) {
	t.Parallel()
	const machine = "example-hub"
	protected, err := natsgrant.NewProtectedConsumers([]string{"EXAMPLE"}, []string{machine})
	require.NoError(t, err)
	shared := []string{
		"notifications.agent.ses_a",
		"notifications.role.EXAMPLE.architect",
		"notifications.envoy.exceptions.notifications.agent.ses_a",
		"$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.reader.notifications.envoy.list.>",
		"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.reader",
		"$JS.API.DIRECT.GET.KV_envoy_presence",
		"$JS.API.STREAM.MSG.GET.KV_envoy_private_projects",
		"$JS.API.STREAM.MSG.GET.KV_legion_agents",
		"$KV.legion_agents.example",
	}
	owned := []string{
		"$KV.envoy_ci_state.example",
		"$KV.envoy_merge_state.example",
		"$KV.envoy_dpop_proofs.example",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.clickhouse-notifications",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.keep-to-max-age-g11",
		"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.keep-to-max-age-g10",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.reader.notifications.github.octo-org.octo-repo.pr.1.checks",
		"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.reader",
	}
	protectedLanes := []string{
		"notifications.envoy.resume.ses_a",
		"notifications.envoy.deliver.ses_a",
		"notifications.envoy.takeover.example",
		"notifications.envoy.kept.role.example",
		"notifications.envoy.kept.cursor.example",
		"notifications.envoy.relayreply.example-hub.n1.ses_a.t1",
		"notifications.envoy.exceptions.notifications.role.EXAMPLE.architect",
		"notifications.legion.wake",
	}
	refused := []string{
		"$KV.envoy_presence.example.ses_a",
		"$KV.envoy_presence._listeners",
		"$KV.envoy_private_projects.EXAMPLE",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.s-ses_a",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.s-ses_a.notifications.agent.ses_a",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.reader.notifications.agent.>",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.delivery-events.notifications.github.>",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.clickhouse-notifications.notifications.agent.>",
		"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.delivery-events",
		"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.clickhouse-notifications",
		"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.theorem-session-watch-wake",
		"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.listener-example-hub",
		"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.listener-example-hub",
		"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.clickhouse-notifications",
	}
	for _, kind := range []struct {
		name   string
		owner  natsgrant.ConsumerOwner
		family natsgrant.FamilyGrant
		owns   bool
	}{
		{natsgrant.KindListener, natsgrant.SessionListenerOwner(), natsgrant.FamilyGrantListener, true},
		{natsgrant.KindWebhookListener, natsgrant.WebhookListenerOwner(), natsgrant.FamilyGrantListener, true},
		{natsgrant.KindDispatchListener, natsgrant.ConsumerOwner{}, natsgrant.FamilyGrantDispatchListener, false},
	} {
		t.Run(kind.name, func(t *testing.T) {
			entry, err := natsgrant.ListenerEntry(kind.name, machine, storeWords, true)
			require.NoError(t, err)
			login := natsgrant.FamilyDeny(protected.Deny(entry, kind.owner), kind.family)
			for _, subject := range shared {
				require.True(t, serverPublishes(login, subject), "the login is refused %s", subject)
			}
			for _, subject := range owned {
				require.Equal(t, kind.owns, serverPublishes(login, subject), "%s", subject)
			}
			for _, subject := range protectedLanes {
				require.True(t, serverPublishes(entry, subject), "the family denies do not decide %s", subject)
				require.False(t, serverPublishes(login, subject), "the login publishes %s", subject)
			}
			for _, subject := range refused {
				require.False(t, serverPublishes(login, subject), "the login publishes %s", subject)
			}
			for _, verb := range []string{"claim", "release", "catchup", "receipt", "refuse"} {
				require.Empty(t, collisions(login, []string{"envoy.roles.v1." + verb + ".>"}), "the login calls %s", verb)
			}
		})
	}
}

func writtenAndReadDirectly(p natsgrant.Permissions) []string {
	const direct, keys = "$JS.API.DIRECT.GET.", "$KV."
	token := func(subject string, at int) string {
		tokens := strings.Split(subject, ".")
		if at >= len(tokens) {
			return ">"
		}
		return tokens[at]
	}
	stores := map[string]bool{"any_other_store": true}
	for _, entry := range p.Publish {
		if strings.HasPrefix(entry, direct) {
			stores[strings.TrimPrefix(token(entry, 4), "KV_")] = true
		}
		if strings.HasPrefix(entry, keys) {
			stores[token(entry, 1)] = true
		}
	}
	reaches := func(subject string) bool {
		return slices.ContainsFunc(p.Publish, func(entry string) bool { return natsgrant.SubjectsOverlap(entry, subject) }) &&
			!slices.ContainsFunc(p.PublishDeny, func(entry string) bool { return bus.SubjectContains(entry, subject) })
	}
	var both []string
	for store := range stores {
		if store == "*" || store == ">" {
			continue
		}
		if reaches(keys+store+".>") && (reaches(direct+"KV_"+store) || reaches(direct+"KV_"+store+".>")) {
			both = append(both, store)
		}
	}
	slices.Sort(both)
	return both
}

func TestNoListenersLoginHasADirectGetOfAStoreThatItWrites(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{natsgrant.KindListener, natsgrant.KindWebhookListener, natsgrant.KindDispatchListener} {
		entry, err := natsgrant.ListenerEntry(kind, "example-hub", []string{"example"}, true)
		require.NoError(t, err)
		require.Empty(t, writtenAndReadDirectly(entry), kind)

		for added, want := range map[string]string{
			"$KV.envoy_presence.>":                     "envoy_presence",
			"$KV.envoy_presence.ses_a.*":               "envoy_presence",
			"$JS.API.DIRECT.GET.KV_legion_agents.>":    "legion_agents",
			"$JS.API.DIRECT.GET.KV_legion_agents":      "legion_agents",
			"$JS.API.DIRECT.GET.*.$KV.legion_agents.>": "legion_agents",
			"$JS.API.DIRECT.GET.>":                     "legion_agents",
		} {
			wider := entry
			wider.Publish = append(slices.Clone(entry.Publish), added)
			require.Contains(t, writtenAndReadDirectly(wider), want, "%s with %s", kind, added)
		}
	}
}

func retiredBucketCalls(bucket string) (reads, writes []string) {
	stream := "KV_" + bucket
	return []string{"$JS.API.STREAM.MSG.GET." + stream, "$JS.API.DIRECT.GET." + stream + ".>", "$JS.API.CONSUMER.CREATE." + stream + ".>"},
		[]string{"$KV." + bucket + ".example", "$JS.API.STREAM.CREATE." + stream, "$JS.API.STREAM.UPDATE." + stream, "$JS.API.STREAM.PURGE." + stream}
}

func TestNoLoginWritesARetiredBucketAndDispatchAloneReadsTwo(t *testing.T) {
	t.Parallel()
	readers := map[string][]string{}
	for name, grant := range grantTable(t) {
		builder, _, _ := strings.Cut(name, "(")
		for _, bucket := range topology.RetiredBuckets() {
			reads, writes := retiredBucketCalls(bucket)
			require.Empty(t, collisions(grant, writes), "%s writes %s", name, bucket)
			if len(collisions(grant, reads)) > 0 {
				readers[bucket] = append(readers[bucket], builder)
			}
		}
	}
	require.Len(t, readers, 2, "the retired buckets that a login reads: %v", readers)
	for _, bucket := range []string{"envoy_roles", "envoy_sessions"} {
		require.NotEmpty(t, readers[bucket], "Dispatch does not read %s", bucket)
		for _, builder := range readers[bucket] {
			require.Equal(t, "Dispatch", builder, "%s", bucket)
		}
	}
	reads, writes := retiredBucketCalls("envoy_ci_state")
	require.NotEmpty(t, collisions(natsgrant.Listener("example-hub", storeWords), reads), "the reads name no call of a bucket that is kept")
	require.NotEmpty(t, collisions(natsgrant.Listener("example-hub", storeWords), writes), "the writes name no call of a bucket that is kept")
}
