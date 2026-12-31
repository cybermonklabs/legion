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

// The storing login of fan-out holds what fan-out reads and writes, and nothing else: the session
// mailboxes; its own keys of envoy_fanout, which are no projects. key and no readiness key; a key of
// its liveness bucket; the end of a mark; each project's wake lane, public and private, but not the
// shared one; the read at the leader of each store that it reads, the store's info but for the records
// of moves, and when its login ends; and the reset, the pull, the acknowledgement and the move of the
// lead of each of its 24 readers. It subscribes its own inbox alone.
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
		"$KV.envoy_fanout.mail.*.*",
		"$KV.envoy_fanout_liveness.*",
		"$KV.envoy_session_marks.mark.*.*",
		"notifications.legion.*.wake",
		"private.*.notifications.legion.*.wake",
		"$SYS.REQ.USER.INFO",
	}
	read := []string{"ENVOY_NOTIFICATIONS", "ENVOY_MAILBOXES", "KV_envoy_fanout", "KV_envoy_fanout_liveness", "KV_envoy_private_projects",
		"KV_envoy_session_records", "KV_envoy_session_marks", "KV_envoy_presence"}
	for _, stream := range append(slices.Clone(read), "KV_envoy_transfers") {
		publish = append(publish, "$JS.API.STREAM.MSG.GET."+stream)
	}
	for _, stream := range read {
		publish = append(publish, "$JS.API.STREAM.INFO."+stream)
	}
	for _, consumer := range fanoutReaderConsumers() {
		publish = append(publish,
			"$JS.API.CONSUMER.RESET."+consumer,
			"$JS.API.CONSUMER.MSG.NEXT."+consumer,
			"$JS.ACK."+consumer+".>",
			"$JS.API.CONSUMER.LEADER.STEPDOWN."+consumer,
		)
	}
	grant := natsgrant.Fanout()
	require.ElementsMatch(t, publish, grant.Publish)
	require.Equal(t, []string{"_INBOX_envoy._fanout.>"}, grant.Subscribe)
	require.Empty(t, grant.PublishDeny)
	require.Empty(t, grant.SubscribeDeny)
}

// The storing login answers nobody, since it may publish under no reply prefix and subscribes no
// question, and it holds none of the rights that leave with fan-out's design: no direct get, so none
// on envoy_fanout; no delete of a message, so none in ENVOY_MAILBOXES; no call on the presence or
// position buckets' readers; no projects. or readiness key; no write, direct get or list of keys of the
// session records; no make or change of a stream or reader; and none of the families that fan-out
// writes no more. A grant of the whole JetStream API collides with each JetStream call of the list.
func TestTheFanoutGrantAnswersNobodyAndHoldsNoRightThatGoes(t *testing.T) {
	t.Parallel()
	forbidden := []string{
		"_INBOX.>",
		"_INBOX_envoy.>",
		"$JS.API.DIRECT.GET.>",
		"$JS.API.STREAM.MSG.DELETE.>",
		"$JS.API.STREAM.CREATE.>",
		"$JS.API.STREAM.UPDATE.>",
		"$JS.API.STREAM.DELETE.>",
		"$JS.API.STREAM.PURGE.>",
		"$JS.API.STREAM.NAMES",
		"$JS.API.STREAM.LIST",
		"$JS.API.CONSUMER.CREATE.>",
		"$JS.API.CONSUMER.DURABLE.CREATE.>",
		"$JS.API.CONSUMER.DELETE.>",
		"$JS.API.CONSUMER.PAUSE.>",
		"$JS.API.CONSUMER.LIST.>",
		"$JS.API.CONSUMER.NAMES.>",
		"$JS.API.CONSUMER.RESET.KV_envoy_presence.>",
		"$JS.API.CONSUMER.RESET.KV_envoy_session_positions.>",
		"$JS.API.STREAM.INFO.KV_envoy_session_positions",
		"$JS.API.STREAM.INFO.KV_envoy_transfers",
		"$KV.envoy_fanout.projects.>",
		"$KV.envoy_fanout.readiness",
		"$KV.envoy_session_records.>",
		"$KV.envoy_session_marks.complete.>",
		"notifications.legion.wake",
		"notifications.envoy.mailbox.role.>",
		"notifications.envoy.mailbox.fence.>",
		"notifications.envoy.fanout.>",
		"notifications.envoy.authority.>",
		"notifications.envoy.retire.>",
		"notifications.envoy.ownerwake.>",
		"notifications.envoy.control.>",
		"notifications.envoy.list.>",
		natsgrant.FanoutAsk,
	}
	grant := natsgrant.Fanout()
	require.Empty(t, collisions(grant, forbidden))
	require.False(t, subscribes(t, grant, natsgrant.FanoutAsk))
	requireTheWholeJetStreamAPICollides(t, forbidden)
}

// The answering login hears the question who follows a topic and answers only at the listeners' and
// Dispatch's reply prefixes for it. It reaches no store, no stream API and no notification topic,
// subscribes no inbox, and asks nothing about its login.
func TestTheFanoutAnswerGrantHearsTheQuestionAndAnswersTheAskersAlone(t *testing.T) {
	t.Parallel()
	grant := natsgrant.FanoutAnswer()
	require.Equal(t, natsgrant.Permissions{
		Publish:   []string{"_INBOX_envoy._listener.fanout.>", "_INBOX_envoy._dispatch.fanout.>"},
		Subscribe: []string{"envoy.fanout.ask"},
	}, grant)
	forbidden := []string{"$JS.>", "$KV.>", "$SYS.>", "_INBOX.>", "notifications.>", "private.>", "envoy.fanout.ask", "_INBOX_envoy._fanout.>"}
	require.Empty(t, collisions(grant, forbidden))
	for _, subject := range []string{"_INBOX.Fq3kZ.7", "_INBOX_envoy._fanout.Fq3kZ.7", "$KV.envoy_fanout.newest.0.ses_a"} {
		require.False(t, subscribes(t, grant, subject), subject)
	}
}

// Of every grant, only the answering login publishes fan-out's answers, and only it hears the
// question. The listeners' own grants, ListenerHost and the webhook listener's among them, and
// Dispatch ask it; each listener grant hears the listeners' answers and Dispatch hears its own. Host,
// which a host's sessions share, the edge and every other grant do none of this.
func TestOnlyTheAnsweringLoginAnswersWhoFollowsATopic(t *testing.T) {
	t.Parallel()
	listeners := []string{"Listener", "ListenerHost", "WebhookListener", "WebhookListenerHost"}
	hears := func(grant natsgrant.Permissions, subject string) bool {
		return slices.ContainsFunc(grant.Subscribe, func(entry string) bool { return natsserver.SubjectsCollide(strings.Fields(entry)[0], subject) })
	}
	for _, builder := range natsgrant.Builders() {
		listener, dispatch, answering := slices.Contains(listeners, builder.Name), builder.Name == "Dispatch", builder.Name == "FanoutAnswer"
		grant := builder.Grant
		require.Equal(t, answering, !natsgrant.PassesFamily(grant, natsgrant.FanoutListenerAnswers+".>"), "%s publishes the listeners' answers", builder.Name)
		require.Equal(t, answering, !natsgrant.PassesFamily(grant, natsgrant.FanoutDispatchAnswers+".>"), "%s publishes Dispatch's answers", builder.Name)
		require.Equal(t, listener || dispatch, !natsgrant.PassesFamily(grant, natsgrant.FanoutAsk), "%s asks who follows a topic", builder.Name)
		require.Equal(t, answering, hears(grant, natsgrant.FanoutAsk), "%s hears the question", builder.Name)
		require.Equal(t, listener, hears(grant, natsgrant.FanoutListenerAnswers+".>"), "%s hears the listeners' answers", builder.Name)
		require.Equal(t, dispatch, hears(grant, natsgrant.FanoutDispatchAnswers+".>"), "%s hears Dispatch's answers", builder.Name)
	}
}

// A project's daemon reads nothing of fan-out's store, since fan-out writes no readiness key: the
// scoped daemon grant holds no call that names envoy_fanout, with each project's own rights at the
// role service beside its readers.
func TestTheScopedDaemonReadsNothingOfFanoutsStore(t *testing.T) {
	t.Parallel()
	grant, err := natsgrant.WithinProjects(natsgrant.Daemon(), []string{"AB2", "INFRA"}, tableDaemonAccount)
	require.NoError(t, err)
	forbidden := []string{"$JS.API.DIRECT.GET.KV_envoy_fanout.>", "$JS.API.STREAM.MSG.GET.KV_envoy_fanout", "$JS.API.STREAM.INFO.KV_envoy_fanout", "$KV.envoy_fanout.>"}
	require.Empty(t, collisions(grant, forbidden))
	requireTheWholeJetStreamAPICollides(t, forbidden)
}
