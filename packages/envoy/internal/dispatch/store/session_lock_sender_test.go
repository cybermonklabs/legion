package store

import (
	"bytes"
	"context"
	"encoding/binary"
	"net"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

type sessionLockWire struct {
	mu       sync.Mutex
	active   bool
	written  []byte
	writeErr error
	drainErr error
}

type sessionLockWireConn struct {
	net.Conn
	wire          *sessionLockWire
	readHeader    [5]byte
	readHeaderLen int
	readRemaining int
	readFailed    bool
}

func observeSessionLockWire(config *pgxpool.Config) *sessionLockWire {
	wire := &sessionLockWire{}
	dial := testdb.PlaintextObserverDial(&config.ConnConfig.Config)
	config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return &sessionLockWireConn{Conn: conn, wire: wire}, nil
	}
	return wire
}

func (wire *sessionLockWire) reset() {
	wire.mu.Lock()
	defer wire.mu.Unlock()
	wire.active = true
	wire.written = nil
}

func (wire *sessionLockWire) snapshot() []byte {
	wire.mu.Lock()
	defer wire.mu.Unlock()
	return slices.Clone(wire.written)
}

func (conn *sessionLockWireConn) Write(p []byte) (int, error) {
	conn.wire.mu.Lock()
	active, injected := conn.wire.active, conn.wire.writeErr
	conn.wire.mu.Unlock()
	if active && injected != nil {
		return 0, injected
	}
	n, err := conn.Conn.Write(p)
	if active && n > 0 {
		conn.wire.mu.Lock()
		conn.wire.written = append(conn.wire.written, p[:n]...)
		conn.wire.mu.Unlock()
	}
	return n, err
}

func (conn *sessionLockWireConn) Read(p []byte) (int, error) {
	conn.wire.mu.Lock()
	active, injected := conn.wire.active, conn.wire.drainErr
	conn.wire.mu.Unlock()
	if conn.readFailed {
		return 0, injected
	}
	n, err := conn.Conn.Read(p)
	if !active || injected == nil {
		return n, err
	}
	for i, b := range p[:n] {
		if conn.readRemaining > 0 {
			conn.readRemaining--
			continue
		}
		if conn.readHeaderLen == 0 && b == 'Z' {
			conn.readFailed = true
			if i == 0 {
				return 0, injected
			}
			return i, nil
		}
		conn.readHeader[conn.readHeaderLen] = b
		conn.readHeaderLen++
		if conn.readHeaderLen == len(conn.readHeader) {
			conn.readRemaining = int(binary.BigEndian.Uint32(conn.readHeader[1:])) - 4
			conn.readHeaderLen = 0
		}
	}
	return n, err
}

func sessionLockMessages(t *testing.T, wire *sessionLockWire) []pgproto3.FrontendMessage {
	t.Helper()
	var messages []pgproto3.FrontendMessage
	for raw := wire.snapshot(); len(raw) > 0; {
		if len(raw) < 5 {
			t.Fatalf("incomplete session socket message header: %x", raw)
		}
		length := int(binary.BigEndian.Uint32(raw[1:5])) + 1
		if length < 5 || length > len(raw) {
			t.Fatalf("invalid session socket message length %d in %x", length, raw)
		}
		message, err := pgproto3.NewBackend(bytes.NewReader(raw[:length]), nil).Receive()
		raw = raw[length:]
		if err != nil {
			t.Fatalf("decode the session socket writes: %v", err)
		}
		switch message := message.(type) {
		case *pgproto3.Parse:
			messages = append(messages, &pgproto3.Parse{Name: message.Name, Query: message.Query, ParameterOIDs: slices.Clone(message.ParameterOIDs)})
		case *pgproto3.Bind:
			parameters := make([][]byte, len(message.Parameters))
			for i := range parameters {
				parameters[i] = slices.Clone(message.Parameters[i])
			}
			messages = append(messages, &pgproto3.Bind{DestinationPortal: message.DestinationPortal, PreparedStatement: message.PreparedStatement,
				Parameters: parameters, ParameterFormatCodes: slices.Clone(message.ParameterFormatCodes), ResultFormatCodes: slices.Clone(message.ResultFormatCodes)})
		case *pgproto3.Describe:
			messages = append(messages, &pgproto3.Describe{ObjectType: message.ObjectType, Name: message.Name})
		case *pgproto3.Execute:
			messages = append(messages, &pgproto3.Execute{Portal: message.Portal, MaxRows: message.MaxRows})
		case *pgproto3.Sync:
			messages = append(messages, &pgproto3.Sync{})
		case *pgproto3.Close:
			messages = append(messages, &pgproto3.Close{ObjectType: message.ObjectType, Name: message.Name})
		case *pgproto3.Query:
			messages = append(messages, &pgproto3.Query{String: message.String})
		case *pgproto3.Terminate:
			messages = append(messages, &pgproto3.Terminate{})
		default:
			t.Fatalf("unexpected session socket message %T", message)
		}
	}
	return messages
}
