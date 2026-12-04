// Command dispatch registers the wake on another hub and builds no installer.
package main // want `^schemawake: main\.go does not register the block schema's channel through schemanodes\.RegisterWake\(listenerHub\)$` `^schemawake: main\.go builds no schemanodes\.Installer, so nothing reinstalls the block schema or closes the document sockets when it moves$`

import (
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/pglisten"
)

func main() {
	otherHub := &pglisten.Hub{}
	<-schemanodes.RegisterWake(otherHub)
}
