package nativeclient

// thinHandledAbove counts the copies above the answered place whose message is handled, for a core that keeps the copies of
// the present mailbox in a list of their own.
func thinHandledAbove(b *inbox) (n uint64) {
	for _, copied := range b.copies {
		if copied.Seq > b.stands.Seq && b.isDone(copied.id) {
			n++
		}
	}
	return n
}
