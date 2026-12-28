// Command dispatch holds a second setter of the form gate.
package main

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"

func plantedGate(documents *docs.API, gate func(string) error) {
	documents.SetFormGate(gate) // want `^formgate: cmd/dispatch/main\.go: plantedGate sets the form gate of a document service, 1 times where formgate\.FormGateSetter names it 0: build the form with api\.NewSpecForm, which sets its gate`
}

func main() {}
