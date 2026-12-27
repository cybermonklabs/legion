//go:build storeaudit

package main

import "github.com/nats-io/nats.go"

func unregisteredStoreaudit(js nats.JetStreamManager) (*nats.StreamInfo, error) {
	return js.StreamInfo("CONTROL_STOREAUDIT")
}
