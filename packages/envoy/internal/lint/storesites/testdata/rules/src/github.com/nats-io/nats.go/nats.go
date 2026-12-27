// Package nats is the part of github.com/nats-io/nats.go the rule's tests call.
package nats

type JSOpt interface{}

type StreamInfo struct{}

type KeyValueConfig struct {
	Bucket string
}

type KeyValueStatus interface{}

type JetStreamManager interface {
	StreamInfo(stream string, opts ...JSOpt) (*StreamInfo, error)
}

type KeyValueManager interface {
	KeyValue(bucket string) (KeyValue, error)
	CreateKeyValue(cfg *KeyValueConfig) (KeyValue, error)
}

type KeyValue interface {
	Status() (KeyValueStatus, error)
}

type JetStreamContext interface {
	JetStreamManager
	KeyValueManager
}
