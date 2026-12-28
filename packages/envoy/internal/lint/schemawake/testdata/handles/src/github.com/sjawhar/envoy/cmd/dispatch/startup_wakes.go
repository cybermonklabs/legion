package main // want `^schemawake: startup_wakes\.go does not register the block schema's channel through schemanodes\.RegisterWake\(listenerHub\)$`

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"
)

// registerWakes registers the schema's wake on another hub than the shared listener.
func registerWakes() {
	otherHub := &pglisten.Hub{}
	<-schemanodes.RegisterWake(otherHub)
}
