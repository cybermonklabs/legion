package onesource

import (
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"net"
)

func startTLS(conn net.Conn, config *tls.Config) (net.Conn, error) {
	ask := make([]byte, 8)
	binary.BigEndian.PutUint32(ask, 8)
	binary.BigEndian.PutUint32(ask[4:], sslRequest)
	if _, err := conn.Write(ask); err != nil {
		return nil, errors.Join(err, conn.Close())
	}
	answer := make([]byte, 1)
	if _, err := io.ReadFull(conn, answer); err != nil {
		return nil, errors.Join(err, conn.Close())
	}
	if answer[0] != 'S' {
		return nil, errors.Join(Refuse("the database takes no encrypted connection"), conn.Close())
	}
	return tls.Client(conn, config), nil
}
