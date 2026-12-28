package natscred

import (
	"context"

	"github.com/nats-io/nats.go"
)

type keeperReconnect struct {
	ctx  context.Context
	conn *nats.Conn
}

func (k keeperReconnect) ForceReconnect() error {
	if err := k.ctx.Err(); err != nil {
		return err
	}
	if gate, ok := k.conn.Opts.CustomDialer.(interface{ Reconnect(*nats.Conn) error }); ok {
		return gate.Reconnect(k.conn)
	}
	return k.conn.ForceReconnect()
}
