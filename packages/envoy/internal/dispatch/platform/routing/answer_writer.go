package routing

// JSONWriter lets a response writer retain control of JSON encoding, such as when it adds a
// write's recipients. WriteJSON delegates the status and body without writing a second answer.
type JSONWriter interface {
	WriteJSON(status int, body any)
}
