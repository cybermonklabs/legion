package api // want `^copyrule: internal/dispatch/api calls no copyrule\.Holder: each road of a mention's copy reads the copy rule through Holder`

// sendMention is the API's send of a mention, which no longer asks Holder: the deleted control's
// road that no longer calls it.
func sendMention(send func(string)) {
	send("s1")
}
