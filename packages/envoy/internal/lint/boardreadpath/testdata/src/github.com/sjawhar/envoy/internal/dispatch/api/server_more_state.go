package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
	facts "github.com/sjawhar/envoy/internal/dispatch/legionfacts"
)

// serverMoreState is state server embeds: a field whose type names a package imported under
// another name than its own, and a field that server's own field of the name shadows, so Go
// promotes it to no field of server.
type serverMoreState struct {
	named    map[string]facts.Row // want `^boardreadpath: the server holds the facts between requests: its field serverMoreState\.named is a map\[string\]legionfacts\.Row,`
	shadowed map[string]facts.Row // want `^boardreadpath: the server holds the facts between requests: its field serverMoreState\.shadowed is a map\[string\]legionfacts\.Row,`

	serverSharedState // allowed: the first path from server to serverSharedState
}

// serverOtherState is state server embeds after serverMoreState, which embeds serverSharedState
// too: a second path to it.
type serverOtherState struct {
	serverSharedState // allowed: its fields are reported once, under the first path the walk finds
}

// serverSharedState is reached from server by two embedding paths.
type serverSharedState struct {
	shared *metrics.Population // want `^boardreadpath: the server holds the facts between requests: its field serverMoreState\.serverSharedState\.shared is a \*metrics\.Population,`
}
