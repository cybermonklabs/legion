// Command dispatch stands in for the Dispatch server in the forwards module of the census's
// tests: it links package api and package served, which package api's program does not hold.
package main

import (
	"context"

	_ "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/indexer"
	"github.com/sjawhar/envoy/internal/dispatch/served"
)

func main() { _, _, _ = wire(), later(), dial() }

// wire stores Now and Then, two fields of the census's table of fields main wires in.
func wire() served.Options {
	options := served.Options{Now: func() string { return "now" }}
	options.Then = func() string { return "then" }
	return options
}

// later stores Later through served.Wiring, which served.Wire copies into Options.
func later() served.Options {
	return served.Wire(served.Wiring{Later: func() string { return "later" }})
}

// dial stores indexer.Endpoint.Token, a field package api's program writes too, with a token that
// indexes.
func dial() indexer.Endpoint {
	return indexer.Endpoint{Token: func() { indexer.Index(context.Background(), nil, "main") }}
}
