package main

import (
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/pglisten"
)

// another is outside main.go, the one file of the server the rule reads.
func another(hub *pglisten.Hub) *schemanodes.Installer {
	hub.Handle(schemanodes.Channel, func(string) {}) // allowed: a file of the server other than main.go
	return &schemanodes.Installer{}                  // allowed: a file of the server other than main.go
}
