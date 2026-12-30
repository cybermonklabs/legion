package natsgrant

import (
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// FanoutInbox is the inbox prefix (nats.CustomInboxPrefix) of the connections of fan-out's storing
// login, the kind KindFanout.
const FanoutInbox = ReplyRoot + "._fanout"

// FanoutAsk is the subject of the question who follows a topic, which the listeners and Dispatch ask
// and fan-out's answering login, the kind KindFanoutAnswer, hears.
const FanoutAsk = "envoy.fanout.ask"

// FanoutListenerAnswers and FanoutDispatchAnswers are the reply prefixes under which fan-out's answering
// login answers FanoutAsk: a listener's question, and Dispatch's.
const (
	FanoutListenerAnswers = ReplyRoot + "._listener.fanout"
	FanoutDispatchAnswers = ReplyRoot + "._dispatch.fanout"
)

// MailLoginLife is the longest that the auth service lets a login of a service that hands out mail
// last, from the hub's request to it and by the hub's clock. When a project turns private, everybody
// waits until the last connection that such a service opened before has ended. The wait holds only
// while no auth service gives such a kind a longer login, so a kind gets this cap in the release that
// first admits it: both of fan-out's logins, KindFanout and KindFanoutAnswer.
const MailLoginLife = 600 * time.Second

const sessionRecordsBucket = "envoy_session_records"

// Fanout is the grant of fan-out's storing login, the kind KindFanout. Publish: the copies and gap
// entries of the session mailboxes; the keys of native.FanoutBucket that fan-out writes (its rows,
// behind marks, places, owners, notes of a sign, loss values and answers to marks, and no other key); a
// key of topology.FanoutLivenessBucket; the end of a mark in topology.SessionMarksBucket; each project's
// wake lane, public and private; the read of a stored message at the leader of each store that it
// reads; the info of each of those stores but the records of moves; LoginSubject; and, for each of
// its readers (topology.FanoutLogReaders and the readers that the row of native.FanoutBucket holds),
// the reset, the pull, the acknowledgement and the move of its lead. Subscribe: its own inbox alone,
// so it answers nobody. It holds no direct get, no list of keys, no create or delete of a stream or
// a consumer, and no delete of a message.
func Fanout() Permissions {
	fanout, liveness := kvStream+native.FanoutBucket, kvStream+topology.FanoutLivenessBucket
	publish := []string{native.SessionMailboxPrefix + ">"}
	for _, key := range []string{"newest.*.*", "behind.*.*", "place.*", "owner.*", "sign.*", "loss.log", "loss.mailboxes", native.MarkKindMail + ".*.*"} {
		publish = append(publish, kvSubjects+native.FanoutBucket+"."+key)
	}
	publish = append(publish,
		kvSubjects+topology.FanoutLivenessBucket+".*",
		kvSubjects+topology.SessionMarksBucket+"."+native.MarkKindMark+".*.*",
		contracts.LegionWakeSubject("*"),
		bus.PrivateLegionWakeSubjects(),
	)
	read := []string{bus.Stream, native.MailboxStream, fanout, liveness, kvStream + bus.PrivateProjectsBucket,
		kvStream + sessionRecordsBucket, kvStream + topology.SessionMarksBucket, kvStream + native.PresenceBucket}
	for _, stream := range append(slices.Clone(read), kvStream+native.TransfersBucket) {
		publish = append(publish, jsAPI+"STREAM.MSG.GET."+stream)
	}
	for _, stream := range read {
		publish = append(publish, jsAPI+"STREAM.INFO."+stream)
	}
	publish = append(publish, LoginSubject)
	for _, reader := range fanoutReaders() {
		consumer := reader.Stream + "." + reader.Consumer.Config.Durable
		publish = append(publish,
			jsAPI+"CONSUMER.RESET."+consumer,
			jsAPI+"CONSUMER.MSG.NEXT."+consumer,
			jsAck+consumer+".>",
			jsAPI+"CONSUMER.LEADER.STEPDOWN."+consumer,
		)
	}
	return built(Permissions{Publish: publish, Subscribe: []string{FanoutInbox + ".>"}})
}

// FanoutAnswer is the grant of fan-out's answering login, the kind KindFanoutAnswer: it hears
// FanoutAsk and publishes only under the reply prefixes of the listeners and of Dispatch
// (FanoutListenerAnswers, FanoutDispatchAnswers). It reaches no store.
func FanoutAnswer() Permissions {
	return built(Permissions{
		Publish:   []string{FanoutListenerAnswers + ".>", FanoutDispatchAnswers + ".>"},
		Subscribe: []string{FanoutAsk},
	})
}

func fanoutReaders() []topology.OwnerReader {
	// Readers refuses only an owner, and fan-out's grant names none.
	readers, _ := topology.Readers(nil)
	return slices.DeleteFunc(readers, func(reader topology.OwnerReader) bool { return !topology.FanoutReads(reader) })
}

func asksAboutItsLogin(p Permissions) bool {
	grant := Fanout()
	return slices.Equal(p.Publish, grant.Publish) && slices.Equal(p.Subscribe, grant.Subscribe) &&
		slices.Equal(p.PublishDeny, grant.PublishDeny) && slices.Equal(p.SubscribeDeny, grant.SubscribeDeny)
}
