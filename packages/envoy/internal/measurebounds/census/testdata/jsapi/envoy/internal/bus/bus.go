// Package bus stands in for Envoy's bus in the census's -jsapi test: five of its request helpers
// and one of its wrappers, which census/callers.go lists, and a forwarder, which jsapi.go lists.
package bus

import (
	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/nats-io/nats.go"
)

type KeyValue struct {
	JS nats.JetStreamContext
}

// Get is a request helper whose body makes an API request, so its own call of nats.go is no site
// and each call of Get is one.
func (kv KeyValue) Get(key string) error {
	_, err := kv.JS.StreamInfo("KV_bucket")
	return err
}

// Put is a request helper whose API request a function of its own makes, which holds that
// request's site, so a call of Put is no site.
func (kv KeyValue) Put(key string) error {
	return kv.sentAgain()
}

func (kv KeyValue) sentAgain() error {
	_, err := kv.JS.StreamInfo("KV_bucket")
	eventline.APIError("KeyValue.sentAgain", "STREAM.INFO", err)
	return err
}

type Client struct{}

// refusalReads stands in for one of the bus's wrappers of a legacy JetStream context.
type refusalReads struct {
	nats.JetStreamContext
}

// ConsumerInfo sends its request through the context it wraps, which is no site.
func (r refusalReads) ConsumerInfo(stream, consumer string) (*nats.ConsumerInfo, error) {
	return r.JetStreamContext.ConsumerInfo(stream, consumer)
}

// stream sends nothing.
func (r refusalReads) stream() string {
	return "STREAM"
}

// ensureDurable calls the wrapper's methods by name: ConsumerInfo, which sends a request, is a
// site, and stream is none.
func (c *Client) ensureDurable(r refusalReads) error {
	_, err := r.ConsumerInfo(r.stream(), "durable")
	eventline.APIError("Client.ensureDurable", "CONSUMER.INFO", err)
	return err
}

// Status is a request helper that handles its answer itself, in a function literal of its body,
// and writes the line naming itself: INNER.
func (kv KeyValue) Status() error {
	read := func() error {
		_, err := kv.JS.StreamInfo("KV_bucket")
		eventline.APIError("KeyValue.Status", "STREAM.INFO", err)
		return err
	}
	return read()
}

// AddConsumer reads the consumer's info before its create and handles that answer itself, so the
// wrapper writes the read's line, naming itself: INNER.
func (r refusalReads) AddConsumer(stream string) error {
	_, err := r.JetStreamContext.ConsumerInfo(stream, "durable")
	eventline.APIError("refusalReads.AddConsumer", "CONSUMER.INFO", err)
	return err
}

// DeleteConsumer's line names a function other than its own: STRAY.
func (r refusalReads) DeleteConsumer(stream string) error {
	_, err := r.JetStreamContext.ConsumerInfo(stream, "durable")
	eventline.APIError("refusalReads.AddConsumer", "CONSUMER.INFO", err)
	return err
}
