// Command dispatch is the server, the one root of the rule.
package main

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliveryseed" // want `^fixtureimports: the server program imports internal/dispatch/delivery/deliveryseed, which declares functions in the directory of internal/dispatch/delivery/deliveryseed/deliveryseed\.go: the server must not import a package that seeds issue rows \(fixtureimports\.Writers\)`
)

func main() {
	api.Serve()
	deliveryseed.Seed()
}
