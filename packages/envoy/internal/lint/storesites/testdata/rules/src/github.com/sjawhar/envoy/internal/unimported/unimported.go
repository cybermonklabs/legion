// Package unimported holds a site no root imports.
package unimported

import "github.com/nats-io/nats.go"

func Read(js nats.JetStreamContext) {
	js.StreamInfo("UNIMPORTED")
}
