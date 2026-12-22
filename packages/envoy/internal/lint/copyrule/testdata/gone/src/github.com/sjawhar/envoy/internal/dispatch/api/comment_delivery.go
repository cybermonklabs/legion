package api // want `^copyrule: internal/dispatch/api calls no copyrule\.Holder: each road of a mention's copy reads the copy rule through Holder`

// sendMention is the API's send of a mention, which asks Holder nowhere: a road of the API that
// does not call it.
func sendMention(send func(string)) {
	send("s1")
}
