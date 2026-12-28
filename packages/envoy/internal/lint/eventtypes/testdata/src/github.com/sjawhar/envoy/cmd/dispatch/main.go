package main

import (
	_ "github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	_ "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/other"
)

func main() {
	_ = other.Emit("planted.root") // want `eventtypes: Dispatch writes "planted.root"`
	_ = other.Emit("other.listed")
}
