// Package refs holds a writer whose store write comes from a package above it: queueStamp, which
// api's answerCommentDelivery covers through QueueStamp.
package refs

// queueStamp stamps a block link's source_seq, which a tuple projects.
func queueStamp(seq int) {
	_ = "update block_refs set source_seq = $1 where id = $2"
}

// QueueStamp stamps the links of an item.
func QueueStamp(seq int) { queueStamp(seq) }
