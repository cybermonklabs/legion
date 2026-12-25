package nats

type Msg struct {
	Subject string
	Data    []byte
}

type PubAck struct{ Sequence uint64 }

type JetStreamContext interface {
	PublishMsg(m *Msg) (*PubAck, error)
}

type Conn struct{}

func (c *Conn) Publish(subject string, data []byte) error { return nil }
