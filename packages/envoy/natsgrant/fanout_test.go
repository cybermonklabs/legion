package natsgrant_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
)

func fanoutReaderConsumers() []string {
	var consumers []string
	for slice := range 8 {
		number := strconv.Itoa(slice)
		consumers = append(consumers,
			"KV_envoy_fanout.fanout-rows-"+number,
			"ENVOY_NOTIFICATIONS.fanout-log-"+number,
			"ENVOY_NOTIFICATIONS.fanout-oldlog-"+number,
		)
	}
	return consumers
}

func TestTheFanoutGrantIsExactly(t *testing.T) {
	t.Parallel()
	publish := []string{
		"notifications.envoy.mailbox.session.>",
		"$KV.envoy_fanout.newest.*.*",
		"$KV.envoy_fanout.behind.*.*",
		"$KV.envoy_fanout.place.*",
		"$KV.envoy_fanout.owner.*",
		"$KV.envoy_fanout.sign.*",
		"$KV.envoy_fanout.loss.log",
		"$KV.envoy_fanout.loss.mailboxes",
		"$KV.envoy_fanout_liveness.*",
		"notifications.legion.wake",
		"notifications.legion.*.wake",
		"private.*.notifications.legion.*.wake",
		"$SYS.REQ.USER.INFO",
	}
	for _, stream := range []string{"ENVOY_NOTIFICATIONS", "ENVOY_MAILBOXES", "KV_envoy_fanout", "KV_envoy_fanout_liveness",
		"KV_envoy_private_projects", "KV_envoy_session_records", "KV_envoy_presence"} {
		publish = append(publish, "$JS.API.STREAM.INFO."+stream, "$JS.API.STREAM.MSG.GET."+stream)
	}
	for _, consumer := range fanoutReaderConsumers() {
		publish = append(publish, "$JS.API.CONSUMER.RESET."+consumer, "$JS.API.CONSUMER.MSG.NEXT."+consumer)
	}
	grant := natsgrant.Fanout()
	require.ElementsMatch(t, publish, grant.Publish)
	require.Equal(t, []string{"_INBOX_envoy._fanout.>"}, grant.Subscribe)
	require.Empty(t, grant.PublishDeny)
	require.Empty(t, grant.SubscribeDeny)
}

func TestTheFanoutAnswerGrantReachesNoStore(t *testing.T) {
	t.Parallel()
	grant := natsgrant.FanoutAnswer()
	stores := []string{"$JS.>", "$KV.>", "$O.>", "$SYS.>", "_INBOX.>", "_INBOX_envoy._fanout.>", "notifications.>", "private.>", "envoy.fanout.ask"}
	require.Empty(t, collisions(grant, stores), "the answering login publishes past Dispatch's answers")
	require.Equal(t, natsgrant.Permissions{
		Publish:   []string{"_INBOX_envoy._dispatch.fanout.>"},
		Subscribe: []string{"envoy.fanout.ask"},
	}, grant)
}

func TestOnlyDispatchAsksWhoFollowsATopicAndHearsTheAnswer(t *testing.T) {
	t.Parallel()
	hears := func(grant natsgrant.Permissions, subject string) bool {
		return slices.ContainsFunc(grant.Subscribe, func(entry string) bool { return natsserver.SubjectsCollide(strings.Fields(entry)[0], subject) })
	}
	names := map[string]bool{}
	for _, builder := range natsgrant.Builders() {
		names[builder.Name] = true
		dispatch, answering := builder.Name == "Dispatch", builder.Name == "FanoutAnswer"
		require.Equal(t, dispatch, !natsgrant.PassesFamily(builder.Grant, natsgrant.FanoutAsk), "%s asks who follows a topic", builder.Name)
		require.Equal(t, dispatch, hears(builder.Grant, natsgrant.FanoutDispatchAnswers+".>"), "%s hears the answers", builder.Name)
		require.Equal(t, answering, hears(builder.Grant, natsgrant.FanoutAsk), "%s hears the question", builder.Name)
		require.Equal(t, answering, !natsgrant.PassesFamily(builder.Grant, natsgrant.FanoutDispatchAnswers+".>"), "%s answers", builder.Name)
	}
	require.True(t, names["Dispatch"] && names["FanoutAnswer"], "the walk reached neither side")
}

func TestTheScopedDaemonReadsNothingOfFanoutsStore(t *testing.T) {
	t.Parallel()
	grant, err := natsgrant.WithinProjects(natsgrant.Daemon(), []string{"AB2", "INFRA"}, tableDaemonAccount)
	require.NoError(t, err)
	forbidden := []string{"$JS.API.DIRECT.GET.KV_envoy_fanout.>", "$JS.API.STREAM.MSG.GET.KV_envoy_fanout", "$JS.API.STREAM.INFO.KV_envoy_fanout", "$KV.envoy_fanout.>"}
	require.Empty(t, collisions(grant, forbidden))
	requireTheWholeJetStreamAPICollides(t, forbidden)
}

func TestFanoutProtectedReaders(t *testing.T) {
	t.Parallel()
	pc, err := natsgrant.NewProtectedConsumers([]string{"INFRA"}, []string{"hub-a"})
	require.NoError(t, err)
	everything := natsgrant.Permissions{Publish: []string{">"}}
	forms := func(consumer string) []string {
		const api = "$JS.API.CONSUMER."
		return []string{
			api + "CREATE." + consumer, api + "CREATE." + consumer + ".>", api + "DURABLE.CREATE." + consumer,
			api + "DELETE." + consumer, api + "PAUSE." + consumer,
			api + "RESET." + consumer, api + "MSG.NEXT." + consumer,
			"$JS.ACK." + consumer + ".>", "$JS.ACK._.*." + consumer + ".>",
		}
	}
	for _, row := range []struct {
		login string
		owner natsgrant.ConsumerOwner
		kept  []int
	}{
		{"fan-out", natsgrant.FanoutOwner(), []int{5, 6}},
		{"topology", natsgrant.TopologyOwner(), []int{0, 1, 2}},
		{"session listener", natsgrant.SessionListenerOwner("hub-a"), nil},
		{"webhook listener", natsgrant.WebhookListenerOwner("hub-a"), nil},
		{"edge and host", natsgrant.ListenerPairOwner("hub-a"), nil},
		{"dispatch", natsgrant.DispatchOwner("hub-a"), nil},
		{"daemon", natsgrant.DaemonOwner(), nil},
		{"held operator", natsgrant.OperatorOwner(natsgrant.OperatorPhaseHeld), nil},
		{"any other", natsgrant.ConsumerOwner{}, nil},
	} {
		denied := pc.Deny(everything, row.owner).PublishDeny
		var got []string
		for _, deny := range denied {
			if strings.Contains(deny, ".fanout-") {
				got = append(got, deny)
			}
		}
		var want []string
		for _, consumer := range fanoutReaderConsumers() {
			for i, form := range forms(consumer) {
				if !slices.Contains(row.kept, i) {
					want = append(want, form)
				}
			}
		}
		require.ElementsMatch(t, want, got, "what %s is denied on fan-out's 24 readers", row.login)
	}
}
