package promotedfixture

import "github.com/nats-io/nats.go"

type hidden = nats.Conn

// Holder exposes native methods without exporting the embedded field's name.
type Holder struct{ *hidden }

// New constructs a holder for the recorder's external-package regression.
func New(conn *nats.Conn) Holder { return Holder{hidden: conn} }
