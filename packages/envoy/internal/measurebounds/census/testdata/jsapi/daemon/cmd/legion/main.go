// Command legion is one of the two programs of the census's -jsapi test module, whose module path
// is the daemon's: it builds internal/intake and internal/kv, and not internal/unbuilt.
package main

import (
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/kv"
	"github.com/nats-io/nats.go"
)

func main() {
	js, err := (&nats.Conn{}).JetStream()
	if err != nil {
		panic(err)
	}
	intake.Run(kv.Bucket{JS: js})
}
