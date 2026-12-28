package main

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery/deliveryseed/sub" // allowed: a test file's import is no import of the server program
)

func TestSeed(t *testing.T) { sub.Rows() }
