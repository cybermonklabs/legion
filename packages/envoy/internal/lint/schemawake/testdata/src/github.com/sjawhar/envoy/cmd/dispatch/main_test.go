package main

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"
)

func TestAServerTestIsOutsideTheRule(t *testing.T) {
	var hub pglisten.Hub
	hub.Handle(schemanodes.Channel, func(string) {}) // allowed: a test file of the server is outside the rule
	_ = &schemanodes.Installer{}                     // allowed: a test file's installer is no second installer of the server
}
