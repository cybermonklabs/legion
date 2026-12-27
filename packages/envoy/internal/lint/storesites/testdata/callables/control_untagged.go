//go:build !storeaudit

package main

import "github.com/nats-io/nats.go"

func unregisteredUntagged(js nats.JetStreamManager) (*nats.StreamInfo, error) {
	return js.StreamInfo("CONTROL_UNTAGGED")
}
