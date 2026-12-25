// Command dispatch runs an installer whose OnSwitch closes no socket: the plant.
package main

import (
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/pglisten"
)

type documents struct{}

func (documents) CloseDocumentSockets() {}

func main() {
	listenerHub := &pglisten.Hub{}
	schemaWake := schemanodes.RegisterWake(listenerHub)
	startStoreLoops(schemaWake, documents{})
}
