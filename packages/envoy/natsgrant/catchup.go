package natsgrant

import (
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const (
	oldMailVerb       = "old_mail"
	readServiceKey    = "_read_service"
	catchupReplyToken = "catchup"
)

var daemonSessionVerbs = []string{native.DaemonSessionReadVerb, native.DaemonSessionStopVerb}

const (
	// CatchupHeartbeats permits duplicate receipt during a replica's initial unqueued interval.
	CatchupHeartbeats = native.CatchupPrefix + native.HeartbeatVerb + ".session.*.*"
	// CatchupOldMail is where a replica hands a question for old mail to the one that reads it. Its last two tokens are
	// those of the session's call.
	CatchupOldMail = native.CatchupPrefix + oldMailVerb + ".service.*.*"
	// CatchupMoveEnds is where the move tool asks for the end of a session's list.
	CatchupMoveEnds = native.CatchupMoveEndPrefix + "*"
	// CatchupQueue keeps each non-heartbeat request on one replica.
	CatchupQueue = "envoy-catchup"
	// CatchupStoreInbox is separate from every session and operator reply address.
	CatchupStoreInbox = ReplyRoot + "._catchup_store"
	// CatchupAnswerInbox is the inbox prefix (nats.CustomInboxPrefix) of the read service's answering
	// login, under which it hears when that login ends (LoginSubject), and the one word that comes back
	// for a question on CatchupOldMail.
	CatchupAnswerInbox = ReplyRoot + "._catchup_answer"
	// CatchupOperatorInbox is the inbox prefix of the operator's requests to the read service, which answers nowhere else.
	CatchupOperatorInbox = OperatorInbox + "." + catchupReplyToken
	// CatchupSessionMoveInbox is the inbox prefix of the move tool's requests to the read service, which answers it nowhere else.
	CatchupSessionMoveInbox = SessionMoveInbox + "." + catchupReplyToken
)

// CatchupOperatorCalls are the subjects on which the operator asks the read service.
func CatchupOperatorCalls() []string {
	return []string{native.CatchupOperatorReportSubject, native.CatchupOperatorGiveAgainSubject, native.CatchupOperatorSetPlaceSubject}
}

// CatchupDaemonCalls are the subjects on which the Legion daemons ask the read service about a session, those of each
// project on the last token.
func CatchupDaemonCalls() []string {
	calls := make([]string, len(daemonSessionVerbs))
	for i, verb := range daemonSessionVerbs {
		calls[i] = native.CatchupPrefix + verb + ".daemon.*"
	}
	return calls
}

// CatchupStore grants leader reads without store administration or reply publication, and of the one consumer that reads
// old mail its state, its reset, its next copies and the move of its lead, never its making or its end.
// Of the CI events it reads one by the number that a reference in the log names, and nothing else of their store.
// It looks through the log with pull consumers of the twelve names that are kept for it, and of no other name.
// A request of its can name a barrier key as the reply, the reach that Edge describes: the server stores
// only its own answer there, and the barrier's reader refuses that.
func CatchupStore() Permissions {
	const oldMail = native.MailboxStream + "." + topology.CatchupOldMailDurable
	publish := []string{
		jsAPI + "CONSUMER.INFO." + oldMail,
		jsAPI + "CONSUMER.RESET." + oldMail,
		jsAPI + "CONSUMER.MSG.NEXT." + oldMail,
		jsAPI + "CONSUMER.LEADER.STEPDOWN." + oldMail,
		kvSubjects + native.PresenceBucket + ".>",
		jsAPI + "DIRECT.GET." + kvStream + native.PresenceBucket + "." + kvSubjects + native.PresenceBucket + "." + readServiceKey,
		kvSubjects + topology.SessionRecordsBucket + ".>",
		native.SessionListPrefix + "*",
		native.DeadLetterPrefix + "*.*",
		"notifications.envoy.notice.>",
	}
	for _, stream := range []string{bus.Stream, native.MailboxStream, kvStream + topology.SessionRecordsBucket, kvStream + native.FanoutBucket, kvStream + bus.PrivateProjectsBucket, kvStream + native.TransfersBucket, kvStream + native.PresenceBucket} {
		publish = append(publish, jsAPI+"STREAM.INFO."+stream, jsAPI+"STREAM.MSG.GET."+stream)
	}
	publish = append(publish, jsAPI+"STREAM.MSG.GET."+cievidence.CopiesStream)
	for _, name := range topology.CatchupTopicDurables() {
		for _, call := range []string{"CREATE.", "MSG.NEXT.", "DELETE."} {
			publish = append(publish, jsAPI+"CONSUMER."+call+bus.Stream+"."+name)
		}
	}
	return built(Permissions{
		Publish:     publish,
		PublishDeny: []string{kvSubjects + native.PresenceBucket + ".hold.barrier", kvSubjects + topology.SessionRecordsBucket + ".hold.barrier"},
		Subscribe:   []string{CatchupStoreInbox + ".>"},
	})
}

// CatchupAnswer cannot publish into a store. It answers sessions, the operator, the move tool and the Legion daemons on
// their dedicated prefixes alone, and its own replicas ask each other for old mail.
// It holds LoginSubject because a session's mail goes out only while the service knows when this login ends.
func CatchupAnswer() Permissions {
	subscribe := []string{CatchupHeartbeats, CatchupHeartbeats + " " + CatchupQueue, CatchupOldMail}
	for _, verb := range sessionCallVerbs {
		subscribe = append(subscribe, native.CatchupPrefix+verb+".session.*.* "+CatchupQueue)
	}
	for _, call := range CatchupOperatorCalls() {
		subscribe = append(subscribe, call+" "+CatchupQueue)
	}
	subscribe = append(subscribe, CatchupMoveEnds+" "+CatchupQueue)
	for _, call := range CatchupDaemonCalls() {
		subscribe = append(subscribe, call+" "+CatchupQueue)
	}
	return built(Permissions{
		Publish:   []string{native.SessionInboxPrefix + "*.*." + catchupReplyToken + ".>", CatchupOperatorInbox + ".>", CatchupSessionMoveInbox + ".>", native.DaemonInboxPrefix + "*." + catchupReplyToken + ".>", LoginSubject, CatchupOldMail, CatchupAnswerInbox + ".>"},
		Subscribe: append(subscribe, CatchupAnswerInbox+".>"),
	})
}
