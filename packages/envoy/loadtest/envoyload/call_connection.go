package envoyload

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"sync"
	"time"
)

// A CallConnection is the connection of an HTTP call that failed, by which a record can tell which
// side ended it. Reused is net/http's word for one from the client's pool, which can hold a
// connection that no request ever used: CarriedRequest says whether an earlier request went out on
// it. IdleMS is how long it had waited in the pool, nil for a new one. RequestWritten says that the
// socket took the whole request, and FirstResponseByteAt when the answer began, nil where none did.
type CallConnection struct {
	LocalPort           int        `json:"local_port"`
	Reused              bool       `json:"reused"`
	CarriedRequest      bool       `json:"carried_request"`
	IdleMS              *float64   `json:"idle_ms"`
	RequestWritten      bool       `json:"request_written"`
	FirstResponseByteAt *time.Time `json:"first_response_byte_at"`
}

type callError struct {
	error
	connection CallConnection
}

func (e *callError) Unwrap() error { return e.error }

func (e *callError) Error() string {
	return fmt.Sprintf("%v (connection %s)", e.error, workloadRaw(e.connection))
}

// url.Error asks the error it wraps, and only that one, whether it is a timeout.
func (e *callError) Timeout() bool {
	network, ok := errors.AsType[net.Error](e.error)
	return ok && network.Timeout()
}

func failedCallConnection(err error) *CallConnection {
	if failed, ok := errors.AsType[*callError](err); ok {
		return &failed.connection
	}
	return nil
}

type countedConn struct {
	net.Conn
	mu      sync.Mutex
	written int64
	refused bool
}

func (c *countedConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n, err := c.Conn.Write(p)
	c.written += int64(n)
	c.refused = c.refused || err != nil
	return n, err
}

func (c *countedConn) sent() (written int64, refused bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.written, c.refused
}

type dialFunc = func(ctx context.Context, network, address string) (net.Conn, error)

func countedDial(dial dialFunc) dialFunc {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return &countedConn{Conn: conn}, nil
	}
}

type tracedTransport struct{ base http.RoundTripper }

func (t tracedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	call := &tracedCall{}
	response, err := t.base.RoundTrip(req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		GotConn: call.gotConn, WroteRequest: call.wroteRequest, GotFirstResponseByte: call.gotFirstResponseByte,
	})))
	if err != nil {
		return nil, call.failed(err)
	}
	response.Body = tracedBody{response.Body, call}
	return response, nil
}

func (t tracedTransport) CloseIdleConnections() {
	(&http.Client{Transport: t.base}).CloseIdleConnections()
}

type tracedBody struct {
	io.ReadCloser
	call *tracedCall
}

func (b tracedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF {
		err = b.call.failed(err)
	}
	return n, err
}

type tracedCall struct {
	mu         sync.Mutex
	socket     *countedConn
	before     int64
	connection CallConnection
	handedOver bool
}

func (c *tracedCall) gotConn(info httptrace.GotConnInfo) {
	socket, ok := info.Conn.(*countedConn)
	if !ok {
		return
	}
	before, _ := socket.sent()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.socket, c.before, c.handedOver = socket, before, false
	c.connection = CallConnection{Reused: info.Reused, CarriedRequest: c.before > 0}
	if local, ok := socket.LocalAddr().(*net.TCPAddr); ok {
		c.connection.LocalPort = local.Port
	}
	if info.WasIdle {
		c.connection.IdleMS = new(float64(info.IdleTime) / float64(time.Millisecond))
	}
}

func (c *tracedCall) wroteRequest(info httptrace.WroteRequestInfo) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.handedOver = info.Err == nil
}

func (c *tracedCall) gotFirstResponseByte() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.connection.FirstResponseByteAt = new(time.Now().UTC())
}

func (c *tracedCall) failed(err error) error {
	c.mu.Lock()
	socket := c.socket
	c.mu.Unlock()
	if socket == nil {
		return err
	}
	written, refused := socket.sent()
	c.mu.Lock()
	defer c.mu.Unlock()
	connection := c.connection
	connection.RequestWritten = c.handedOver && !refused && written > c.before
	return &callError{error: err, connection: connection}
}
