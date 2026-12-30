package natsgrant

import "github.com/sjawhar/envoy/listenerwire/native"

const (
	heartbeatVerb     = "heartbeat"
	readServiceKey    = "_read_service"
	catchupReplyToken = "catchup"
)

const (
	// CatchupHeartbeats is the subject of every session's heartbeat to the read service, to which each
	// of its replicas subscribes, for a time after its start and after each loss of its connection with no
	// queue, and else in the queue CatchupQueue.
	CatchupHeartbeats = native.CatchupPrefix + heartbeatVerb + ".session.*.*"
	// CatchupQueue is the queue in which the read service's replicas share the heartbeats.
	CatchupQueue = "envoy-catchup"
	// CatchupStoreInbox is the inbox prefix (nats.CustomInboxPrefix) of the read service's storage
	// login, under which the server confirms its writes.
	CatchupStoreInbox = ReplyRoot + "._catchup_store"
	// CatchupAnswerInbox is the inbox prefix (nats.CustomInboxPrefix) of the read service's answering
	// login, under which the server says when that login ends (LoginSubject).
	CatchupAnswerInbox = ReplyRoot + "._catchup_answer"
)

// CatchupStore is the grant of the read service's storage login, the catchup-store kind. Publish: the
// keys of the presence bucket, and the direct get of the one key at which the service keeps a record of
// itself; a stream message get would name its key in the body, where no grant can hold it to that key.
// Subscribe: its own inbox. It publishes on no reply address itself, but the server sends the answer to
// its write or get to the reply address that the request names, unless that is one that the server
// reserves for itself, such as those under _R_. and $JS.
func CatchupStore() Permissions {
	return built(Permissions{
		Publish: []string{
			kvSubjects + native.PresenceBucket + ".>",
			jsAPI + "DIRECT.GET." + kvStream + native.PresenceBucket + "." + kvSubjects + native.PresenceBucket + "." + readServiceKey,
		},
		Subscribe: []string{CatchupStoreInbox + ".>"},
	})
}

// CatchupAnswer is the grant of the read service's answering login, the catchup-answer kind. Publish:
// the read service's replies to each session's contexts and no other reply, since a program can take a
// message on its inbox for a stream's confirmation. No store keeps a subject of them. The service works
// out the address of each answer, since a request that crosses a service import names an address of the
// server's own in place of the session's. And LoginSubject, since a session's mail goes out only while
// the service knows when this login ends. Subscribe: the heartbeats, in CatchupQueue and with no queue.
// The server refuses every other queue only because of the entry that names one. The entry with no queue
// is for the heartbeat alone, because a second copy of one writes the same key on no condition. Another
// call of the service has its entry with CatchupQueue alone, until its own text shows that two replicas may
// run it. Last its own inbox, for the server's answer about its end.
func CatchupAnswer() Permissions {
	return built(Permissions{
		Publish:   []string{native.SessionInboxPrefix + "*.*." + catchupReplyToken + ".>", LoginSubject},
		Subscribe: []string{CatchupHeartbeats, CatchupHeartbeats + " " + CatchupQueue, CatchupAnswerInbox + ".>"},
	})
}
