package routing

// JSONWriter is a response writer that writes a JSON answer itself, such as the one that names a
// write's recipients in the answer. core.WriteJSON gives it the status and the body and writes
// nothing. Its method is exported for the reason that body_checks.go gives.
type JSONWriter interface {
	WriteJSON(status int, body any)
}
