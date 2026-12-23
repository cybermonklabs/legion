package outbox // want `^copyrule: internal/dispatch/outbox/mentions\.go calls no copyrule\.Holder: each road of a mention's copy reads the copy rule through Holder`

// fallBack is the outbox's fallback pass, which asks Holder nowhere: a road of the outbox that
// does not call it.
func fallBack(send func(string)) {
	send("s1")
}
