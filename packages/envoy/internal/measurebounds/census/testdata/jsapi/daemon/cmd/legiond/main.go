// Command legiond is the second program of the census's -jsapi test module, whose module path is
// the daemon's: its own site prints only when the census reads both programs.
package main

import (
	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/nats-io/nats.go"
)

func main() {
	js, err := (&nats.Conn{}).JetStream()
	if err != nil {
		panic(err)
	}
	_, err = js.StreamInfo("STREAM")
	eventline.APIError("main", "STREAM.INFO", err)
}
