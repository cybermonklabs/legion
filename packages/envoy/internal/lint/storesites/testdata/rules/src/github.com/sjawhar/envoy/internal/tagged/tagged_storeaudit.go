//go:build storeaudit

package tagged

import "github.com/nats-io/nats.go"

func audited(js nats.JetStreamContext) {
	js.StreamInfo("TAGGED")
}
