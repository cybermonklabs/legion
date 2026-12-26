package pgproto3

type Frontend struct{}

type Query struct {
	String string
}

func (*Frontend) Send(query *Query) {}

func (*Frontend) Flush() {}
