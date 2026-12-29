package natsgrant_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

func TestTheReadServicesGrantsAreExactly(t *testing.T) {
	t.Parallel()
	store := natsgrant.CatchupStore()
	require.Equal(t, []string{"_INBOX_envoy._catchup_store.>"}, store.Subscribe)
	require.ElementsMatch(t, []string{"$KV.envoy_presence.hold.barrier", "$KV.envoy_session_records.hold.barrier"}, store.PublishDeny)
	for _, subject := range []string{"$KV.envoy_session_records.session.ses_a", "notifications.envoy.list.ses_a", "$JS.API.STREAM.MSG.GET.ENVOY_MAILBOXES", "$JS.API.STREAM.INFO.KV_envoy_fanout"} {
		require.True(t, publishes(store, subject), subject)
	}
	for _, subject := range []string{"notifications.envoy.list.ses_a.other", "$KV.envoy_session_records.hold.barrier", "$KV.envoy_presence.hold.barrier", "$JS.API.STREAM.UPDATE.KV_envoy_session_records", "_INBOX_envoy.session.ses_a.c.catchup.a"} {
		require.False(t, publishes(store, subject), subject)
	}
	answer := natsgrant.CatchupAnswer()
	require.ElementsMatch(t, []string{"_INBOX_envoy.session.*.*.catchup.>"}, answer.Publish)
	require.Contains(t, answer.Subscribe, "envoy.catchup.v1.heartbeat.session.*.*")
	require.Contains(t, answer.Subscribe, "envoy.catchup.v1.heartbeat.session.*.* envoy-catchup")
}

func storedSubjects() []string {
	stored := append([]string{"$KV.>", "$O.>", "$JS.>"}, bus.StreamCarriedSubjects()...)
	for _, store := range topology.Declared() {
		stored = append(stored, store.Config().Subjects...)
	}
	return stored
}

func reachesAStore(grant natsgrant.Permissions) []string {
	return slices.DeleteFunc(slices.Clone(grant.Publish), func(entry string) bool {
		return !slices.ContainsFunc(storedSubjects(), func(stored string) bool { return natsgrant.SubjectsOverlap(entry, stored) })
	})
}

func TestNoAnswerOfTheReadServiceReachesAStore(t *testing.T) {
	t.Parallel()
	require.Empty(t, reachesAStore(natsgrant.CatchupAnswer()), "CatchupAnswer() publishes on a subject that a store keeps")
	for _, kept := range []string{"$KV." + native.PresenceBucket + ".ses_a.a1", "notifications.agent.ses_a", ">"} {
		grant := natsgrant.CatchupAnswer()
		grant.Publish = append(grant.Publish, kept)
		require.Equal(t, []string{kept}, reachesAStore(grant), "control: a grant that reaches a store")
	}
}

func TestTheReadServicesStorageGrantAloneWritesItsRecord(t *testing.T) {
	t.Parallel()
	for name, grant := range grantTable(t) {
		writes := slices.ContainsFunc(grant.Publish, func(entry string) bool {
			return natsgrant.SubjectsOverlap(entry, "$KV."+native.PresenceBucket+"."+native.ReadServiceKey)
		})
		require.Equal(t, name == "CatchupStore()", writes, "%s writes the read service's record of itself", name)
	}
}
