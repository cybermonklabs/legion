package main

import "github.com/nats-io/nats.go"

type lookupFunc = func(string, ...nats.JSOpt) (*nats.StreamInfo, error)
type lookupSlice []lookupFunc

func main() {}

func shortCircuitAnd(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	_ = false && func() bool {
		lookup = js.StreamInfo
		return true
	}()
	lookup("S")
}

func immediateWriter(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	func() {
		lookup = js.StreamInfo
	}()
	lookup("S")
}
