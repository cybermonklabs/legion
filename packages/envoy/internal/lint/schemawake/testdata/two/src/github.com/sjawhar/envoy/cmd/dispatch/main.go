// Command dispatch builds two installers, in two files.
package main

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"
)

type documents struct{}

func (documents) CloseDocumentSockets() {}

func main() {
	listenerHub := &pglisten.Hub{}
	documentService := documents{}
	wake := registerWakes(listenerHub)
	first := &schemanodes.Installer{Wake: wake, OnSwitch: documentService.CloseDocumentSockets} // want `^schemawake: cmd/dispatch builds 2 schemanodes\.Installer values, and it builds one, which closes the document sockets when the schema it serves moves$`
	first.Run()
	startStoreLoops(wake, documentService)
}
