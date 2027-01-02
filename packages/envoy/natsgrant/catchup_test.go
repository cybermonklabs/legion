package natsgrant_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

func TestTheReadServicesGrantsAreExactly(t *testing.T) {
	t.Parallel()
	var readers []string
	for topic := 1; topic <= 12; topic++ {
		readers = append(readers,
			fmt.Sprintf("$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.catchup-topic-%d", topic),
			fmt.Sprintf("$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.catchup-topic-%d", topic),
			fmt.Sprintf("$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.catchup-topic-%d", topic),
		)
	}
	require.Equal(t, natsgrant.Permissions{
		Publish: append([]string{
			"$JS.API.CONSUMER.INFO.ENVOY_MAILBOXES.catchup-old-mail",
			"$JS.API.CONSUMER.RESET.ENVOY_MAILBOXES.catchup-old-mail",
			"$JS.API.CONSUMER.MSG.NEXT.ENVOY_MAILBOXES.catchup-old-mail",
			"$JS.API.CONSUMER.LEADER.STEPDOWN.ENVOY_MAILBOXES.catchup-old-mail",
			"$KV.envoy_presence.>",
			"$JS.API.DIRECT.GET.KV_envoy_presence.$KV.envoy_presence._read_service",
			"$KV.envoy_session_records.>",
			"notifications.envoy.list.*",
			"notifications.envoy.deadletter.*.*",
			"notifications.envoy.notice.>",
			"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS",
			"$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS",
			"$JS.API.STREAM.INFO.ENVOY_MAILBOXES",
			"$JS.API.STREAM.MSG.GET.ENVOY_MAILBOXES",
			"$JS.API.STREAM.INFO.KV_envoy_session_records",
			"$JS.API.STREAM.MSG.GET.KV_envoy_session_records",
			"$JS.API.STREAM.INFO.KV_envoy_fanout",
			"$JS.API.STREAM.MSG.GET.KV_envoy_fanout",
			"$JS.API.STREAM.INFO.KV_envoy_private_projects",
			"$JS.API.STREAM.MSG.GET.KV_envoy_private_projects",
			"$JS.API.STREAM.INFO.KV_envoy_transfers",
			"$JS.API.STREAM.MSG.GET.KV_envoy_transfers",
			"$JS.API.STREAM.INFO.KV_envoy_presence",
			"$JS.API.STREAM.MSG.GET.KV_envoy_presence",
			"$JS.API.STREAM.MSG.GET.ENVOY_CI_COPIES",
		}, readers...),
		Subscribe:   []string{"_INBOX_envoy._catchup_store.>"},
		PublishDeny: []string{"$KV.envoy_presence.hold.barrier", "$KV.envoy_session_records.hold.barrier"},
	}, natsgrant.CatchupStore())
	require.Equal(t, natsgrant.Permissions{
		Publish: []string{"_INBOX_envoy.session.*.*.catchup.>", "_INBOX_envoy._operator.catchup.>", "_INBOX_envoy._session_move.catchup.>", "_INBOX_envoy.daemon.*.catchup.>", "$SYS.REQ.USER.INFO", "envoy.catchup.v1.old_mail.service.*.*", "_INBOX_envoy._catchup_answer.>"},
		Subscribe: []string{
			"envoy.catchup.v1.heartbeat.session.*.*",
			"envoy.catchup.v1.heartbeat.session.*.* envoy-catchup",
			"envoy.catchup.v1.old_mail.service.*.*",
			"envoy.catchup.v1.list.session.*.* envoy-catchup",
			"envoy.catchup.v1.mail.session.*.* envoy-catchup",
			"envoy.catchup.v1.receipt.session.*.* envoy-catchup",
			"envoy.catchup.v1.refuse.session.*.* envoy-catchup",
			"envoy.catchup.v1.read.session.*.* envoy-catchup",
			"envoy.catchup.v1.report.operator envoy-catchup",
			"envoy.catchup.v1.give_again.operator envoy-catchup",
			"envoy.catchup.v1.set_place.operator envoy-catchup",
			"envoy.catchup.v1.move_end.tool.* envoy-catchup",
			"envoy.catchup.v1.session_state.daemon.* envoy-catchup",
			"envoy.catchup.v1.session_stop.daemon.* envoy-catchup",
			"_INBOX_envoy._catchup_answer.>",
		},
	}, natsgrant.CatchupAnswer())
}

func TestTheStorageLoginAloneMovesTheReaderOfOldMail(t *testing.T) {
	t.Parallel()
	reaches := func(grant natsgrant.Permissions, call string) bool {
		subject := "$JS.API.CONSUMER." + call + ".ENVOY_MAILBOXES." + topology.CatchupOldMailDurable
		overlaps := func(entry string) bool { return natsgrant.SubjectsOverlap(entry, subject) }
		return slices.ContainsFunc(grant.Publish, overlaps) && !slices.ContainsFunc(grant.PublishDeny, overlaps)
	}
	for _, call := range []string{"RESET", "MSG.NEXT"} {
		var able []string
		for name, grant := range grantTable(t) {
			if reaches(grant, call) {
				able = append(able, name)
			}
		}
		slices.Sort(able)
		require.Equal(t, []string{"CatchupStore()"}, able, "the grants that reach %s", call)
	}
}

func TestTheAnsweringLoginAloneReachesTheQuestionsForOldMailAndTheirWords(t *testing.T) {
	t.Parallel()
	const question, word = "envoy.catchup.v1.old_mail.service.ses_a.context-a", "_INBOX_envoy._catchup_answer.a.b"
	reaches := func(allows, denies []string, subject string) bool {
		overlaps := func(entry string) bool { return natsgrant.SubjectsOverlap(strings.Fields(entry)[0], subject) }
		return slices.ContainsFunc(allows, overlaps) && !slices.ContainsFunc(denies, overlaps)
	}
	grants := grantTable(t)
	for _, subject := range []string{question, word} {
		var publish, subscribe []string
		for name, grant := range grants {
			if reaches(grant.Publish, grant.PublishDeny, subject) {
				publish = append(publish, name)
			}
			if reaches(grant.Subscribe, grant.SubscribeDeny, subject) {
				subscribe = append(subscribe, name)
			}
		}
		require.Equal(t, []string{"CatchupAnswer()"}, publish, "the grants that publish on %s", subject)
		require.Equal(t, []string{"CatchupAnswer()"}, subscribe, "the grants that hear %s", subject)
		for _, name := range []string{"Session(ses_a)", "CatchupStore()", "Operator(held)", "Operator(prepare)", "Operator(released)"} {
			grant, listed := grants[name]
			require.True(t, listed, "%s is searched", name)
			require.False(t, reaches(grant.Publish, grant.PublishDeny, subject), "%s publishes on %s", name, subject)
			require.False(t, reaches(grant.Subscribe, grant.SubscribeDeny, subject), "%s hears %s", name, subject)
		}
	}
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

func TestOnlyTheOperatorAsksTheReadService(t *testing.T) {
	t.Parallel()
	for name, grant := range grantTable(t) {
		for _, call := range natsgrant.CatchupOperatorCalls() {
			asks := slices.ContainsFunc(grant.Publish, func(entry string) bool { return natsgrant.SubjectsOverlap(entry, call) })
			require.Equal(t, strings.HasPrefix(name, "Operator(") || name == "HeldClientsOperator()", asks, "%s publishes %s", name, call)
		}
	}
}

func TestOnlyADaemonOfNamedProjectsAsksTheReadServiceAboutASession(t *testing.T) {
	t.Parallel()
	for name, grant := range grantTable(t) {
		asks := slices.ContainsFunc(grant.Publish, func(entry string) bool {
			return natsgrant.SubjectsOverlap(entry, "envoy.catchup.v1.session_state.daemon.*") || natsgrant.SubjectsOverlap(entry, "envoy.catchup.v1.session_stop.daemon.*")
		})
		require.Equal(t, strings.HasPrefix(name, "WithinProjects(Daemon(), "), asks, "%s asks the read service as a daemon", name)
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
