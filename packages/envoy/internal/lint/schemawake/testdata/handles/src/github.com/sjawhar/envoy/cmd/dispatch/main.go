// Command dispatch registers the schema's wake outside startup_wakes.go and builds no installer.
package main // want `^schemawake: cmd/dispatch builds no schemanodes\.Installer, so nothing reinstalls the block schema or closes the document sockets when it moves$`

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"
)

func main() {
	listenerHub := &pglisten.Hub{}
	<-schemanodes.RegisterWake(listenerHub) // a registration outside startup_wakes.go stands for none
	registerWakes()
}
