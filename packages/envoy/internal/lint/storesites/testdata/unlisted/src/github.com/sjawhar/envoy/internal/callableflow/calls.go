package callableflow

import "github.com/nats-io/nats.go"

type Lookup = func(string, ...nats.JSOpt) (*nats.StreamInfo, error)

func Invoke(callback Lookup) {
	callback("S")
}

func Replace(callback Lookup, js nats.JetStreamContext, replace bool) {
	if replace {
		callback = js.StreamInfo
	}
	callback("S")
}

func Forward(callback Lookup, js nats.JetStreamContext, replace bool) {
	Replace(callback, js, replace)
}
