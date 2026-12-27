// Package siterecord stands for the recorder, whose package the rule skips by its path.
package siterecord

import "github.com/nats-io/nats.go"

func Record(js nats.JetStreamContext) {
	js.StreamInfo("RECORDED")
}
