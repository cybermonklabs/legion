package main

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"
)

// startStoreLoops runs the server's one installer, in a file other than main.go.
func startStoreLoops(schemaWake <-chan struct{}, documentService documents) {
	go (&schemanodes.Installer{ // allowed: the server's one installer, whose OnSwitch closes the sockets once, in any non-test file
		Wake: schemaWake,
		OnSwitch: func() {
			documentService.CloseDocumentSockets()
		},
	}).Run()
}

// another registers a handler in a file other than main.go.
func another(hub *pglisten.Hub) {
	hub.Handle(schemanodes.Channel, func(string) {}) // want `^schemawake: other\.go registers the block schema's channel as a notification handler`
}
