package natsgrant

import "github.com/sjawhar/envoy/topology"

func keptNoticesPublish() string {
	return topology.KeptNoticesSubjects
}

func keptNoticesDurable() []string {
	durable := topology.KeptNoticesStream + "." + topology.KeptNoticesDurable
	return []string{
		jsAPI + "CONSUMER.INFO." + durable,
		jsAPI + "CONSUMER.CREATE." + durable,
		jsAPI + "CONSUMER.MSG.NEXT." + durable,
		jsAck + durable + ".>",
	}
}
