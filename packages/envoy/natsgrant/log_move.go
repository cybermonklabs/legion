package natsgrant

import "github.com/sjawhar/envoy/topology"

// The log moves to other servers by two programs. The command envoy-infra log-move reads the stores and changes
// none. It asks the service envoy-infra log-stores for each change, by an act on LogStoresRequests.<store>.<act>.
// Only the command may publish there, and only the service may subscribe.
const (
	// LogMoveInbox is the inbox prefix (nats.CustomInboxPrefix) of the command, whose answers hold the messages
	// of the log. So no other login may subscribe below it.
	LogMoveInbox = ReplyRoot + "._log_move"
	// LogStoresInbox is the inbox prefix of the service.
	LogStoresInbox = ReplyRoot + "._log_stores"
	// LogStoresRequests is the prefix of the requests.
	LogStoresRequests = "envoy.log_stores.v1"
	// LogStoresQueue is the queue group in which the service hears them, so that one of two copies takes each.
	LogStoresQueue = "log-stores"
)

// LogCompareReaders are the names of the readers by which the command compares a store: one for each of the servers
// that the log goes to, and the first alone on those that it leaves. The service makes and deletes them. The names are
// fixed, so the command can read through no other program's reader.
func LogCompareReaders() []string {
	return []string{"log-stores-compare-1", "log-stores-compare-2", "log-stores-compare-3"}
}

// LogMoveSource is the grant of the command on the servers that the log leaves. Of each of streams it reads the
// state, the messages and the readers. Of the events of CI, which stay, it reads only how far ClickHouse has read
// them. It changes nothing.
func LogMoveSource(streams []string) Permissions {
	calls := append(logMoveReads(streams, LogCompareReaders()[:1]),
		jsAPI+"STREAM.INFO."+topology.CIEventsStream, jsAPI+"CONSUMER.INFO."+topology.CIEventsStream+"."+ClickHouseCIDurable,
	)
	return built(Permissions{Publish: calls, Subscribe: []string{LogMoveInbox + ".>"}})
}

// LogMoveTarget is the grant of the command on the servers that the log goes to, in the account of streams: it
// reads each as LogMoveSource does, and asks the service for its changes.
func LogMoveTarget(streams []string) Permissions {
	calls := logMoveReads(streams, LogCompareReaders())
	for _, stream := range streams {
		calls = append(calls, LogStoresRequests+"."+stream+".>")
	}
	return built(Permissions{Publish: calls, Subscribe: []string{LogMoveInbox + ".>"}})
}

func logMoveReads(streams, readers []string) []string {
	var calls []string
	for _, stream := range streams {
		calls = append(calls, jsAPI+"STREAM.INFO."+stream, jsAPI+"STREAM.MSG.GET."+stream, jsAPI+"CONSUMER.LIST."+stream)
		for _, reader := range readers {
			calls = append(calls, jsAPI+"CONSUMER.MSG.NEXT."+stream+"."+reader)
		}
	}
	return calls
}

// LogStoresSource is the grant of the service on the servers that the log leaves: it changes the settings of each
// of streams, and makes and deletes the reader that compares it. It reads no message, and it makes, deletes and
// purges no stream there.
func LogStoresSource(streams []string) Permissions {
	reader := LogCompareReaders()[:1]
	calls := logStoresCalls(streams, reader)
	for _, stream := range streams {
		calls = append(calls, jsAPI+"CONSUMER.CREATE."+stream+"."+reader[0])
	}
	return built(Permissions{Publish: calls, Subscribe: []string{LogStoresInbox + ".>"}})
}

// LogStoresTarget is the grant of the service on the servers that the log goes to, in the account of streams: it
// makes, changes, purges and deletes each, makes its readers and sets their place. It reads no message. It hears the
// command's requests, and answers below the command's inbox alone.
func LogStoresTarget(streams []string) Permissions {
	calls := append(logStoresCalls(streams, LogCompareReaders()), LogMoveInbox+".>")
	hears := []string{LogStoresInbox + ".>"}
	for _, stream := range streams {
		calls = append(calls,
			jsAPI+"STREAM.CREATE."+stream, jsAPI+"STREAM.DELETE."+stream, jsAPI+"STREAM.PURGE."+stream,
			jsAPI+"CONSUMER.CREATE."+stream+".>", jsAPI+"CONSUMER.RESET."+stream+".*",
		)
		hears = append(hears, LogStoresRequests+"."+stream+".> "+LogStoresQueue)
	}
	return built(Permissions{Publish: calls, Subscribe: hears})
}

func logStoresCalls(streams, readers []string) []string {
	var calls []string
	for _, stream := range streams {
		calls = append(calls, jsAPI+"STREAM.INFO."+stream, jsAPI+"STREAM.UPDATE."+stream, jsAPI+"CONSUMER.LIST."+stream)
		for _, reader := range readers {
			calls = append(calls, jsAPI+"CONSUMER.DELETE."+stream+"."+reader)
		}
	}
	return calls
}
