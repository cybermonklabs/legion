// Package api is a package of the server program that imports a package below the fixture's
// directory, and one there that declares no function.
package api

import (
	"github.com/cybermonklabs/legion/packages/envoy/going/eval"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery/deliveryseed/sub"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery/deliveryseed/types" // allowed: a package that declares no function holds no write
)

// Serve serves.
func Serve() {
	sub.Rows()
	_ = types.Row{}
	eval.WriteSeed()
}
