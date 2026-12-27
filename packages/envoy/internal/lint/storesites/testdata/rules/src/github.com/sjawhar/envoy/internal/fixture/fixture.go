// Package fixture holds a site only a root's test file imports.
package fixture

import "github.com/nats-io/nats.go"

func Read(js nats.JetStreamContext) {
	js.StreamInfo("FIXTURE")
}
