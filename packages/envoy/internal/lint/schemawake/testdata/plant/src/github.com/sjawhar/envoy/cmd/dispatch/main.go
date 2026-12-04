// Command dispatch runs an installer whose OnSwitch closes no socket: the plant.
package main

import (
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/pglisten"
)

type documents struct{}

func (documents) CloseDocumentSockets() {}

func refreshRegistrySchema() {}

func main() {
	listenerHub := &pglisten.Hub{}
	documentService := documents{}
	schemaWake := schemanodes.RegisterWake(listenerHub)
	documentService.CloseDocumentSockets()
	go (&schemanodes.Installer{ // want `^schemawake: the schemanodes\.Installer of main\.go has an OnSwitch that calls CloseDocumentSockets 0 times, and it calls it once: a browser admitted on the schema the process no longer serves must connect again$`
		Wake: schemaWake,
		OnSwitch: func() {
			refreshRegistrySchema()
		},
	}).Run()
}
