package topology

import "github.com/nats-io/nats.go"

// WaitingItemsBucket holds each item that a listener may not deliver because it cannot learn whether the
// item's receiver may have it, one key for each item, until a listener hands the item out.
//
// Its stream keeps an item without an age limit and refuses a new one at its byte limit, so no waiting
// item is dropped. It refuses a second message under a key that holds one, whoever stores it and with
// whatever headers. It takes an item out only by STREAM.MSG.DELETE of its one message: a purge and a
// roll-up, which can take more than one item, are refused. It answers no direct get.
const WaitingItemsBucket = "envoy_waiting_items"

const waitingItemsMaxBytes = 4 << 30

func waitingItemsStream() *nats.StreamConfig {
	stream := bucketStream(&nats.KeyValueConfig{Bucket: WaitingItemsBucket, History: 1, MaxBytes: waitingItemsMaxBytes, Storage: nats.FileStorage, Replicas: 3})
	stream.DiscardNewPerSubject = true
	stream.DenyDelete = false
	stream.DenyPurge = true
	stream.AllowRollup = false
	stream.AllowDirect = false
	return &stream
}
