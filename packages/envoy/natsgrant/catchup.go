package natsgrant

import (
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const (
	heartbeatVerb     = "heartbeat"
	readServiceKey    = "_read_service"
	catchupReplyToken = "catchup"
)

const (
	// CatchupHeartbeats permits duplicate receipt during a replica's initial unqueued interval.
	CatchupHeartbeats = native.CatchupPrefix + heartbeatVerb + ".session.*.*"
	// CatchupQueue keeps each non-heartbeat request on one replica.
	CatchupQueue = "envoy-catchup"
	// CatchupStoreInbox is separate from every session and operator reply address.
	CatchupStoreInbox = ReplyRoot + "._catchup_store"
	// CatchupAnswerInbox is where the answering login hears when its own connection ends.
	CatchupAnswerInbox = ReplyRoot + "._catchup_answer"
)

// CatchupStore grants leader reads without store administration or reply publication.
// Of the CI events it reads one by the number that a reference in the log names, and nothing else of their store.
// It looks through the log with pull consumers of the twelve names that are kept for it, and of no other name.
// A request of its can name a barrier key as the reply, the reach that Edge describes: the server stores
// only its own answer there, and the barrier's reader refuses that.
func CatchupStore() Permissions {
	publish := []string{
		kvSubjects + native.PresenceBucket + ".>",
		jsAPI + "DIRECT.GET." + kvStream + native.PresenceBucket + "." + kvSubjects + native.PresenceBucket + "." + readServiceKey,
		kvSubjects + topology.SessionRecordsBucket + ".>",
		native.SessionListPrefix + "*",
		native.DeadLetterPrefix + "*.*",
		"notifications.envoy.notice.>",
	}
	for _, stream := range []string{bus.Stream, native.MailboxStream, kvStream + topology.SessionRecordsBucket, kvStream + native.FanoutBucket, kvStream + bus.PrivateProjectsBucket, kvStream + native.MarksBucket, kvStream + native.TransfersBucket, kvStream + native.PresenceBucket} {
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

// CatchupAnswer cannot publish into a store or answer outside the dedicated session prefix.
func CatchupAnswer() Permissions {
	subscribe := []string{CatchupHeartbeats, CatchupHeartbeats + " " + CatchupQueue}
	for _, verb := range []string{"list", "mail", "receipt", "refuse", "read"} {
		subscribe = append(subscribe, native.CatchupPrefix+verb+".session.*.* "+CatchupQueue)
	}
	return built(Permissions{
		Publish:   []string{native.SessionInboxPrefix + "*.*." + catchupReplyToken + ".>"},
		Subscribe: subscribe,
	})
}
