package topology

// ResponseType is how many answers a request across a service crossing takes: one
// (ResponseSingleton) or a stream of them (ResponseStream), as nats-server's response_type of a
// service export names them. Its zero value is no type, which no row may carry, so a row written
// without one is refused (natslayout.TopologyInputs) rather than read as the server's default.
type ResponseType int

// The response types a crossing row carries.
const (
	ResponseSingleton ResponseType = iota + 1
	ResponseStream
)

// ServiceCrossingRow is one service crossing of a store's source into the account that holds the
// stream it feeds. Subject is the exporting account's subject and Local the importing account's own
// subject for it: Subject itself for a same-name crossing, or a literal alias under
// $JS.<alias>.API. for a JetStream API request into a JetStream-enabled account, whose own
// JetStream would otherwise answer the same $JS.API. subject beside the exporter.
type ServiceCrossingRow struct {
	Subject  string
	Local    string
	Response ResponseType
}

// StreamCrossingRow is one subject a store's source sends into the account that holds the stream it
// feeds, crossed as a stream.
type StreamCrossingRow struct {
	Subject string
}

// ContextSourceRows are the crossing rows of the context records' bucket's source into the
// notification stream's account: its services, the epoch consumer's info and reset under their
// alias and both flow-control forms under their own names, and the source's subjects.
type ContextSourceRows struct {
	Services []ServiceCrossingRow
	Streams  []StreamCrossingRow
}

// ContextSourceCrossing is the context records' source's crossing rows: none, since no stream
// sources that bucket yet.
func ContextSourceCrossing() ContextSourceRows { return ContextSourceRows{} }
