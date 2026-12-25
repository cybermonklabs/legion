package nats

type JSOpt interface{}

type jsOpts struct {
	directGet     bool
	directNextFor string
}

func DirectGet() JSOpt { return &jsOpts{directGet: true} }

func DirectGetNext(subject string) JSOpt { return &jsOpts{directGet: true, directNextFor: subject} }

type RawStreamMsg struct {
	Subject  string
	Sequence uint64
}

type JetStreamContext interface {
	GetMsg(name string, seq uint64, opts ...JSOpt) (*RawStreamMsg, error)
	GetLastMsg(name, subject string, opts ...JSOpt) (*RawStreamMsg, error)
}
