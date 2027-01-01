package natsgrant_test

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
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
		"private.*.notifications.legion.wake",
		"$SYS.REQ.USER.INFO",
	}
	for _, stream := range []string{"ENVOY_NOTIFICATIONS", "ENVOY_MAILBOXES", "KV_envoy_fanout", "KV_envoy_fanout_liveness",
		"KV_envoy_private_projects", "KV_envoy_session_records", "KV_envoy_presence", "KV_legion_agents"} {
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

func TestTheFanoutGrantWritesTheKeysOfTheContract(t *testing.T) {
	t.Parallel()
	const slice, session = 7, "ses_example"
	for _, build := range []func() (string, error){
		func() (string, error) { return native.FanoutRowKey(slice, session) },
		func() (string, error) { return native.FanoutBehindKey(slice, session) },
		func() (string, error) { return native.FanoutPlaceKey(slice) },
		func() (string, error) { return native.FanoutOwnerKey(slice) },
		func() (string, error) { return native.FanoutSignKey(slice) },
		func() (string, error) { return native.FanoutLossKey(native.FanoutLossStoreLog) },
		func() (string, error) { return native.FanoutLossKey(native.FanoutLossStoreMailboxes) },
	} {
		key, err := build()
		require.NoError(t, err)
		require.NotEmpty(t, collisions(natsgrant.Fanout(), []string{"$KV." + native.FanoutBucket + "." + key}), "fan-out's storing login cannot write %s", key)
	}
}

func TestTheFanoutCallsAreTheServersChangingCalls(t *testing.T) {
	t.Parallel()
	ofStore := []string{
		"$KV.*.>", "$JS.SNAPSHOT.RESTORE.*.*",
		natsserver.JSApiStreamCreate, natsserver.JSApiStreamUpdate, natsserver.JSApiStreamDelete, natsserver.JSApiStreamPurge,
		natsserver.JSApiMsgDelete, natsserver.JSApiStreamRestore, natsserver.JSApiStreamCancelMove,
		natsserver.JSApiStreamRemovePeer, natsserver.JSApiStreamEvacuatePeer,
	}
	ofReader := []string{
		natsserver.JSApiConsumerCreate, "$JS.API.CONSUMER.CREATE.*.*", "$JS.API.CONSUMER.CREATE.*.*.>", natsserver.JSApiDurableCreate,
		natsserver.JSApiConsumerDelete, natsserver.JSApiConsumerPause, fmt.Sprintf(natsserver.JSApiConsumerResetT, "*", "*"),
		natsserver.JSApiConsumerUnpin, natsserver.JSApiConsumerRemovePeer, natsserver.JSApiConsumerEvacuatePeer,
		fmt.Sprintf(natsserver.JSApiRequestNextT, "*", "*"), "$JS.ACK.*.*.>", "$JS.ACK._.*.*.*.>",
	}
	forms := map[string][]string{"envoy_fanout": ofStore, "envoy_fanout_liveness": ofStore}
	for _, reader := range fanoutReaderConsumers() {
		forms[reader] = ofReader
	}
	subjects := map[string][]string{}
	for _, call := range natsgrant.FanoutCalls() {
		subjects[call.On] = append(subjects[call.On], call.Subject)
	}
	require.Len(t, subjects, len(forms))
	for on, want := range forms {
		require.Len(t, subjects[on], len(want), on)
		stream, _, reader := strings.Cut(on, ".")
		for _, form := range want {
			require.True(t, slices.ContainsFunc(subjects[on], func(subject string) bool {
				named := strings.Contains(subject, on) || (reader && subject == "$JS.API.CONSUMER.CREATE."+stream)
				return named && natsserver.SubjectMatchesFilter(subject, form)
			}), "%s has no call of the form %s among %v", on, form, subjects[on])
		}
	}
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
