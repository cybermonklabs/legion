// Command other is a main package that imports the fixture, which the rule does not judge: it is
// judged in the pass of cmd/dispatch alone.
package main

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery/deliveryseed" // allowed: another main package is no server

func main() { deliveryseed.Seed() }
