package server

import (
	"cmp"
	"fmt"
	"log/slog"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

// MoveCredential is the login of the program that moves a group of roles, on the servers of either side.
func MoveCredential(values Values) nats.Option {
	option, _ := natscred.RoleMove(values.credential)
	return option
}

// ConnectMove signs in to the servers at urls by MoveCredential. The connection is never made again: ended hears why it is gone.
func ConnectMove(values Values, urls []string, ended func(error), logger *slog.Logger) (*nats.Conn, error) {
	return connect("envoy-role-move", urls, MoveCredential(values), natsgrant.RoleMoveInbox, logger, whenClosed("envoy-role-move", ended))
}

// ConnectMoveCensus signs in to values.NATSURLs by the login of that program in the system account, which reads who is connected.
// It ends as the connection of ConnectMove does.
func ConnectMoveCensus(values Values, ended func(error), logger *slog.Logger) (*nats.Conn, error) {
	option, _ := natscred.RoleMoveCensus(values.credential)
	return connect("envoy-role-move-census", values.NATSURLs, option, natsgrant.RoleMoveCensusInbox, logger, whenClosed("envoy-role-move-census", ended))
}

func whenClosed(name string, ended func(error)) nats.Option {
	return nats.ClosedHandler(func(conn *nats.Conn) {
		ended(fmt.Errorf("%s: %w", name, cmp.Or(conn.LastError(), nats.ErrConnectionClosed)))
	})
}
