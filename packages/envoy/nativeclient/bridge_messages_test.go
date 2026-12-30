package nativeclient

// thinHandledAbove counts the copies above the answered place whose message is handled, for a core with one record for
// each message.
func thinHandledAbove(b *inbox) (n uint64) {
	for _, k := range b.known {
		for _, c := range k.copies {
			if c.store == b.store && c.Seq > b.stands.Seq && k.state == messageIsHandled {
				n++
			}
		}
	}
	return n
}
