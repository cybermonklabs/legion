package natsgrant_test

import (
	"encoding/json"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/topology"
)

func readJSON(t *testing.T, path string, into any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, into))
}

const streamNames = "$JS.API.STREAM.NAMES"

const mergeStatePurge = "$JS.API.STREAM.PURGE.KV_envoy_merge_state"

func allowsSomeOf(grant natsgrant.Permissions, pattern string) bool {
	for _, allow := range grant.Publish {
		meet, ok := natsgrant.SubjectsMeet(allow, pattern)
		if ok && !slices.ContainsFunc(grant.PublishDeny, func(deny string) bool { return natsserver.SubjectMatchesFilter(meet, deny) }) {
			return true
		}
	}
	return false
}

func TestEachStoreAGrantNamesIsAStoreOfTheLayout(t *testing.T) {
	t.Parallel()
	const infoOfTheRemovedPrivacyAnswer = "$JS.API.STREAM.INFO.KV_envoy_privacy_answer"
	stores := map[string]bool{}
	for _, step := range []natslayout.Step{natslayout.StepContainment, natslayout.StepNative} {
		layout, err := natslayout.Declared(step, natslayout.Inputs{})
		require.NoError(t, err)
		for _, account := range layout.StoreAccounts() {
			for _, stream := range account.JetStream.Streams {
				stores[stream] = true
			}
		}
	}
	outside := map[string][]string{}
	for name, grant := range grantTable(t) {
		for _, entry := range grant.Publish {
			tokens := strings.Split(entry, ".")
			switch tokens[0] {
			case "$KV":
				tokens = []string{"KV_" + tokens[1]}
			case "$O":
				tokens = []string{"OBJ_" + tokens[1]}
			}
			if slices.ContainsFunc(tokens, func(token string) bool {
				return (strings.HasPrefix(token, "ENVOY_") || strings.HasPrefix(token, "KV_") || strings.HasPrefix(token, "OBJ_")) && !stores[token]
			}) {
				outside[name] = append(outside[name], entry)
			}
		}
	}
	require.Equal(t, map[string][]string{"Topology()": append([]string{infoOfTheRemovedPrivacyAnswer}, leftoverCalls()...)}, outside, "the rights on a store that no layout holds")
}

func TestTheRecordsOfMovesAreReadByTheListenersAndTheReadServiceAndWrittenByNobody(t *testing.T) {
	t.Parallel()
	const records = "$KV.envoy_transfers.>"
	reads := []string{"$JS.API.STREAM.INFO.KV_envoy_transfers", "$JS.API.STREAM.MSG.GET.KV_envoy_transfers"}
	const readService, replies = "CatchupStore()", "_INBOX_envoy._transfers.>"
	listeners := map[string]bool{}
	for _, builder := range []string{"Listener", "WebhookListener", "DispatchListener"} {
		for _, machine := range []string{"example-host-a", "example-dispatch", "example-hub"} {
			listeners[builder+"("+machine+")"] = true
		}
	}
	const update = "$JS.API.STREAM.UPDATE.KV_envoy_transfers"
	makes := []string{reads[0], "$JS.API.STREAM.CREATE.KV_envoy_transfers", update}
	makesTheStore := []string{"Topology()"}
	listsEveryStream := []string{"JSRead()", "Measure()"}
	deletesStreams := []string{"Operator(held)", "OperatorHeldIn(" + bus.Stream + ")"}
	grants := grantTable(t)
	for _, name := range slices.Concat([]string{readService, "Host(example-host-a)"}, makesTheStore, slices.Collect(maps.Keys(listeners)), listsEveryStream, deletesStreams) {
		require.Contains(t, grants, name)
	}
	for name, grant := range grants {
		var named []string
		for _, entry := range slices.Concat(grant.Publish, grant.Subscribe) {
			if strings.Contains(entry, "envoy_transfers") {
				named = append(named, entry)
			}
		}
		var want []string
		maker := slices.Contains(makesTheStore, name)
		reader := name == readService || listeners[name]
		switch {
		case reader:
			want = reads
		case maker:
			want = makes
		}
		require.Equal(t, want, named, "%s's entries that name the records of moves", name)
		require.Equal(t, reader || maker || slices.Contains(listsEveryStream, name), allowsSomeOf(grant, reads[0]), "%s lists the records of moves", name)
		require.Equal(t, reader, allowsSomeOf(grant, reads[1]), "%s reads the records of moves", name)
		hears := slices.ContainsFunc(grant.Subscribe, func(entry string) bool { return natsgrant.SubjectsOverlap(strings.Fields(entry)[0], replies) })
		require.Equal(t, listeners[name], hears, "%s hears the answers about the records of moves", name)
		require.Equal(t, slices.Contains(deletesStreams, name), allowsSomeOf(grant, "$JS.API.STREAM.DELETE.KV_envoy_transfers"), "%s deletes the records of moves", name)
		require.Equal(t, maker, allowsSomeOf(grant, update), "%s changes the settings of the records' stream", name)
		for _, call := range []string{
			records,
			"$JS.API.DIRECT.GET.KV_envoy_transfers",
			"$JS.API.DIRECT.GET.KV_envoy_transfers.>",
			"$JS.API.CONSUMER.CREATE.KV_envoy_transfers.>",
			"$JS.API.CONSUMER.MSG.NEXT.KV_envoy_transfers.*",
			"$JS.API.STREAM.PURGE.KV_envoy_transfers",
			"$JS.API.STREAM.MSG.DELETE.KV_envoy_transfers",
		} {
			require.False(t, allowsSomeOf(grant, call), "%s publishes a subject of %s", name, call)
		}
	}
	require.True(t, allowsSomeOf(natsgrant.Permissions{Publish: []string{"$KV.>"}}, records), "the matcher misses a write of a record")
}

// If this test fails because it is brittle, delete it.
func TestOnlyTheListenerSetsPurgeTheMergeStateBucket(t *testing.T) {
	for name, grant := range map[string]natsgrant.Permissions{
		"Listener":        natsgrant.Listener("m", storeWords),
		"WebhookListener": natsgrant.WebhookListener("m", storeWords),
	} {
		require.Contains(t, grant.Publish, mergeStatePurge, "%s", name)
	}
	dispatch := natsgrant.Dispatch("m", storeWords)
	require.NotContains(t, dispatch.Publish, mergeStatePurge)
	require.Contains(t, dispatch.Publish, "$KV.envoy_merge_state.>", "Dispatch writes the merge-state bucket")
	for _, entry := range natsgrant.Host("m").Publish {
		require.NotContains(t, entry, bus.MergeStateBucket, "a host's user reaches the merge-state bucket")
	}
}

func subscribes(t *testing.T, grant natsgrant.Permissions, subject string) bool {
	t.Helper()
	for _, entry := range slices.Concat(grant.Subscribe, grant.SubscribeDeny) {
		require.Len(t, strings.Fields(entry), 1, "subscribe entry %q carries a queue group", entry)
	}
	return admitsPlain(grant, subject)
}

func admitsPlain(grant natsgrant.Permissions, subject string) bool {
	plain := func(entries []string, matches func(subject, entry string) bool) bool {
		return slices.ContainsFunc(entries, func(entry string) bool {
			fields := strings.Fields(entry)
			return len(fields) == 1 && matches(subject, fields[0])
		})
	}
	return !plain(grant.SubscribeDeny, natsserver.SubjectsCollide) && plain(grant.Subscribe, natsserver.SubjectMatchesFilter)
}

func admits(entries []string, subject string) bool {
	return slices.ContainsFunc(entries, func(entry string) bool { return bus.SubjectContains(entry, subject) })
}

func TestMeasureSubscribesItsInboxUnderBothRoots(t *testing.T) {
	rows := []struct {
		name, subscription string
		admitted           bool
	}{
		{"the deployed job's inbox", "_INBOX_envoy_measure.Fq3kZ.*", true},
		{"the inbox under the reply root", "_INBOX_envoy._measure.Fq3kZ.*", true},
		{"nats.go's inbox, where other clients' replies arrive", "_INBOX.Fq3kZ.*", false},
		{"the operator's prefix under the reply root", "_INBOX_envoy._operator.Fq3kZ.*", false},
		{"another token directly under the reply root", "_INBOX_envoy.Fq3kZ.*", false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			require.Equal(t, row.admitted, subscribes(t, natsgrant.Measure(), row.subscription),
				"Measure() admits a subscription to %q", row.subscription)
		})
	}
	t.Run("control: a grant of the legacy inbox alone refuses the moved inbox", func(t *testing.T) {
		legacyOnly := natsgrant.Permissions{Subscribe: []string{"_INBOX_envoy_measure.>"}}
		require.True(t, subscribes(t, legacyOnly, "_INBOX_envoy_measure.Fq3kZ.*"))
		require.False(t, subscribes(t, legacyOnly, "_INBOX_envoy._measure.Fq3kZ.*"))
	})
	t.Run("control: a deny entry over the moved inbox refuses it", func(t *testing.T) {
		denied := natsgrant.Measure()
		denied.SubscribeDeny = []string{"_INBOX_envoy._measure.*.*"}
		require.False(t, subscribes(t, denied, "_INBOX_envoy._measure.Fq3kZ.*"))
		require.True(t, subscribes(t, denied, "_INBOX_envoy_measure.Fq3kZ.*"))
	})
}

// If this test fails because it is brittle, delete it.
func TestJSReadSubscribesOnlyItsOwnInbox(t *testing.T) {
	require.Equal(t, "_INBOX_legion_jsread", natsgrant.JSReadInbox)
	rows := []struct {
		name, subscription string
		admitted           bool
	}{
		{"the reader's own inbox", "_INBOX_legion_jsread.Fq3kZ.*", true},
		{"nats.go's inbox, where other clients' replies arrive", "_INBOX.Fq3kZ.*", false},
		{"a token under the reply root", "_INBOX_envoy.x.*", false},
		{"the measurement job's inbox before its move", "_INBOX_envoy_measure.x.*", false},
		{"a session's delivery channel", "notifications.envoy.deliver.ses_a", false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			require.Equal(t, row.admitted, subscribes(t, natsgrant.JSRead(), row.subscription),
				"JSRead() admits a subscription to %q", row.subscription)
		})
	}
	t.Run("control: a grant of nats.go's inbox admits its row", func(t *testing.T) {
		require.True(t, subscribes(t, natsgrant.Daemon(), "_INBOX.Fq3kZ.*"))
	})
}

// If this test fails because it is brittle, delete it.
func TestProofFrontierGrantNamesOnlyTheConfiguredDispatchDurablesAndItsInbox(t *testing.T) {
	grant, err := natsgrant.ProofFrontier([]string{"EXAMPLE", "SECOND"})
	require.NoError(t, err)
	require.Equal(t, natsgrant.Permissions{
		Publish: []string{
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.proof-frontier-dispatch-EXAMPLE",
			"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.proof-frontier-dispatch-EXAMPLE",
			"$JS.ACK.ENVOY_NOTIFICATIONS.proof-frontier-dispatch-EXAMPLE.>",
			"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.proof-frontier-dispatch-EXAMPLE.notifications.dispatch.issue.EXAMPLE.>",
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.proof-frontier-dispatch-SECOND",
			"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.proof-frontier-dispatch-SECOND",
			"$JS.ACK.ENVOY_NOTIFICATIONS.proof-frontier-dispatch-SECOND.>",
			"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.proof-frontier-dispatch-SECOND.notifications.dispatch.issue.SECOND.>",
		},
		Subscribe: []string{"_INBOX_proof_frontier.>"},
	}, grant)
}

func TestProofFrontierGrantRefusesInvalidProjectLists(t *testing.T) {
	for name, projects := range map[string][]string{
		"nil list":       nil,
		"empty list":     {},
		"empty key":      {""},
		"exchange scope": {"-"},
		"wildcard":       {"*"},
		"wildcard mixed": {"EXAMPLE", "*"},
		"lowercase":      {"example"},
		"repeated":       {"EXAMPLE", "EXAMPLE"},
		"dotted":         {"EXAMPLE.SECOND"},
		"unsorted":       {"SECOND", "EXAMPLE"},
		"too many":       strings.Split("AA,AB,AC,AD,AE,AF,AG,AH,AI,AJ,AK,AL,AM,AN,AO,AP,AQ", ","),
	} {
		t.Run(name, func(t *testing.T) {
			grant, err := natsgrant.ProofFrontier(projects)
			require.Error(t, err)
			require.Equal(t, natsgrant.Permissions{}, grant)
		})
	}
}

func collisions(grant natsgrant.Permissions, forbidden []string) []string {
	var found []string
	for _, entry := range grant.Publish {
		for _, subject := range forbidden {
			if natsserver.SubjectsCollide(entry, subject) {
				found = append(found, entry+" collides with "+subject)
			}
		}
	}
	return found
}

func requireTheWholeJetStreamAPICollides(t *testing.T, forbidden []string) {
	t.Helper()
	t.Run("control: a grant of the whole JetStream API", func(t *testing.T) {
		var want []string
		for _, subject := range forbidden {
			if strings.HasPrefix(subject, "$JS.API.") {
				want = append(want, "$JS.API.> collides with "+subject)
			}
		}
		require.Equal(t, want, collisions(natsgrant.Permissions{Publish: []string{"$JS.API.>"}}, forbidden))
	})
}

func TestJSReadPublishesOnlyJetStreamReads(t *testing.T) {
	forbidden := []string{
		"$JS.API.DIRECT.GET.>",
		"$JS.API.STREAM.MSG.GET.*",
		"$JS.API.CONSUMER.CREATE.>",
		"$JS.API.CONSUMER.DURABLE.CREATE.>",
		"$JS.API.STREAM.CREATE.*",
		"$JS.API.STREAM.UPDATE.*",
		"$JS.API.STREAM.DELETE.*",
		"$JS.API.STREAM.PURGE.*",
		"notifications.>",
	}
	require.NotEmpty(t, natsgrant.JSRead().Publish, "JSRead() publishes nothing, so no entry can collide")
	require.Empty(t, collisions(natsgrant.JSRead(), forbidden), "JSRead() publishes a subject that reads a message or changes JetStream")
	requireTheWholeJetStreamAPICollides(t, forbidden)
}

// If this test fails because it is brittle, delete it.
func TestStepDownSubscribesOnlyItsOwnInbox(t *testing.T) {
	require.Equal(t, "_INBOX_envoy_stepdown", natsgrant.StepDownInbox)
	rows := []struct {
		name, subscription string
		admitted           bool
	}{
		{"the service's own inbox", "_INBOX_envoy_stepdown.Fq3kZ.*", true},
		{"nats.go's inbox, where other clients' replies arrive", "_INBOX.Fq3kZ.*", false},
		{"a token under the reply root", "_INBOX_envoy.x.*", false},
		{"the JetStream reader's inbox", "_INBOX_legion_jsread.x.*", false},
		{"a session's delivery channel", "notifications.envoy.deliver.ses_a", false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			require.Equal(t, row.admitted, subscribes(t, natsgrant.StepDown(), row.subscription),
				"StepDown() admits a subscription to %q", row.subscription)
		})
	}
	t.Run("control: a grant of nats.go's inbox admits its row", func(t *testing.T) {
		require.True(t, subscribes(t, natsgrant.Daemon(), "_INBOX.Fq3kZ.*"))
	})
}

func TestStepDownPublishesOnlyTheLeaderStepDownsOfItsStores(t *testing.T) {
	want := []string{
		"$JS.API.STREAM.LEADER.STEPDOWN.ENVOY_NOTIFICATIONS", "$JS.API.CONSUMER.LEADER.STEPDOWN.ENVOY_NOTIFICATIONS.>",
		"$JS.API.STREAM.LEADER.STEPDOWN.ENVOY_MAILBOXES", "$JS.API.CONSUMER.LEADER.STEPDOWN.ENVOY_MAILBOXES.>",
		"$JS.API.CONSUMER.LEADER.STEPDOWN.KV_envoy_fanout.>",
	}
	for _, stream := range []string{
		"ENVOY_ROLE_MAILBOXES_0", "ENVOY_ROLE_MAILBOXES_1", "ENVOY_ROLE_MAILBOXES_2", "ENVOY_ROLE_MAILBOXES_3",
		"KV_envoy_role_leases", "KV_envoy_role_succession", "KV_envoy_role_outcomes", "KV_envoy_session_records",
		"KV_envoy_fanout", "KV_envoy_fanout_liveness",
	} {
		want = append(want, "$JS.API.STREAM.LEADER.STEPDOWN."+stream)
	}
	require.ElementsMatch(t, want, natsgrant.StepDown().Publish)
}

// If this test fails because it is brittle, delete it.
func TestOSSVFindIsExactly(t *testing.T) {
	require.Equal(t, "ossv-find-builder", natsgrant.OSSVFindDurable)
	require.Equal(t, natsgrant.Permissions{
		Publish: []string{
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.ossv-find-builder",
			"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.ossv-find-builder",
			"$JS.ACK.ENVOY_NOTIFICATIONS.ossv-find-builder.>",
		},
		Subscribe: []string{"_INBOX_ossv_find.>"},
	}, natsgrant.OSSVFind(), "OSSVFind()")
}

// If this test fails because it is brittle, delete it.
func TestOSSVFindConsumersIsExactly(t *testing.T) {
	require.Equal(t, natsgrant.Permissions{
		Publish: []string{
			"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.ossv-find-builder",
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.ossv-find-builder",
		},
		Subscribe: []string{"_INBOX_ossv_find_consumers.>"},
	}, natsgrant.OSSVFindConsumers(), "OSSVFindConsumers()")
}

// If this test fails because it is brittle, delete it.
func TestOSSVFindSubscribesOnlyItsOwnInbox(t *testing.T) {
	require.Equal(t, "_INBOX_ossv_find", natsgrant.OSSVFindInbox)
	rows := []struct {
		name, subscription string
		admitted           bool
	}{
		{"the runner's own inbox", "_INBOX_ossv_find.Fq3kZ.*", true},
		{"the runner's pull inbox", "_INBOX_ossv_find.Fq3kZ", true},
		{"the inbox of the Job that makes its durable", "_INBOX_ossv_find_consumers.Fq3kZ.*", false},
		{"nats.go's inbox, where other clients' replies arrive", "_INBOX.Fq3kZ.*", false},
		{"the JetStream reader's inbox", "_INBOX_legion_jsread.x.*", false},
		{"a token under the reply root", "_INBOX_envoy.x.*", false},
		{"a session's delivery channel", "notifications.envoy.deliver.ses_a", false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			require.Equal(t, row.admitted, subscribes(t, natsgrant.OSSVFind(), row.subscription),
				"OSSVFind() admits a subscription to %q", row.subscription)
		})
	}
	t.Run("control: a grant of nats.go's inbox admits its row", func(t *testing.T) {
		require.True(t, subscribes(t, natsgrant.Daemon(), "_INBOX.Fq3kZ.*"))
	})
}

// If this test fails because it is brittle, delete it.
func TestOSSVFindConsumersSubscribesOnlyItsOwnInbox(t *testing.T) {
	require.Equal(t, "_INBOX_ossv_find_consumers", natsgrant.OSSVFindConsumersInbox)
	rows := []struct {
		name, subscription string
		admitted           bool
	}{
		{"the Job's own inbox", "_INBOX_ossv_find_consumers.Fq3kZ.*", true},
		{"the runner's inbox", "_INBOX_ossv_find.Fq3kZ.*", false},
		{"nats.go's inbox, where other clients' replies arrive", "_INBOX.Fq3kZ.*", false},
		{"the JetStream reader's inbox", "_INBOX_legion_jsread.x.*", false},
		{"a token under the reply root", "_INBOX_envoy.x.*", false},
		{"a session's delivery channel", "notifications.envoy.deliver.ses_a", false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			require.Equal(t, row.admitted, subscribes(t, natsgrant.OSSVFindConsumers(), row.subscription),
				"OSSVFindConsumers() admits a subscription to %q", row.subscription)
		})
	}
	t.Run("control: a grant of nats.go's inbox admits its row", func(t *testing.T) {
		require.True(t, subscribes(t, natsgrant.Daemon(), "_INBOX.Fq3kZ.*"))
	})
}

func topologyPublish(t *testing.T) []string {
	t.Helper()
	publish := []string{"$JS.API.INFO"}
	for _, store := range topology.Declared() {
		var stream string
		switch {
		case store.Stream != nil && store.Bucket == nil && store.Object == nil:
			stream = store.Stream.Name
		case store.Bucket != nil && store.Stream == nil && store.Object == nil:
			stream = "KV_" + store.Bucket.Bucket
		case store.Object != nil && store.Stream == nil && store.Bucket == nil:
			stream = "OBJ_" + store.Object.Bucket
		default:
			require.FailNow(t, "a declared row must set exactly one kind", "%+v", store)
		}
		require.NotEmpty(t, stream, "a row of topology.Declared() names no stream: %+v", store)
		publish = append(publish, "$JS.API.STREAM.INFO."+stream, "$JS.API.STREAM.CREATE."+stream, "$JS.API.STREAM.UPDATE."+stream)
		for _, consumer := range store.Consumers {
			durable := consumer.Config.Durable
			require.NotEmpty(t, durable, "a declared consumer of %s names no durable", stream)
			publish = append(publish,
				"$JS.API.CONSUMER.INFO."+stream+"."+durable,
				"$JS.API.CONSUMER.CREATE."+stream+"."+durable,
				"$JS.API.CONSUMER.CREATE."+stream+"."+durable+".>",
			)
		}
	}
	publish = append(publish, "$JS.API.STREAM.INFO.KV_envoy_privacy_answer")
	publish = append(publish, topologyLogCalls()...)
	return append(publish, leftoverCalls()...)
}

func leftoverCalls() []string {
	return []string{"$JS.API.STREAM.INFO.ENVOY_CI_REVISIONS", "$JS.API.STREAM.DELETE.ENVOY_CI_REVISIONS", "$JS.API.CONSUMER.INFO.ENVOY_CI_REVISIONS.dispatch-ci-revisions"}
}

func topologyLogCalls() []string {
	calls := []string{"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", "$JS.API.STREAM.UPDATE.ENVOY_NOTIFICATIONS"}
	for slice := range 8 {
		for _, reader := range []string{"fanout-log-", "fanout-oldlog-"} {
			durable := "ENVOY_NOTIFICATIONS." + reader + strconv.Itoa(slice)
			calls = append(calls, "$JS.API.CONSUMER.INFO."+durable, "$JS.API.CONSUMER.CREATE."+durable, "$JS.API.CONSUMER.CREATE."+durable+".>")
		}
	}
	return calls
}

// If this test fails because it is brittle, delete it.
func TestTheTopologyGrantChangesOnlyTheDeclaredStreamsAndTheLogAndDeletesOnlyTheLeftover(t *testing.T) {
	grant := natsgrant.Topology()
	require.Equal(t, "_INBOX_envoy._topology", natsgrant.TopologyInbox)
	require.Equal(t, topologyPublish(t), grant.Publish, "Topology() publish")
	require.Contains(t, grant.Publish, "$JS.API.STREAM.UPDATE.KV_envoy_private_projects", "the walk of the table reached no bucket")
	require.Contains(t, grant.Publish, "$JS.API.CONSUMER.CREATE.ENVOY_CI_EVENTS.clickhouse-ci.>", "the walk of the table reached no consumer")
	require.Contains(t, grant.Publish, "$JS.API.STREAM.CREATE.OBJ_envoy_intake_bodies")
	require.Contains(t, grant.Publish, "$JS.API.CONSUMER.CREATE.ENVOY_INTAKE_DELIVERIES.envoy-intake-github.>")
	require.Contains(t, grant.Publish, "$JS.API.CONSUMER.CREATE.ENVOY_INTAKE_DELIVERIES.envoy-intake-slack.>")
	require.Equal(t, []string{"_INBOX_envoy._topology.>"}, grant.Subscribe, "Topology() subscribe")
	require.Empty(t, grant.PublishDeny, "Topology() publish deny")
	require.Empty(t, grant.SubscribeDeny, "Topology() subscribe deny")
	var log []string
	for _, entry := range slices.Concat(grant.Publish, grant.Subscribe) {
		if strings.Contains(entry, "ENVOY_NOTIFICATIONS") {
			log = append(log, entry)
		}
	}
	require.Equal(t, topologyLogCalls(), log, "what Topology() may do on the notification stream")
	forbidden := []string{
		"$JS.API.STREAM.CREATE.ENVOY_NOTIFICATIONS",
		"$JS.API.STREAM.INFO.KV_envoy_interests",
		"$JS.API.STREAM.CREATE.KV_envoy_interests",
		"$JS.API.STREAM.UPDATE.KV_envoy_interests",
		"$JS.API.STREAM.CREATE.KV_envoy_privacy_answer",
		"$JS.API.STREAM.UPDATE.KV_envoy_privacy_answer",
		"$JS.API.STREAM.INFO.ENVOY_UNDECLARED",
		"$JS.API.STREAM.CREATE.ENVOY_UNDECLARED",
		"$JS.API.STREAM.UPDATE.ENVOY_UNDECLARED",
		"$JS.API.STREAM.DELETE.*",
		"$JS.API.STREAM.PURGE.*",
		"$JS.API.CONSUMER.CREATE.ENVOY_CI_EVENTS.other",
		"$JS.API.CONSUMER.CREATE.ENVOY_CI_EVENTS.other.>",
		"$JS.API.CONSUMER.CREATE.ENVOY_INTAKE_DELIVERIES.other",
		"$JS.API.CONSUMER.CREATE.ENVOY_INTAKE_DELIVERIES.other.>",
		"$JS.API.CONSUMER.CREATE.OBJ_envoy_intake_bodies.>",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.other",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.other.>",
		"$JS.API.CONSUMER.DELETE.>",
		"$JS.API.CONSUMER.MSG.NEXT.>",
		"$JS.API.DIRECT.GET.>",
		"$JS.API.STREAM.MSG.GET.*",
		"notifications.>",
	}
	require.Equal(t, []string{"$JS.API.STREAM.DELETE.ENVOY_CI_REVISIONS collides with $JS.API.STREAM.DELETE.*"}, collisions(grant, forbidden),
		"Topology() publishes a subject past the declared stores and the leftover")
	requireTheWholeJetStreamAPICollides(t, forbidden)
}

// If this test fails because it is brittle, delete it.
func TestEveryReplyPrefixIsUnderTheReplyRoot(t *testing.T) {
	require.Equal(t, "_INBOX_envoy", natsgrant.ReplyRoot)
	export := natsgrant.ReplyRoot + ".>"
	session, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	frontier, err := natsgrant.ProofFrontier([]string{"EXAMPLE"})
	require.NoError(t, err)
	wakes, err := natsgrant.WakeAdvisories(jetStreamWord, []string{"legion-go-EXAMPLE-wake"})
	require.NoError(t, err)
	rows := []struct {
		name         string
		grant        natsgrant.Permissions
		prefix       string
		transitional []string
	}{
		{"listener", natsgrant.Listener("m", storeWords), "", []string{"_INBOX.>"}},
		{"dispatch", natsgrant.Dispatch("m", storeWords), natsgrant.DispatchOutboxInbox("m"), []string{"_INBOX.>"}},
		{"host", natsgrant.Host("m"), "", []string{"_INBOX.>"}},
		{"daemon", natsgrant.Daemon(), "", []string{"_INBOX.>"}},
		{"session pattern", natsgrant.SessionPattern(), "", nil},
		{"session", session, "", nil},
		{"measure", natsgrant.Measure(), natsgrant.MeasureInbox, []string{"_INBOX_envoy_measure.>"}},
		{"jsread", natsgrant.JSRead(), "", []string{"_INBOX_legion_jsread.>"}},
		{"proof-frontier", frontier, "", []string{"_INBOX_proof_frontier.>"}},
		{"stepdown", natsgrant.StepDown(), "", []string{"_INBOX_envoy_stepdown.>"}},
		{"ossv-find", natsgrant.OSSVFind(), "", []string{"_INBOX_ossv_find.>"}},
		{"ossv-find-consumers", natsgrant.OSSVFindConsumers(), "", []string{"_INBOX_ossv_find_consumers.>"}},
		{"topology", natsgrant.Topology(), natsgrant.TopologyInbox, nil},
		{"operator", natsgrant.Operator(natsgrant.OperatorPhaseReleased), natsgrant.OperatorInbox, nil},
		{"intake receiver", natsgrant.IntakeReceiver(), bus.IntakeReceiverInbox, nil},
		{"broker-wake", natsgrant.BrokerWake(), bus.BrokerWakeInbox, nil},
		{"consumer-age", natsgrant.ConsumerAge(), natsgrant.ConsumerAgeInbox, nil},
		{"consumer-drill", natsgrant.ConsumerDrill(), natsgrant.ConsumerDrillInbox, nil},
		{"capture-read", natsgrant.CaptureRead(), natsgrant.CaptureReadInbox, nil},
		{"session-watch", natsgrant.SessionWatch(), natsgrant.SessionWatchInbox, nil},
		{"wake-advisories", wakes, "", []string{natslayout.WakeAdvisoriesInbox() + ".>"}},
		{"role-storage", natsgrant.RoleStorage(), natsgrant.RoleStorageInbox, nil},
		{"audit-drill", natsgrant.AuditDrill(), natsgrant.AuditDrillInbox, nil},
		{"audit-drill-control", natsgrant.AuditDrillControl(), natsgrant.AuditDrillControlInbox, nil},
		{"catchup-store", natsgrant.CatchupStore(), natsgrant.CatchupStoreInbox, nil},
		{"catchup-answer", natsgrant.CatchupAnswer(), natsgrant.CatchupAnswerInbox, nil},
		{"hold-census", natsgrant.HoldCensus(), natsgrant.HoldCensusInbox, nil},
		{"connection-cut", natsgrant.ConnectionCut(), natsgrant.ConnectionCutInbox, nil},
		{"fanout", natsgrant.Fanout(), natsgrant.FanoutInbox, nil},
		{"fanout-answer", natsgrant.FanoutAnswer(), "", nil},
		{"clickhouse", natsgrant.ClickHouse(), "", []string{"_INBOX.>"}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			require.Empty(t, outsideTheRoot(row.grant, row.transitional),
				"%s subscribes these reply inboxes outside the reply root %q", row.name, natsgrant.ReplyRoot)
			for _, entry := range row.transitional {
				require.Contains(t, row.grant.Subscribe, entry,
					"%s's row names %q, which its grant does not subscribe; drop it from the row", row.name, entry)
				require.False(t, natsserver.SubjectMatchesFilter(entry, export),
					"%s's transitional subscribe %q is under the root; drop it from the row", row.name, entry)
			}
			if row.prefix == "" {
				return
			}
			subscription, reply := row.prefix+".Fq3kZ.*", row.prefix+".Fq3kZ.7"
			require.True(t, strings.HasPrefix(row.prefix, natsgrant.ReplyRoot+"."),
				"%s's prefix %q is not under the reply root %q", row.name, row.prefix, natsgrant.ReplyRoot)
			require.True(t, natsserver.SubjectMatchesFilter(reply, export),
				"the reply root's export %s does not reach %s's reply %q", export, row.name, reply)
			require.True(t, admitsPlain(row.grant, subscription),
				"%s's grant does not admit its own inbox's subscription %q", row.name, subscription)
		})
	}
	t.Run("control: the step-down grant without its row's listing names its prefix", func(t *testing.T) {
		require.Equal(t, []string{"_INBOX_envoy_stepdown.>"}, outsideTheRoot(natsgrant.StepDown(), nil))
	})
}

func outsideTheRoot(grant natsgrant.Permissions, transitional []string) []string {
	var outside []string
	for _, entry := range grant.Subscribe {
		if strings.HasPrefix(entry, "_INBOX") && !strings.HasPrefix(entry, natsgrant.ReplyRoot+".") && !slices.Contains(transitional, entry) {
			outside = append(outside, entry)
		}
	}
	return outside
}

func TestTheReportSubjectOfEachProjectIsAListenersAndNoSessions(t *testing.T) {
	listener := natsgrant.FamilyDeny(natsgrant.Listener("m", storeWords), natsgrant.FamilyGrantListener)
	session, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	for _, subject := range []string{bus.LegionReportSubject("PRIV"), bus.LegionReportSubject("INFRA")} {
		require.False(t, allowsSomeOf(session, subject), "Session publishes %s", subject)
		require.True(t, allowsSomeOf(listener, subject), "Listener does not publish %s", subject)
	}
}

// If this test fails because it is brittle, delete it.
func TestSessionGrantNamesOnlyItsOwnSession(t *testing.T) {
	grant, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	require.Equal(t, natsgrant.Permissions{
		Publish:   []string{"_INBOX.*.ses_a.>", contracts.AgentStreamFramesSubject("ses_a"), "envoy.acp.ses_a.up.*"},
		Subscribe: []string{bus.DeliverSubject("ses_a"), contracts.AgentStreamControlSubject("ses_a"), "envoy.acp.ses_a.open", "envoy.acp.ses_a.down.*"},
	}, grant)
	require.Equal(t, bus.SessionReplies("ses_a"), grant.Publish[0])
	require.Equal(t, "_INBOX.>", natsgrant.SessionPattern().Publish[0], "the shared pattern keeps every reply inbox")
	for _, id := range []string{"a.b", "*", ">", "", "a b", "a\tb", "a\x00b", "a\xffb"} {
		_, err := natsgrant.Session(id)
		require.ErrorContains(t, err, strconv.Quote(id), "Session(%q)", id)
		require.False(t, natsgrant.SessionToken(id), "SessionToken(%q)", id)
	}
	require.True(t, natsgrant.SessionToken("ses_a"))
}

func TestServiceMachineIDIsAnIDAnEntryCanName(t *testing.T) {
	for _, id := range []string{"envoy-hub", "envoy.hub"} {
		require.True(t, natsgrant.ServiceMachineID(id), "ServiceMachineID(%q)", id)
	}
	for _, id := range []string{"a b", "a*", "a>", "a/b", "a=b", "-", "", "a\x00b"} {
		require.False(t, natsgrant.ServiceMachineID(id), "ServiceMachineID(%q)", id)
	}
	for _, id := range []string{"a/b", "a=b", "-"} {
		require.True(t, natsgrant.MachineIDToken(id), "MachineIDToken(%q)", id)
	}
}

func TestDispatchMachineIDIsAnIDWhoseOutboxInboxTheServerNamesAsItIs(t *testing.T) {
	for _, id := range []string{"dispatch-local", "host.example", `host\1`, "host/1", "hôte", "ci-repairs-b"} {
		require.Empty(t, natsgrant.DispatchMachineIDRefusal(id), "DispatchMachineIDRefusal(%q)", id)
	}
	const noToken = "holds a wildcard, a space or a control character"
	const misquoted = "holds a double quote, a character that does not print or a byte that is not UTF-8, so the outbox could not read the server's refusal of its inbox"
	for _, row := range []struct {
		id, refusal string
		token       bool
	}{
		{id: "", refusal: "is empty"},
		{id: "a b", refusal: noToken},
		{id: "a*", refusal: noToken},
		{id: "a>", refusal: noToken},
		{id: "a\tb", refusal: noToken},
		{id: "a\x00b", refusal: noToken},
		{id: "host%2e1", refusal: "holds '%', which starts an escape in the listener's NATS names, so another machine id can give the same names", token: true},
		{id: strings.Repeat("a", 250), refusal: "makes the durable name listener-<id> 259 bytes long, over NATS's 255-byte limit for a consumer name", token: true},
		{id: "ci-repairs", refusal: "makes the durable name listener-ci-repairs, which the CI repair reader owns", token: true},
		{id: `host"1`, refusal: misquoted, token: true},
		{id: "host\u200b1", refusal: misquoted, token: true},
		{id: "host\xff1", refusal: misquoted, token: true},
	} {
		t.Run(strconv.Quote(row.id), func(t *testing.T) {
			require.Equal(t, row.token, natsgrant.MachineIDToken(row.id), "MachineIDToken(%q)", row.id)
			require.Equal(t, row.refusal, natsgrant.DispatchMachineIDRefusal(row.id), "DispatchMachineIDRefusal(%q)", row.id)
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestNamesSystemSubject(t *testing.T) {
	for _, entry := range []string{
		"$SYS.REQ.USER.AUTH",
		"$SYS.>",
		">",
		"*.REQ.USER.AUTH",
		"*.>",
		"$SYS.REQ.USER.AUTH envoy-auth",
		">\tenvoy-auth",
		"$SYS.REQ.USER.AUTH\tenvoy-auth",
		">\u00a0envoy-auth",
	} {
		for _, p := range []natsgrant.Permissions{
			{Publish: []string{"_INBOX.>", entry}},
			{Subscribe: []string{"notifications.envoy.deliver.ses_a", entry}},
		} {
			got, found := natsgrant.NamesSystemSubject(p)
			require.True(t, found, "%q in %v", entry, p)
			require.Equal(t, entry, got)
		}
	}
	grants := grantTable(t)
	grants["KVWrite"] = natsgrant.Permissions{Publish: natsgrant.KVWrite(bus.CIStateBucket)}
	for name, grant := range grants {
		require.NotEmpty(t, slices.Concat(grant.Publish, grant.Subscribe), name)
		want := map[string][]string{
			"HoldCensus()":    {"$SYS.REQ.SERVER.PING.CONNZ", "$SYS.REQ.SERVER.PING.ACCOUNTZ", "$SYS.REQ.SERVER.PING.JSZ", "$SYS.REQ.SERVER.*.KICK"},
			"ConnectionCut()": {"$SYS.REQ.SERVER.PING.CONNZ", "$SYS.REQ.SERVER.*.KICK"},
			"RoleService()":   {"$SYS.REQ.USER.INFO"},
			"RoleStorage()":   {"$SYS.REQ.USER.INFO"},
			"CatchupAnswer()": {"$SYS.REQ.USER.INFO"},
			"Fanout()":        {"$SYS.REQ.USER.INFO"},
		}[name]
		var system []string
		for _, entry := range slices.Concat(grant.Publish, grant.Subscribe) {
			if _, names := natsgrant.NamesSystemSubject(natsgrant.Permissions{Publish: []string{entry}}); names {
				system = append(system, entry)
			}
		}
		require.Equal(t, want, system, name)
		_, found := natsgrant.NamesSystemSubject(grant)
		require.Equal(t, name == "HoldCensus()" || name == "ConnectionCut()", found, name)
	}
	require.Equal(t, []string{natsgrant.HoldCensusInbox + ".>"}, grants["HoldCensus()"].Subscribe)
	for name, widened := range map[string]natsgrant.Permissions{"RoleStorage()": natsgrant.RoleStorage(), "CatchupAnswer()": natsgrant.CatchupAnswer(), "Fanout()": natsgrant.Fanout()} {
		widened.Publish = append(widened.Publish, "$SYS.REQ.SERVER.PING.CONNZ")
		_, found := natsgrant.NamesSystemSubject(widened)
		require.True(t, found, "%s with another system request passes", name)
	}
	_, found := natsgrant.NamesSystemSubject(natsgrant.FamilyDeny(natsgrant.RoleStorage(), natsgrant.FamilyGrantRoleStorage))
	require.False(t, found, "the role storage grant with the denies of its hub is refused")
	loosened := natsgrant.RoleStorage()
	loosened.PublishDeny = nil
	_, found = natsgrant.NamesSystemSubject(loosened)
	require.True(t, found, "the role storage grant without its deny passes")
}

// Not parallel: testing.AllocsPerRun counts each value that the process makes.
func TestALoginThatNamesNoSystemSubjectBuildsNoOtherGrant(t *testing.T) {
	session, err := natsgrant.Session("01a294ea-93f5-736f-bfff-c003ea7fcb8f")
	if err != nil {
		t.Fatal(err)
	}
	entries := float64(len(session.Publish) + len(session.Subscribe))
	if made := testing.AllocsPerRun(100, func() { natsgrant.NamesSystemSubject(session) }); made > entries {
		t.Errorf("the guard makes %.0f values for a session's %.0f rights; want one for each at most, since each sign-in passes it", made, entries)
	}
}

var tableProjects = []string{"PRIV"}

var storeWords = natslayout.StoreAccountWords()

var jetStreamWord = natslayout.AccountWord(natslayout.JetStreamAccount)

const tableDaemonAccount = "system:serviceaccount:example:daemon-priv"

func grantTable(t *testing.T) map[string]natsgrant.Permissions {
	t.Helper()
	grants, err := natsgrant.Grants("ses_a", []string{"example-host-a", "example-dispatch", "example-hub"}, tableProjects, storeWords, jetStreamWord, tableDaemonAccount)
	require.NoError(t, err)
	return grants
}

func undeclaredStreamChanges(grant natsgrant.Permissions, declared []string) []string {
	var found []string
	for _, entry := range grant.Publish {
		if !natsserver.SubjectsCollide(entry, "$JS.API.STREAM.CREATE.*") && !natsserver.SubjectsCollide(entry, "$JS.API.STREAM.UPDATE.*") {
			continue
		}
		if slices.ContainsFunc(declared, func(stream string) bool {
			return entry == "$JS.API.STREAM.CREATE."+stream || entry == "$JS.API.STREAM.UPDATE."+stream
		}) || admits(grant.PublishDeny, entry) {
			continue
		}
		found = append(found, entry)
	}
	return found
}

func listenerStreamOwners() []string {
	var names []string
	for _, id := range []string{"example-host-a", "example-dispatch", "example-hub"} {
		for _, grant := range []string{"Listener", "WebhookListener", "Dispatch", "DispatchListener"} {
			names = append(names, grant+"("+id+")")
		}
	}
	return names
}

// A grant that holds the create or the update of a stream outside topology.Declared() can give
// that stream a configuration whose source is a declared stream, ENVOY_CI_EVENTS among them, and
// read the copies through any read of that stream it holds (the comment on natsgrant.Measure).
// This indirect read stays open until the production cut. This inventory names, for each row of
// grantTable that holds such a call (undeclaredStreamChanges), the cut that removes stream creates
// and updates from serving grants in production and in the grant table. The held operator keeps
// those calls: after the cut it alone makes and changes such a stream, inside a writer hold that
// refuses every other client. Topology() keeps its stream calls too. Of these it holds the log's update
// alone, for the lanes that it adds, and it reads no message of any stream. Host() holds none at all
// (TestOnlyAStreamsOwnersMayCreateUpdateOrRestoreIt). So a grant that gains such a call, or one that
// loses its last, fails here, naming it. It asserts no read: whether a read through such a source
// succeeds is no claim of it. The control is the reader itself: a wildcard over the JetStream API or
// over the stream token, and an undeclared stream's name, count; a declared stream's create, a
// stream's info, a consumer's create and an entry a deny covers whole do not.
// If this test fails because it is brittle, delete it.
func TestEachGrantThatCanSourceADeclaredStreamNamesTheCutThatRemovesIt(t *testing.T) {
	var declared []string
	for _, store := range topology.Declared() {
		declared = append(declared, store.Name())
	}
	require.Contains(t, declared, "ENVOY_CI_EVENTS")
	const (
		cut  = "dispatch://INFRA-8495's cut in production; dispatch://INFRA-7052's task s-grant-cut in natsgrant"
		kept = "no cut: after it the held operator alone makes and changes such a stream, inside a writer hold, and R7 excepts it"
		job  = "no cut: the topology Job adds lanes to the log and reads no message"
	)
	want := map[string]string{"Operator(held)": kept, "OperatorHeldIn(ENVOY_NOTIFICATIONS)": kept, "Topology()": job}
	for _, name := range listenerStreamOwners() {
		want[name] = cut
	}
	grants := grantTable(t)
	_, walked := grants["Topology()"]
	require.True(t, walked, "grantTable lists no Topology(), so this walk would not read it")
	got := map[string][]string{}
	for name, grant := range grants {
		if found := undeclaredStreamChanges(grant, declared); len(found) > 0 {
			got[name] = found
		}
	}
	require.Equal(t, []string{"$JS.API.STREAM.UPDATE.ENVOY_NOTIFICATIONS"}, got["Topology()"], "what Topology() creates or updates outside topology.Declared()")
	for name, entries := range got {
		_, named := want[name]
		require.True(t, named, "%s creates or updates a stream outside topology.Declared() (%q), and this inventory names no cut that removes it", name, entries)
	}
	for name, removedBy := range want {
		_, holds := got[name]
		require.True(t, holds, "the inventory names %s (%s), which creates or updates no stream outside topology.Declared(): drop its row", name, removedBy)
	}
	t.Run("control: the reader", func(t *testing.T) {
		require.Equal(t,
			[]string{"$JS.API.>", "$JS.API.STREAM.UPDATE.*", "$JS.API.STREAM.CREATE.ENVOY_NOTIFICATIONS"},
			undeclaredStreamChanges(natsgrant.Permissions{Publish: []string{
				"$JS.API.>",
				"$JS.API.STREAM.UPDATE.*",
				"$JS.API.STREAM.CREATE.ENVOY_NOTIFICATIONS",
				"$JS.API.STREAM.UPDATE.ENVOY_CI_EVENTS",
				"$JS.API.STREAM.INFO.*",
				"$JS.API.CONSUMER.CREATE.>",
			}}, declared))
		require.Empty(t, undeclaredStreamChanges(natsgrant.Permissions{
			Publish:     []string{"$JS.API.STREAM.UPDATE.ENVOY_NOTIFICATIONS"},
			PublishDeny: []string{"$JS.API.STREAM.>"},
		}, declared))
	})
}

var copiedBuckets = []string{"envoy_ci_state"}

func operatorReleased() []string {
	publish := []string{
		"$JS.API.INFO",
		"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS",
		"$JS.API.STREAM.INFO.ENVOY_CI_COPIES",
		"$JS.API.CONSUMER.INFO.ENVOY_CI_COPIES.dispatch-ci",
	}
	for _, b := range copiedBuckets {
		publish = append(publish, "$JS.API.STREAM.INFO.KV_"+b)
	}
	return append(publish,
		"$JS.API.STREAM.LEADER.STEPDOWN.ENVOY_NOTIFICATIONS",
		"$JS.API.STREAM.LEADER.STEPDOWN.ENVOY_MAILBOXES",
		"$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS",
		"$JS.API.STREAM.MSG.GET.ENVOY_MAILBOXES",
		"$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.sign.*",
		"$KV.envoy_fanout.sign.*",
		"envoy.catchup.v1.report.operator",
		"envoy.catchup.v1.give_again.operator",
		"envoy.catchup.v1.set_place.operator",
		"$JS.API.CONSUMER.NAMES.ENVOY_NOTIFICATIONS",
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.*",
		"$JS.API.STREAM.INFO.ENVOY_MEASURE",
	)
}

func operatorPrepare() []string {
	return append(operatorReleased(),
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.*",
		"$JS.API.STREAM.INFO.KV_legion_agents",
		"$JS.API.STREAM.INFO.KV_envoy_dpop_proofs",
		"$JS.API.STREAM.INFO.KV_envoy_webhook_redelivery",
	)
}

func operatorHeld() []string {
	publish := append(operatorPrepare(),
		"$JS.API.STREAM.CREATE.ENVOY_HOLD_BARRIER",
		"$JS.API.STREAM.DELETE.ENVOY_HOLD_BARRIER",
		"$JS.API.STREAM.LIST",
		"$JS.API.STREAM.NAMES",
		"$JS.API.CONSUMER.LIST.*",
		"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.*",
		"$JS.API.STREAM.CREATE.ENVOY_MEASURE",
	)
	for _, b := range copiedBuckets {
		publish = append(publish,
			"$JS.API.STREAM.CREATE.KV_"+b,
			"$JS.API.STREAM.UPDATE.KV_"+b,
			"$JS.API.STREAM.DELETE.KV_"+b,
			"$JS.API.STREAM.SNAPSHOT.KV_"+b,
			"$JS.SNAPSHOT.ACK.KV_"+b+".>",
			"$JS.API.STREAM.RESTORE.KV_"+b,
			"$JS.SNAPSHOT.RESTORE.KV_"+b+".*",
			"$KV."+b+".hold.barrier.*",
		)
	}
	publish = append(publish,
		"$JS.API.STREAM.CREATE.ENVOY_NOTIFICATIONS",
		"$JS.API.STREAM.CREATE.KV_legion_agents",
		"$JS.API.STREAM.CREATE.KV_envoy_dpop_proofs",
		"$JS.API.STREAM.CREATE.KV_envoy_webhook_redelivery",
		"$JS.API.STREAM.UPDATE.ENVOY_NOTIFICATIONS",
		"$JS.API.STREAM.UPDATE.KV_legion_agents",
		"$JS.API.STREAM.UPDATE.KV_envoy_dpop_proofs",
		"$JS.API.STREAM.UPDATE.KV_envoy_webhook_redelivery",
		"$JS.API.STREAM.DELETE.*",
		"$JS.API.CONSUMER.DELETE.*.*",
		"$JS.API.STREAM.MSG.GET.ENVOY_CI_COPIES",
		"$JS.API.STREAM.PURGE.ENVOY_CI_COPIES",
	)
	for _, s := range []string{"ENVOY_NOTIFICATIONS", "KV_legion_agents", "KV_envoy_dpop_proofs", "KV_envoy_webhook_redelivery"} {
		publish = append(publish,
			"$JS.API.STREAM.SNAPSHOT."+s,
			"$JS.SNAPSHOT.ACK."+s+".>",
			"$JS.API.STREAM.RESTORE."+s,
			"$JS.SNAPSHOT.RESTORE."+s+".*",
		)
	}
	return append(publish,
		"notifications.envoy.hold.barrier",
		"notifications.envoy.mailbox.hold.barrier",
		"notifications.envoy.mailbox.role.0.hold.barrier",
		"notifications.envoy.mailbox.role.1.hold.barrier",
		"notifications.envoy.mailbox.role.2.hold.barrier",
		"notifications.envoy.mailbox.role.3.hold.barrier",
		"$JS.API.STREAM.PURGE.ENVOY_ROLE_MAILBOXES_0",
		"$JS.API.STREAM.PURGE.ENVOY_ROLE_MAILBOXES_1",
		"$JS.API.STREAM.PURGE.ENVOY_ROLE_MAILBOXES_2",
		"$JS.API.STREAM.PURGE.ENVOY_ROLE_MAILBOXES_3",
		"notifications.envoy.agentinput.cut",
		"$KV.envoy_role_leases.accounts.moved",
	)
}

// If this test fails because it is brittle, delete it.
func TestOperatorIsExactly(t *testing.T) {
	inbox := []string{"_INBOX_envoy._operator.>"}
	withoutSigns := func(publish []string) []string {
		return slices.DeleteFunc(publish, func(call string) bool { return call == "$KV.envoy_fanout.sign.*" })
	}
	for phase, want := range map[natsgrant.OperatorPhase][]string{
		natsgrant.OperatorPhaseReleased: append(operatorReleased(), roleServiceStoreDeletes()...),
		natsgrant.OperatorPhasePrepare:  append(operatorPrepare(), roleServiceStoreDeletes()...),
		natsgrant.OperatorPhaseHeld:     operatorHeld(),
		"paused":                        withoutSigns(operatorReleased()),
	} {
		got := natsgrant.Operator(phase)
		for _, entry := range got.Publish {
			require.Contains(t, want, entry, "Operator(%s) publishes %q, which the plan's list does not hold", phase, entry)
		}
		for _, entry := range want {
			require.Contains(t, got.Publish, entry, "Operator(%s) does not publish %q, which the plan's list holds", phase, entry)
		}
		require.Equal(t, natsgrant.Permissions{Publish: want, Subscribe: inbox}, got, "Operator(%s)", phase)
	}
	require.Equal(t, natsgrant.Permissions{Publish: withoutSigns(operatorPrepare()), Subscribe: inbox}, natsgrant.HeldClientsOperator())
	require.Equal(t, natsgrant.Permissions{
		Publish:   []string{"_ENVOY_HOLD_PROBE.none"},
		Subscribe: []string{"_ENVOY_HOLD_PROBE.none"},
	}, natsgrant.HoldProbe())
	require.Equal(t, "_INBOX_envoy._operator", natsgrant.OperatorInbox)
	require.Equal(t, "ENVOY_HOLD_BARRIER", natsgrant.HoldBarrierStream)
}

var streamConfigurationCalls = []string{
	"$JS.API.STREAM.CREATE.>",
	"$JS.API.STREAM.UPDATE.>",
	"$JS.API.STREAM.DELETE.>",
	"$JS.API.STREAM.RESTORE.>",
}

func streamConfigurationEntries(publish []string) []string {
	return streamWriters(natsgrant.Permissions{Publish: publish})
}

func streamWriters(p natsgrant.Permissions) []string {
	var entries []string
	for _, entry := range p.Publish {
		if slices.ContainsFunc(streamConfigurationCalls, func(call string) bool {
			return natsserver.SubjectsCollide(entry, call) && !slices.ContainsFunc(p.PublishDeny, func(deny string) bool { return natsserver.SubjectMatchesFilter(call, deny) })
		}) {
			entries = append(entries, entry)
		}
	}
	return entries
}

func TestForCalloutLeavesNoStreamCallButTheDrillsDelete(t *testing.T) {
	var offenders []string
	operator := 0
	for name, grant := range grantTable(t) {
		if strings.HasPrefix(name, "Operator(") {
			operator++
			continue
		}
		for _, entry := range streamWriters(natsgrant.ForCallout(grant)) {
			offenders = append(offenders, name+": "+entry)
		}
	}
	require.Equal(t, 3, operator, "the table holds no row for each of the operator's three phases")
	slices.Sort(offenders)
	require.Equal(t, []string{
		"AuditDrill(): $JS.API.STREAM.DELETE.audit/drill",
		"AuditDrillControl(): $JS.API.STREAM.DELETE.audit/drill",
	}, offenders, "the grants that hold a stream create, update, delete or restore once ForCallout narrowed them")
}

func TestForCalloutKeepsEveryOtherCall(t *testing.T) {
	for name, grant := range grantTable(t) {
		answered := natsgrant.ForCallout(grant)
		removed := slices.DeleteFunc(streamConfigurationEntries(grant.Publish), func(entry string) bool {
			return entry == "$JS.API.STREAM.DELETE.audit/drill"
		})
		kept := slices.DeleteFunc(slices.Clone(grant.Publish), func(entry string) bool { return slices.Contains(removed, entry) })
		require.Equal(t, kept, answered.Publish, "%s publish", name)
		require.Equal(t, grant.Subscribe, answered.Subscribe, "%s subscribe", name)
		require.Equal(t, grant.PublishDeny, answered.PublishDeny, "%s publish deny", name)
		require.Equal(t, grant.SubscribeDeny, answered.SubscribeDeny, "%s subscribe deny", name)
	}

	require.Equal(t, []string{
		"$JS.API.STREAM.INFO.KV_b",
		"$JS.API.DIRECT.GET.KV_b.>",
		"$JS.API.STREAM.MSG.GET.KV_b",
		"$KV.b.>",
		"$JS.API.CONSUMER.CREATE.KV_b.>",
		"$JS.API.CONSUMER.DELETE.KV_b.>",
		"$JS.FC.KV_b.>",
	}, natsgrant.ForCallout(natsgrant.Permissions{Publish: natsgrant.KVWrite("b")}).Publish)

	require.Equal(t, natsgrant.Measure(), natsgrant.ForCallout(natsgrant.Measure()), "the measurement job's grant holds a stream call to remove")

	wide := natsgrant.Permissions{
		Publish:     []string{"$JS.API.>", "$JS.API.STREAM.*.X", "$JS.API.STREAM.INFO.X", ">", "$JS.API.STREAM.RESTORE.X"},
		Subscribe:   []string{"_INBOX.>"},
		PublishDeny: []string{"$JS.API.STREAM.PURGE.X"},
	}
	answered := natsgrant.ForCallout(wide)
	require.Equal(t, []string{"$JS.API.>", "$JS.API.STREAM.*.X", "$JS.API.STREAM.INFO.X", ">"}, answered.Publish)
	require.Equal(t, []string{"$JS.API.STREAM.PURGE.X", "$JS.API.STREAM.CREATE.>", "$JS.API.STREAM.UPDATE.>", "$JS.API.STREAM.DELETE.>", "$JS.API.STREAM.RESTORE.>"}, answered.PublishDeny)
	require.Empty(t, streamWriters(answered), "a wide entry still reaches a stream configuration call")
	require.Equal(t, []string{"$JS.API.>", "$JS.API.STREAM.*.X", ">"}, streamWriters(natsgrant.Permissions{Publish: answered.Publish}), "the control: without its deny list the wide entries reach the calls")
	require.Equal(t, []string{"$JS.API.>", "$JS.API.STREAM.*.X", "$JS.API.STREAM.INFO.X", ">", "$JS.API.STREAM.RESTORE.X"}, wide.Publish, "ForCallout changed the grant it was given")
	answered.Subscribe[0], answered.PublishDeny[0] = "changed", "changed"
	require.Equal(t, "_INBOX.>", wide.Subscribe[0], "ForCallout's subscribe list is the grant's own")
	require.Equal(t, "$JS.API.STREAM.PURGE.X", wide.PublishDeny[0], "ForCallout's deny list is the grant's own")
}

func TestNoGrantSubscribesAKeySubject(t *testing.T) {
	const keys = "$KV.>"
	for name, grant := range grantTable(t) {
		for _, entry := range grant.Subscribe {
			fields := strings.Fields(entry)
			require.NotEmpty(t, fields, "%s subscribes a blank entry", name)
			require.False(t, natsserver.SubjectsCollide(fields[0], keys),
				"%s subscribes %q, which a key subject of some bucket (%s) matches", name, entry, keys)
		}
	}
	for _, pattern := range []string{"$KV.envoy_roles.>", "$KV.envoy_sessions.k", "$KV.*.>", ">", "*.>", "$KV.envoy_sessions.*"} {
		require.True(t, natsserver.SubjectsCollide(pattern, keys), "the rule misses %q", pattern)
	}
	for _, pattern := range []string{"_INBOX.>", "notifications.>", "$KV", "KV.envoy_roles.>"} {
		require.False(t, natsserver.SubjectsCollide(pattern, keys), "the rule refuses %q, which no key subject matches", pattern)
	}
}

func TestOnlyWritePathAndReadGrantsHoldStreamNames(t *testing.T) {
	for name, grant := range grantTable(t) {
		fn, _, _ := strings.Cut(name, "(")
		want := fn == "Listener" || fn == "WebhookListener" || fn == "Dispatch" || fn == "DispatchListener" || fn == "Host" ||
			fn == "Measure" || fn == "JSRead" || name == "Operator(held)" || fn == "OperatorHeldIn"
		require.Equal(t, want, admits(grant.Publish, streamNames), "%s publish reach of %s", name, streamNames)
	}
}
