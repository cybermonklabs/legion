// Command legion is one of the two programs of the census's -jsapi test module, whose module path
// is the daemon's: it builds internal/intake and internal/kv, and not internal/unbuilt.
package main

import (
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/kv"
)

func main() {
	js, err := (&nats.Conn{}).JetStream()
	if err != nil {
		panic(err)
	}
	intake.Run(kv.Bucket{JS: js})
}
