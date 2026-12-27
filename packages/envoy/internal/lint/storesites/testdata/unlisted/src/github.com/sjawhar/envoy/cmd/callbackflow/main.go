package main

import "github.com/nats-io/nats.go"

func main() {}

func unused(js nats.JetStreamContext) {
	ignore(js.StreamInfo, js)
}

func ignoredAlias(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	ignore(lookup, js)
}

func invoked(js nats.JetStreamContext) {
	invoke(js.StreamInfo)
}

func reassigned(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	lookup("S")
	lookup = js.StreamInfo
	lookup("S")
}

func captured(js nats.JetStreamContext) {
	first := js.StreamInfo
	lookup := first
	first = js.StreamInfo
	lookup("S")
	first("S")
}

func branches(js nats.JetStreamContext, choose bool) {
	lookup := js.StreamInfo
	if choose {
		lookup = js.StreamInfo
		lookup("S")
		return
	}
	lookup("S")
}

func alternatives(js nats.JetStreamContext, choose bool) {
	lookup := js.StreamInfo
	if choose {
		lookup = js.StreamInfo
	}
	lookup("S")
}

func ignore(_ func(string, ...nats.JSOpt) (*nats.StreamInfo, error), js nats.JetStreamContext) {
	js.StreamInfo("S")
}

func invoke(callback func(string, ...nats.JSOpt) (*nats.StreamInfo, error)) {
	callback("S")
}
