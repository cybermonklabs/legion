package bus

import (
	"context"

	"github.com/nats-io/nats.go"
)

// JSAPI is the subject of a JetStream API request of kind on names, as the module's own builder
// writes it: a call of it folds through its fact.
func JSAPI(kind string, names ...string) string {
	subject := "$JS.API." + kind
	for _, name := range names {
		subject += "." + name
	}
	return subject
}

// EnsureKeyValue opens cfg's bucket and makes it where it is missing: a helper, whose own calls
// are no sites, and each call of which is one.
func EnsureKeyValue(ctx context.Context, js nats.JetStreamContext, cfg *nats.KeyValueConfig) (nats.KeyValue, error) {
	kv, err := js.KeyValue(cfg.Bucket)
	if err == nil {
		return kv, nil
	}
	return js.CreateKeyValue(cfg)
}

// MakeStream makes the stream of cfg's bucket, whose configuration a function of the package
// builds and returns in a field: a helper, through the result's field path.
func MakeStream(js nats.JetStreamContext, cfg *nats.KeyValueConfig) error {
	made := built(cfg)
	_, err := js.AddStream(made.stream)
	return err
}

type answer struct {
	stream *nats.StreamConfig
}

func built(cfg *nats.KeyValueConfig) answer {
	if cfg.Bucket == "" {
		return answer{stream: nil}
	}
	stream := &nats.StreamConfig{Name: "KV_" + cfg.Bucket}
	return answer{stream: stream}
}

func RequestStream(ctx context.Context, nc *nats.Conn, verb, store string) {
	nc.RequestWithContext(ctx, "$JS.API.STREAM."+verb+"."+store, nil)
}
