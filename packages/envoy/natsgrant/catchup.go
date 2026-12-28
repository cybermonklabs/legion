package natsgrant

import "github.com/sjawhar/envoy/listenerwire/native"

const (
	heartbeatVerb     = "heartbeat"
	readServiceKey    = "_read_service"
	catchupReplyToken = "catchup"
)

const (
	// CatchupHeartbeats is the subject of every session's heartbeat to the read service, to which each
	// of its replicas subscribes in the queue CatchupQueue.
	CatchupHeartbeats = native.CatchupPrefix + heartbeatVerb + ".session.*.*"
	// CatchupQueue is the queue in which the read service's replicas share the heartbeats.
	CatchupQueue = "envoy-catchup"
	// CatchupStoreInbox is the inbox prefix (nats.CustomInboxPrefix) of the read service's storage
	// login, under which the server confirms its writes.
	CatchupStoreInbox = ReplyRoot + "._catchup_store"
	// ImportReplyPrefix opens the reply address that nats-server gives a request which comes from another
	// account, in place of the address that the caller named, to which it takes the answer.
	ImportReplyPrefix = "_R_."
)

// CatchupStore is the grant of the read service's storage login, the catchup-store kind. Publish: the
// keys of the presence bucket, and the direct get of the one key at which the service keeps a record of
// itself; a stream message get would name its key in the body, where no grant can hold it to that key.
// Subscribe: its own inbox. It publishes no answer to anybody.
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
// the read service's replies to each session's contexts and the replies of imported requests
// (ImportReplyPrefix), and no other reply, since a program can take a message on its inbox for a
// stream's confirmation. No store keeps a subject of either. Subscribe: the heartbeats, in
// CatchupQueue alone, so no login of this kind takes a second copy of one. It makes no request, so it
// has no inbox.
func CatchupAnswer() Permissions {
	return built(Permissions{
		Publish: []string{
			native.SessionInboxPrefix + "*.*." + catchupReplyToken + ".>",
			ImportReplyPrefix + ">",
		},
		Subscribe: []string{CatchupHeartbeats + " " + CatchupQueue},
	})
}
