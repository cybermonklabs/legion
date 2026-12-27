package returnedcallables

import "github.com/nats-io/nats.go"

type Lookup = func(string, ...nats.JSOpt) (*nats.StreamInfo, error)

func Give(js nats.JetStreamContext) Lookup        { return js.StreamInfo }
func Invoke(callback Lookup)                      { callback("S") }
func GiveWrapped(js nats.JetStreamContext) Lookup { return wrap(js.StreamInfo) }
func wrap[T ~func(string, ...nats.JSOpt) (*nats.StreamInfo, error)](callback T) Lookup {
	return func(name string, opts ...nats.JSOpt) (*nats.StreamInfo, error) { return callback(name, opts...) }
}
