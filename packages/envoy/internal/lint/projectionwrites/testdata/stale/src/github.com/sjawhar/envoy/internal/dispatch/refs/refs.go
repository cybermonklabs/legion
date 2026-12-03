// Package refs holds two writers CoveredAbove names.
package refs

// queueStamp stamps a block link's source_seq, which a tuple projects.
func queueStamp(seq int) {
	_ = "update block_refs set source_seq = $1 where id = $2"
}

// QueueStamp stamps the links of an item.
func QueueStamp(seq int) { queueStamp(seq) }

func queueOther(kind string) {
	_ = "update block_refs set kind = $1 where id = $2"
}

// QueueOther sets the kind of a link.
func QueueOther(kind string) { queueOther(kind) }
