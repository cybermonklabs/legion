// Command dispatch is the server, the one root of the rule.
package main

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery/deliveryseed" // want `^fixtureimports: the server program imports internal/dispatch/delivery/deliveryseed, which declares functions in the directory of internal/dispatch/delivery/deliveryseed/deliveryseed\.go, a writer issuecolumns\.Writers exempts as imported by no package of the server`
)

func main() {
	api.Serve()
	deliveryseed.Seed()
}
