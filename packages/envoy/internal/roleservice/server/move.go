package server

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

// MoveCredential is the login of the program that moves a group of roles, on the servers of either set.
func MoveCredential(values Values) nats.Option {
	option, _ := natscred.RoleMove(values.credential)
	return option
}

// ConnectMove signs in to values.NativeNATSURLs by MoveCredential. The connection is never made again: ended hears why it
// is gone, and hears that also of one that its caller has closed.
func ConnectMove(ctx context.Context, values Values, ended func(error), logger *slog.Logger) (*nats.Conn, error) {
	return connectMove(ctx, "envoy-role-move-native", values.NativeNATSURLs, MoveCredential(values), natsgrant.RoleMoveInbox, ended, logger)
}

// ConnectMoveCensus signs in to values.NATSURLs by the login of that program in the system account, which reads who is
// connected. It ends as the connection of ConnectMove does.
func ConnectMoveCensus(ctx context.Context, values Values, ended func(error), logger *slog.Logger) (*nats.Conn, error) {
	option, _ := natscred.RoleMoveCensus(values.credential)
	return connectMove(ctx, "envoy-role-move-census", values.NATSURLs, option, natsgrant.RoleMoveCensusInbox, ended, logger)
}

func connectMove(ctx context.Context, name string, urls []string, credential nats.Option, inbox string, ended func(error), logger *slog.Logger) (*nats.Conn, error) {
	conn, err := connect(ctx, name, urls, credential, inbox, logger, nats.ClosedHandler(func(conn *nats.Conn) {
		ended(fmt.Errorf("%s: %w", name, cmp.Or(conn.LastError(), nats.ErrConnectionClosed)))
	}))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return conn, nil
}
