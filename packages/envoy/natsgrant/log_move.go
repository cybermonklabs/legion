package natsgrant

// LogMoveSource is the grant by which envoy-infra log-move works on the servers that the log leaves. Of each
// of streams it reads the state, the messages and the readers, and changes the settings. It deletes no
// stream and no message there.
func LogMoveSource(streams []string) Permissions {
	return operatorGrant(OperatorPhaseReleased, logMoveCalls(streams))
}

// LogMoveTarget is the grant by which envoy-infra log-move works on the servers that the log goes to, in the
// account of streams: LogMoveSource, and the making, the delete and the purge of each stream, and the making
// and the place of its readers.
func LogMoveTarget(streams []string) Permissions {
	calls := logMoveCalls(streams)
	for _, stream := range streams {
		calls = append(calls,
			jsAPI+"STREAM.CREATE."+stream, jsAPI+"STREAM.DELETE."+stream, jsAPI+"STREAM.PURGE."+stream,
			jsAPI+"CONSUMER.CREATE."+stream+".>", jsAPI+"CONSUMER.RESET."+stream+".*",
		)
	}
	return operatorGrant(OperatorPhaseReleased, calls)
}

func logMoveCalls(streams []string) []string {
	var calls []string
	for _, stream := range streams {
		calls = append(calls,
			jsAPI+"STREAM.INFO."+stream, jsAPI+"STREAM.UPDATE."+stream, jsAPI+"STREAM.MSG.GET."+stream, jsAPI+"CONSUMER.LIST."+stream,
			jsAPI+"CONSUMER.CREATE."+stream, jsAPI+"CONSUMER.MSG.NEXT."+stream+".*", jsAPI+"CONSUMER.DELETE."+stream+".*",
		)
	}
	return calls
}
