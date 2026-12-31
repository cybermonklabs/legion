package intake

import (
	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/nats-io/nats.go"
)

// unsubscribe is no site: a subscription's Unsubscribe deletes a consumer only for one whose
// consumer nats.go made, and nats.go makes one of each request's own reply subscription.
func unsubscribe(sub *nats.Subscription) error {
	return sub.Unsubscribe()
}

// starter is an interface of the module whose implementation reaches an API request only through
// a callback, and one only through a site that writes its own line: neither is a site.
type starter interface {
	Start() error
}

type reconnects struct {
	js          nats.JetStreamContext
	onReconnect func()
}

// Start hands reconnect over to run later, which Start does not wait on.
func (r *reconnects) Start() error {
	r.onReconnect = r.reconnect
	return nil
}

func (r *reconnects) reconnect() {
	_, err := r.js.StreamInfo("STREAM")
	eventline.APIError("reconnects.reconnect", "STREAM.INFO", err)
}

type binds struct {
	js nats.JetStreamContext
}

// Start's request is bindDurable's, a site that writes its own line.
func (b binds) Start() error {
	return bindDurable(b.js)
}

func startAll(starters []starter) error {
	for _, s := range starters {
		if err := s.Start(); err != nil {
			return err
		}
	}
	return nil
}
