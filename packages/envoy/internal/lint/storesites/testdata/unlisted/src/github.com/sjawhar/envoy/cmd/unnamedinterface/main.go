package main

import (
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/adapter"
)

func read(value any) {
	if reader, ok := value.(interface {
		StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error)
	}); ok {
		_, _ = reader.StreamInfo("PROBE")
	}
}

func open(value any) {
	type opener interface {
		Open(bucket string) error
	}
	if o, ok := value.(opener); ok {
		_ = o.Open("envoy_probe")
	}
}

func name(value any) {
	if named, ok := value.(interface{ Name() string }); ok {
		_ = named.Name()
	}
}

func main() {
	var js nats.JetStreamContext
	read(js)
	open(adapter.Opener{JS: js})
	name(js)
}
