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
	require.Equal(t, natsgrant.Permissions{
		Publish: []string{
			"$KV.envoy_presence.>",
			"$JS.API.DIRECT.GET.KV_envoy_presence.$KV.envoy_presence._read_service",
		},
		Subscribe: []string{"_INBOX_envoy._catchup_store.>"},
	}, natsgrant.CatchupStore(), "CatchupStore()")
	require.Equal(t, natsgrant.Permissions{
		Publish:   []string{"_INBOX_envoy.session.*.*.catchup.>"},
		Subscribe: []string{"envoy.catchup.v1.heartbeat.session.*.* envoy-catchup"},
	}, natsgrant.CatchupAnswer(), "CatchupAnswer()")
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

func TestTheReadServicesStorageGrantPublishesOnNoReplyAddress(t *testing.T) {
	t.Parallel()
	grant := natsgrant.CatchupStore()
	for _, answers := range []string{"_INBOX.>", "_INBOX_envoy.>", "_R_.>", "envoy.>"} {
		require.False(t, slices.ContainsFunc(grant.Publish, func(entry string) bool { return natsgrant.SubjectsOverlap(entry, answers) }), "CatchupStore() publishes under %s", answers)
	}
}

func TestTheReadServicesStorageGrantAloneWritesItsRecord(t *testing.T) {
	t.Parallel()
	for name, grant := range grantTable(t) {
		writes := slices.ContainsFunc(grant.Publish, func(entry string) bool {
			return natsgrant.SubjectsOverlap(entry, "$KV."+native.PresenceBucket+"._read_service")
		})
		require.Equal(t, name == "CatchupStore()", writes, "%s writes the read service's record of itself", name)
	}
}
