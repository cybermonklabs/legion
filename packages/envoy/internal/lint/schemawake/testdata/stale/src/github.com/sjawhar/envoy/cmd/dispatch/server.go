// Command dispatch has no startup_wakes.go.
package main // want `^schemawake: cmd/dispatch has no startup_wakes\.go, the file that registers the block schema's wake$`

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"
)

type documents struct{}

func (documents) CloseDocumentSockets() {}

func main() {
	listenerHub := &pglisten.Hub{}
	documentService := documents{}
	go (&schemanodes.Installer{ // allowed: one installer, whose OnSwitch closes the sockets once
		Wake:     schemanodes.RegisterWake(listenerHub),
		OnSwitch: func() { documentService.CloseDocumentSockets() },
	}).Run()
}
