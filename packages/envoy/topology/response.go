package topology

// ResponseType is how many answers a request across an account takes: one (ResponseSingleton) or a
// stream of them (ResponseStream), as nats-server's response_type of a service export names them.
// Its zero value is no type, and the layout refuses a row that carries none (natslayout.Declared)
// rather than reading it as the server's default.
type ResponseType int

// The response types a row carries.
const (
	ResponseSingleton ResponseType = iota + 1
	ResponseStream
)
