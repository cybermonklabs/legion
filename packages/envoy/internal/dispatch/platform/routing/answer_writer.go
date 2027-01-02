package routing

// JSONWriter lets a response writer retain control of JSON encoding, such as when it adds a
// write's recipients. WriteJSON delegates the status and body without writing a second answer.
type JSONWriter interface {
	WriteJSON(status int, body any)
}

// StoredAnswerWriter is a response writer that adds to the answers it is given, such as a write's recipients,
// and adds nothing to one that follows SendAsStored.
type StoredAnswerWriter interface {
	SendAsStored()
}
