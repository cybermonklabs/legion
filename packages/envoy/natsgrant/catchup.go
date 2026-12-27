package natsgrant

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// catchupPing is the NATS Services ping of catch-up's replicas, under topology.CatchupServiceName,
// whose ping alone its answering identity sends and answers.
const catchupPing = "$SRV.PING." + topology.CatchupServiceName

// fanoutReadinessDirectGet is the one call of the catchup-store kind on fan-out's bucket: the direct
// get of its readiness key. A stream message get of the bucket names its key in the request body,
// where no subject allow can stop it at fan-out's secret wake-key.
const fanoutReadinessDirectGet = jsAPI + "DIRECT.GET." + kvStream + topology.FanoutStateBucket + "." + kvSubjects + topology.FanoutStateBucket + "." + bus.FanoutReadinessKey

// answeringAccountWords are the account words of the store accounts the containment cut declares
// (natslayout.AccountWord), each the fourth token of the per-account reply prefixes those accounts
// export, which the answering identity may not publish under.
var answeringAccountWords = []string{
	"notifications", "mailboxes", "legacy", "roleclaims", "cistate",
	"roleleases", "rolesuccession", "presence", "redelivery", "store",
}

// CatchupStore is the grant of catch-up's storage identity, the catchup-store kind, alone in the
// catch-up storage account, where it crosses into each store by same-name imports of exactly these
// calls. Publish: the queue subjects of topology.CatchupRequestsStream; the keys of
// envoy_context_records it writes; a session's sender budget key; the session form of the dead
// letter, the notice lane, and the witness and confirmation record on their ENVOY_CONTROL subjects,
// each literal; a predecessor's progress key on envoy_session_positions, p.<pred>
// (native.PredecessorProgressKeyToken), its one put on that bucket, which matches no session's own
// position key n.<pkey>, and of the move tool's keys <sid>.legacy only p.legacy, that of a session
// whose id is p, which catch-up never writes; the stream info and leader message get of each store
// it reads; the info, pull and acknowledgements of its two durables; the create, pull and delete of
// its mailbox readers; and the direct get of fan-out's readiness key
// (fanoutReadinessDirectGet), its only call on that bucket. It holds no call on
// envoy_session_marks, no direct get of ENVOY_CONTROL, whose replicas all answer one, and no call
// naming no store, such as $JS.API.STREAM.NAMES, which the storage account's import list refuses.
// Subscribe: the replies of its requests, under nats.go's own inbox.
func CatchupStore() Permissions {
	publish := []string{
		topology.CatchupRequestsSubjects,
		kvSubjects + native.ContextRecordsBucket + ".>",
		kvSubjects + topology.SenderBudgetBucket + ".*",
		kvSubjects + native.PositionsBucket + "." + native.PredecessorProgressKeyToken + ".*",
		native.DeadLetterPrefix + "*.*",
		native.NoticePrefix + ">",
		native.CatchupWitnessSubject,
		native.CatchupVisibilitySubject,
	}
	for _, stream := range []string{
		bus.Stream, native.MailboxStream, topology.ControlStream, kvStream + native.ContextRecordsBucket,
		topology.CatchupRequestsStream, kvStream + native.TransfersBucket, kvStream + native.PositionsBucket,
		kvStream + topology.SenderBudgetBucket,
	} {
		publish = append(publish, jsAPI+"STREAM.INFO."+stream, jsAPI+"STREAM.MSG.GET."+stream)
	}
	for _, durable := range []struct{ stream, name string }{
		{topology.CatchupRequestsStream, topology.CatchupRequestsDurable},
		{bus.Stream, topology.CatchupRetirementsDurable},
	} {
		// nats-server takes an acknowledgement in two forms: $JS.ACK.<stream>.<consumer> and five
		// fields, and its ack format v2's, the domain and the account's hash first and five
		// fields or more.
		publish = append(publish,
			jsAPI+"CONSUMER.INFO."+durable.stream+"."+durable.name,
			jsAPI+"CONSUMER.MSG.NEXT."+durable.stream+"."+durable.name,
			jsAck+durable.stream+"."+durable.name+".*.*.*.*.*",
			jsAck+"*.*."+durable.stream+"."+durable.name+".*.*.*.*.>",
		)
	}
	publish = append(publish,
		jsAPI+"CONSUMER.CREATE."+native.MailboxStream+".*",
		jsAPI+"CONSUMER.CREATE."+native.MailboxStream+".*.>",
		jsAPI+"CONSUMER.MSG.NEXT."+native.MailboxStream+".*",
		jsAPI+"CONSUMER.DELETE."+native.MailboxStream+".*",
		fanoutReadinessDirectGet,
	)
	return built(Permissions{Publish: publish, Subscribe: []string{inboxes}})
}

// CatchupAnswer is the grant of catch-up's answering identity named identity, the catchup-answer
// kind, in the Serving account beside the role service. identity must be one subject token
// (native.ValidSubjectToken); any other is refused before a subject is built, since a dot or a
// wildcard would reach another identity's replies.
//
// Publish: the answers of imported requests (_R_.>) and of direct ones (_INBOX_envoy.>), the frames
// of its sending connections on the live subjects Serving exports
// (listenerwire.CatchupSessionStreamExports), the ping of its replicas, the request for its own
// connection's user ($SYS.REQ.USER.INFO, the one system subject a grant may hold), and its request
// to the role service's catch-up endpoint for identity. It denies every per-account reply prefix
// under the reply root (answeringAccountWords), which a store account exports to the clients'
// account, so an answer it aims there reaches no other client's consumer delivery. It publishes no
// session request and no replay.
//
// Subscribe: every session-kind verb, every stored read, envoy.catchup.v1.read.>, whose
// read-other-kinds endpoint refuses a caller kind it does not serve bad_request, the Legion
// daemon's trusted read, the operator's replay, Dispatch's two endpoints, the ping under its
// service name for the name and for each instance id, and its own replies, under
// _INBOX_envoy.catchup.<identity>. It holds no other $SRV subject, so no other discovery request
// reaches it and its replicas are the only ones that answer the ping.
func CatchupAnswer(identity string) (Permissions, error) {
	chain, err := native.RoleChainSubject(native.RoleChainCallerCatchup, identity)
	if err != nil {
		return Permissions{}, fmt.Errorf("natsgrant: catch-up's identity: %w", err)
	}
	replies, err := native.RoleChainReplyPrefix(native.RoleChainCallerCatchup, identity)
	if err != nil {
		return Permissions{}, fmt.Errorf("natsgrant: catch-up's identity: %w", err)
	}
	publish := append([]string{"_R_.>", ReplyRoot + ".>"}, listenerwire.CatchupSessionStreamExports...)
	publish = append(publish, catchupPing, userInfoSubject, chain)
	deny := make([]string, 0, len(answeringAccountWords))
	for _, word := range answeringAccountWords {
		deny = append(deny, ReplyRoot+".*.*."+word+".>")
	}
	return built(Permissions{
		Publish:     publish,
		PublishDeny: deny,
		Subscribe: []string{
			bus.CatchupSessionSubjects,
			native.CatchupPrefix + string(listenerwire.CatchupVerbRead) + ".>",
			native.CatchupPrefix + string(listenerwire.CatchupVerbRead) + "." + listenerwire.CatchupDaemonReadKind + ".*",
			native.CatchupPrefix + listenerwire.CatchupReplayVerb + "." + listenerwire.CatchupOperatorKind + ".*",
			listenerwire.CatchupDispatchUnfollowPattern,
			listenerwire.CatchupDispatchFollowsPattern,
			catchupPing,
			catchupPing + ".*",
			replies + ".>",
		},
	}), nil
}
