package natsgrant

import "github.com/cybermonklabs/legion/packages/envoy/internal/bus"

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
