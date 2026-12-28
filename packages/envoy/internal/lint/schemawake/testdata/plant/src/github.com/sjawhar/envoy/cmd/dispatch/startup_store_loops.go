package main

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/schemanodes"

func refreshRegistrySchema() {}

func startStoreLoops(schemaWake <-chan struct{}, documentService documents) {
	documentService.CloseDocumentSockets()
	go (&schemanodes.Installer{ // want `^schemawake: the schemanodes\.Installer of cmd/dispatch has an OnSwitch that calls CloseDocumentSockets 0 times, and it calls it once: a browser admitted on the schema the process no longer serves must connect again$`
		Wake: schemaWake,
		OnSwitch: func() {
			refreshRegistrySchema()
		},
	}).Run()
}
