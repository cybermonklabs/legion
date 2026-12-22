package outbox // want `^copyrule: internal/dispatch/outbox/intents\.go calls no copyrule\.Holder: each road of a mention's copy reads the copy rule through Holder`

// relayIntentLane is the relay's send of a mention's delivery intent, which asks Holder nowhere:
// the other road of the outbox that does not call it.
func relayIntentLane(send func(string)) {
	send("s1")
}
