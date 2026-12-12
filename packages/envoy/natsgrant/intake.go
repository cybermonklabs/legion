package natsgrant

import (
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// IntakeReceiver is the public receiver's grant. It stores deliveries and puts or deletes body
// objects, checks its two stores and both provisioned durables at start, and subscribes only its
// own reply inbox. Object Put and Delete read an object's metadata with STREAM.MSG.GET, and
// Delete and a failed Put purge its chunks with STREAM.PURGE. NATS scopes both calls to the whole
// body stream, not to one object or to metadata subjects. So this credential can read any message
// of OBJ_envoy_intake_bodies, every body's chunks included, and purge any body's chunks. The
// receiver's code restricts both calls to its own attempt's object. The grant holds no consumer
// create, direct get, KV call, notification publish, pending-stream call or topology write.
func IntakeReceiver() Permissions {
	stream := "OBJ_" + bus.IntakeBodiesBucket
	return Permissions{
		Publish: []string{
			bus.IntakeDeliverySubjects + ".>",
			jsAPI + "STREAM.INFO." + bus.IntakeDeliveriesStream,
			jsAPI + "CONSUMER.INFO." + bus.IntakeDeliveriesStream + "." + bus.IntakeGitHubDurable,
			jsAPI + "CONSUMER.INFO." + bus.IntakeDeliveriesStream + "." + bus.IntakeSlackDurable,
			jsAPI + "STREAM.INFO." + stream,
			jsAPI + "STREAM.MSG.GET." + stream,
			jsAPI + "STREAM.PURGE." + stream,
			"$O." + bus.IntakeBodiesBucket + ".C.>",
			"$O." + bus.IntakeBodiesBucket + ".M.>",
		},
		Subscribe: []string{bus.IntakeReceiverInbox + ".>"},
	}
}

// IntakeProcessor is the private processor's grant. Its only consumers of the two interest
// streams are their provisioned durables: the delivery stream's two and the pending stream's one,
// each pulled and acknowledged. It reads a stored delivery and a pending copy by subject with the
// leader's STREAM.MSG.GET, and publishes on the delivery stream only the reclaim's fence subject
// and on the pending stream every pending subject, the pending fence among them. It lists, reads
// and deletes body objects with STREAM.MSG.GET and STREAM.PURGE and writes no body-store subject:
// each delete is two purges. It puts, lists, reads and deletes pending bodies. It reads and writes
// its four KV buckets with stream message gets, never direct gets; a put of the held key fence is
// a write of the held bucket. Watches, object reads and lists, and the hand-over's reader create
// ordered ephemeral consumers only on the body store, the pending body store and the two watched
// limits-retention buckets. NATS grants consumer creation by stream, not by a consumer
// configuration: a holder must keep those consumers ephemeral and ordered. No creation subject
// names either interest stream. Neither intake grant can create or change a stream, bucket or
// object store, including one that copies another stream through sources, a mirror or
// republish. It reads the notification stream's info so bus.Client discovers its deployed
// subjects. Its only notification publishes are GitHub's, Slack's and the CI lane's
// (notifications.ci.>, which ENVOY_CI_EVENTS captures, publishing with the expected-stream header
// alone and so with no JetStream call of that stream); it holds no Dispatch, role, agent or
// merge-decision publish lane. It subscribes its reply inbox and the coverage ask, and
// publishes every coverage answer, so it answers a Dispatch replica's ask on the replica's own
// reply family.
func IntakeProcessor() Permissions {
	bodies := "OBJ_" + bus.IntakeBodiesBucket
	pendingBodies := "OBJ_" + bus.IntakeCIPendingBodiesBucket
	publish := make([]string, 0, 53)
	publish = append(publish,
		jsAPI+"STREAM.INFO."+bus.Stream,
		jsAPI+"STREAM.INFO."+bus.IntakeDeliveriesStream,
		jsAPI+"STREAM.MSG.GET."+bus.IntakeDeliveriesStream,
		bus.IntakeDeliveryFenceSubject)
	for _, durable := range []string{bus.IntakeGitHubDurable, bus.IntakeSlackDurable} {
		publish = append(publish, intakeDurableCalls(bus.IntakeDeliveriesStream, durable)...)
	}
	publish = append(publish,
		jsAPI+"STREAM.INFO."+bodies,
		jsAPI+"STREAM.MSG.GET."+bodies,
		jsAPI+"STREAM.PURGE."+bodies)
	publish = append(publish, intakeOrderedConsumerCalls(bodies)...)
	publish = append(publish,
		jsAPI+"STREAM.INFO."+bus.IntakeCIPendingStream,
		jsAPI+"STREAM.MSG.GET."+bus.IntakeCIPendingStream,
		bus.IntakeCIPendingSubjects+".>")
	publish = append(publish, intakeDurableCalls(bus.IntakeCIPendingStream, bus.IntakeCIPendingDurable)...)
	publish = append(publish,
		jsAPI+"STREAM.INFO."+pendingBodies,
		jsAPI+"STREAM.MSG.GET."+pendingBodies,
		jsAPI+"STREAM.PURGE."+pendingBodies,
		"$O."+bus.IntakeCIPendingBodiesBucket+".C.>",
		"$O."+bus.IntakeCIPendingBodiesBucket+".M.>")
	publish = append(publish, intakeOrderedConsumerCalls(pendingBodies)...)
	for _, bucket := range []string{bus.IntakeHeldBucket, bus.CIStateBucket, bus.IntakeStateBucket, bus.WebhookRedeliveryBucket} {
		publish = append(publish,
			jsAPI+"STREAM.INFO."+kvStream+bucket,
			jsAPI+"STREAM.MSG.GET."+kvStream+bucket,
			kvSubjects+bucket+".>")
		if bucket == bus.CIStateBucket || bucket == bus.WebhookRedeliveryBucket {
			publish = append(publish, intakeOrderedConsumerCalls(kvStream+bucket)...)
		}
	}
	bucket := cievidence.EvidenceBucketName
	publish = append(publish,
		jsAPI+"STREAM.INFO."+kvStream+bucket,
		jsAPI+"STREAM.MSG.GET."+kvStream+bucket,
		kvSubjects+bucket+".>",
		jsAPI+"STREAM.NAMES")
	publish = append(publish, intakeOrderedConsumerCalls(kvStream+bucket)...)
	publish = append(publish,
		bus.CIRevisionSubjectPrefix+">",
		githubLane,
		contracts.SlackSubject("*", "*", ">"),
		bus.CISubjects+".>",
		bus.IntakeCoverageReplySubjects+".>")
	return Permissions{
		Publish:   publish,
		Subscribe: []string{bus.IntakeProcessorInbox + ".>", bus.IntakeCoverageAskSubject},
	}
}

// intakeDurableCalls holds the calls of a pull from one provisioned durable of stream: its info,
// which the start check reads, its pull and its acknowledgements. None creates or changes it.
func intakeDurableCalls(stream, durable string) []string {
	return []string{
		jsAPI + "CONSUMER.INFO." + stream + "." + durable,
		jsAPI + "CONSUMER.MSG.NEXT." + stream + "." + durable,
		jsAck + stream + "." + durable + ".>",
	}
}

// intakeOrderedConsumerCalls holds the calls of nats.go's ordered consumers on one limits stream.
// In contrast to KVWrite it grants neither stream create/update nor direct get, and the callers
// name only the four streams the processor reads through ordered consumers.
func intakeOrderedConsumerCalls(stream string) []string {
	return []string{
		jsAPI + "CONSUMER.CREATE." + stream + ".>",
		jsAPI + "CONSUMER.DELETE." + stream + ".>",
		jsFlow + stream + ".>",
	}
}
