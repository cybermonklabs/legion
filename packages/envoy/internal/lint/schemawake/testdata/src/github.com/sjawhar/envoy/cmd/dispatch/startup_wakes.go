package main

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"
)

// registerWakes registers the server's wakes on the shared listener.
func registerWakes(listenerHub *pglisten.Hub) <-chan struct{} {
	return schemanodes.RegisterWake(listenerHub) // allowed: the registration through RegisterWake, in startup_wakes.go
}
