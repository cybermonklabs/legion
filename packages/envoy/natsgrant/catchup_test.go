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
		Subscribe: []string{"envoy.catchup.v1.heartbeat.session.*.*", "envoy.catchup.v1.heartbeat.session.*.* envoy-catchup"},
	}, natsgrant.CatchupAnswer(), "CatchupAnswer()")
}

func TestNoAnswerOfTheReadServiceReachesAStore(t *testing.T) {
	t.Parallel()
	stored := storedByStream(t)
	require.Empty(t, storedBy(natsgrant.CatchupAnswer(), stored), "CatchupAnswer() publishes on a subject that a store keeps")
	mail := topology.RoleMailStreamOf("ACME", "reviewer")
	for kept, stream := range map[string]string{
		"$KV." + native.PresenceBucket + ".ses_a.a1": "KV_" + native.PresenceBucket,
		"notifications.agent.ses_a":                  bus.Stream,
		native.SessionMailboxPrefix + "ses_a.m1":     native.MailboxStream,
		mail.Prefix() + "ACME.reviewer.m1":           mail.Name(),
	} {
		grant := natsgrant.CatchupAnswer()
		grant.Publish = append(grant.Publish, kept)
		require.Equal(t, []string{kept + " is stored by " + stream}, storedBy(grant, stored), "control: a grant that reaches a store")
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
