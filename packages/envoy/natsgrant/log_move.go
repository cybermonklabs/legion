package natsgrant

import "github.com/sjawhar/envoy/topology"

// LogMoveInbox is the inbox prefix (nats.CustomInboxPrefix) of envoy-infra log-move, whose answers hold the
// messages of the log. So no other login may subscribe below it.
const LogMoveInbox = ReplyRoot + "._log_move"

// LogMoveSource is the grant by which envoy-infra log-move works on the servers that the log leaves. Of each
// of streams it reads the state, the messages and the readers, and changes the settings. It deletes no
// stream and no message there. Of the events of CI, which stay, it reads only how far ClickHouse has read them.
func LogMoveSource(streams []string) Permissions {
	calls := append(logMoveCalls(streams),
		jsAPI+"STREAM.INFO."+topology.CIEventsStream, jsAPI+"CONSUMER.INFO."+topology.CIEventsStream+"."+ClickHouseCIDurable,
	)
	for _, stream := range streams {
		calls = append(calls, jsAPI+"CONSUMER.LIST."+stream)
	}
	return logMove(calls)
}

// LogMoveTarget is the grant by which envoy-infra log-move works on the servers that the log goes to, in the
// account of streams: it reads and changes each stream as LogMoveSource does, makes, deletes and purges it, and
// makes its readers and sets their place.
func LogMoveTarget(streams []string) Permissions {
	calls := logMoveCalls(streams)
	for _, stream := range streams {
		calls = append(calls,
			jsAPI+"STREAM.CREATE."+stream, jsAPI+"STREAM.DELETE."+stream, jsAPI+"STREAM.PURGE."+stream,
			jsAPI+"CONSUMER.CREATE."+stream+".>", jsAPI+"CONSUMER.RESET."+stream+".*",
		)
	}
	return logMove(calls)
}

func logMove(calls []string) Permissions {
	return built(Permissions{Publish: calls, Subscribe: []string{LogMoveInbox + ".>"}})
}

func logMoveCalls(streams []string) []string {
	var calls []string
	for _, stream := range streams {
		calls = append(calls,
			jsAPI+"STREAM.INFO."+stream, jsAPI+"STREAM.UPDATE."+stream, jsAPI+"STREAM.MSG.GET."+stream,
			jsAPI+"CONSUMER.CREATE."+stream, jsAPI+"CONSUMER.MSG.NEXT."+stream+".*", jsAPI+"CONSUMER.DELETE."+stream+".*",
		)
	}
	return calls
}
