// Command dispatch runs an installer whose OnSwitch closes the sockets twice.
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
	installer := schemanodes.Installer{ // want `^schemawake: the schemanodes\.Installer of cmd/dispatch has an OnSwitch that calls CloseDocumentSockets 2 times`
		Wake: schemanodes.RegisterWake(listenerHub),
		OnSwitch: func() {
			documentService.CloseDocumentSockets()
			defer documentService.CloseDocumentSockets()
		},
	}
	installer.Run()
}
