package main

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"
)

func registerWakes(listenerHub *pglisten.Hub) <-chan struct{} {
	return schemanodes.RegisterWake(listenerHub)
}

// startStoreLoops builds the second installer, in another file than the first.
func startStoreLoops(wake <-chan struct{}, documentService documents) {
	second := &schemanodes.Installer{Wake: wake, OnSwitch: func() { documentService.CloseDocumentSockets() }} // want `^schemawake: cmd/dispatch builds 2 schemanodes\.Installer values`
	second.Run()
}
