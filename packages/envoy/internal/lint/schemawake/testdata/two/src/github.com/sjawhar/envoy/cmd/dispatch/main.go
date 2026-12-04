// Command dispatch builds two installers.
package main

import (
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/pglisten"
)

type documents struct{}

func (documents) CloseDocumentSockets() {}

func main() {
	listenerHub := &pglisten.Hub{}
	documentService := documents{}
	wake := schemanodes.RegisterWake(listenerHub)
	first := &schemanodes.Installer{Wake: wake, OnSwitch: documentService.CloseDocumentSockets}               // want `^schemawake: main\.go builds 2 schemanodes\.Installer values, and it builds one, which closes the document sockets when the schema it serves moves$`
	second := &schemanodes.Installer{Wake: wake, OnSwitch: func() { documentService.CloseDocumentSockets() }} // want `^schemawake: main\.go builds 2 schemanodes\.Installer values`
	first.Run()
	second.Run()
}
