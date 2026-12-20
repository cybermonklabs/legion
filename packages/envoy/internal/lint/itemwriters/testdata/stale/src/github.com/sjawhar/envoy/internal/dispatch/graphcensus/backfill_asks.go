package graphcensus // want `^itemwriters: internal/dispatch/graphcensus/backfill_asks\.go writeAskBatch is an entry of itemwriters\.ItemRowWriters that answers no writer of an item row`

// writeAskBatches is the batch writer under a new name, which the entry does not name.
func writeAskBatches(exec func(string, ...any)) {
	exec(`update asks set node_id = $2 where id = $1`) // want `^itemwriters: internal/dispatch/graphcensus/backfill_asks\.go writeAskBatches writes an item row`
}
