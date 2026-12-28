// Command dispatch runs an installer whose OnSwitch closes no socket: the plant.
package main

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"
)

type documents struct{}

func (documents) CloseDocumentSockets() {}

func main() {
	listenerHub := &pglisten.Hub{}
	schemaWake := schemanodes.RegisterWake(listenerHub)
	startStoreLoops(schemaWake, documents{})
}
