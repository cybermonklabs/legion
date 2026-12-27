package rootcomposition

import "github.com/nats-io/nats.go"

type Lookup interface {
	StreamInfo(string, ...nats.JSOpt) (*nats.StreamInfo, error)
}

func Invoke(lookup Lookup) {
	lookup.StreamInfo("S")
}
