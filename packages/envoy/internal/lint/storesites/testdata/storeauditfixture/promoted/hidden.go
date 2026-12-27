package promoted

import "github.com/nats-io/nats.go"

type connection = nats.Conn

// Holder promotes a connection through a field that no other package can name.
type Holder struct{ *connection }

func NewHolder(conn *nats.Conn) *Holder { return &Holder{conn} }

func (holder *Holder) Replace(conn *nats.Conn) { holder.connection = conn }

// Outer holds the connection in a struct type that has no name.
type Outer struct{ Held struct{ *connection } }

func NewOuter(conn *nats.Conn) Outer {
	var outer Outer
	outer.Held.connection = conn
	return outer
}

type accepted struct{ *connection }

// Factory accepts an inferred concrete publisher whose name is private.
type Factory struct{}

func (Factory) Accept(accepted) {}

func MakeAccepted(conn *nats.Conn) accepted { return accepted{conn} }
