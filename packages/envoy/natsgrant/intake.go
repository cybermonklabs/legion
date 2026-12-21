package natsgrant

import "github.com/sjawhar/envoy/internal/bus"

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
	return built(Permissions{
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
	})
}
