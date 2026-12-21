//go:build unix

package testnats

import (
	"errors"
	"fmt"
	"net"
	"reflect"
	"sync"
	"syscall"
	"unsafe"

	natsgo "github.com/nats-io/nats.go"
)

// smallBuffer is the size setSmallBuffer asks for. Linux doubles it, to 16 KiB, so the proxy's
// receive buffer and the client's send buffer hold at most 32 KiB together, half of one 64 KiB
// publish. It is not the kernel's smallest: with a 2,304-byte receive buffer, Linux at times sends
// no window update once the proxy reads again, and the client's bytes then move only at its
// zero-window probes.
const smallBuffer = 8 << 10

// setSmallBuffer asks for smallBuffer bytes of conn's socket buffer option (SO_RCVBUF or
// SO_SNDBUF), and the size being set, the kernel sizes it no more itself.
func setSmallBuffer(conn syscall.Conn, option int) error {
	raw, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	var set error
	if err := raw.Control(func(fd uintptr) {
		set = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, option, smallBuffer)
	}); err != nil {
		return err
	}
	return set
}

// setSmallSendBuffer asks for a send buffer of smallBuffer bytes on the socket under conn
// (setSmallBuffer). It reads nats.go's connection (the Conn's conn field, nats.go
// v1.56.1-0.20261214110948-3817e088bf1f nats.go:675) under lock, conn's connection lock, and the
// socket under it through the wrappers a dialer put around it (socketOf).
func setSmallSendBuffer(lock *sync.RWMutex, conn *natsgo.Conn) error {
	lock.RLock()
	field := reflect.ValueOf(conn).Elem().FieldByName("conn")
	if !field.IsValid() || field.Type() != reflect.TypeFor[net.Conn]() {
		lock.RUnlock()
		return errors.New("nats.go's Conn holds no conn net.Conn, the connection its dialer made (nats.go v1.56.1-0.20261214110948-3817e088bf1f nats.go:675)")
	}
	held, _ := reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().Interface().(net.Conn)
	lock.RUnlock()
	socket, err := socketOf(held)
	if err != nil {
		return err
	}
	return setSmallBuffer(socket, syscall.SO_SNDBUF)
}

// socketOf returns the socket under c, through at most four wrappers: c itself when it is one
// (syscall.Conn), else the socket under the connection a wrapper holds (wrappedConn).
func socketOf(c net.Conn) (syscall.Conn, error) {
	start := c
	for wrappers := 0; ; wrappers++ {
		if socket, ok := c.(syscall.Conn); ok {
			return socket, nil
		}
		if wrappers == 4 {
			return nil, fmt.Errorf("no socket under the client's connection %T within four wrappers", start)
		}
		next, err := wrappedConn(c)
		if err != nil {
			return nil, fmt.Errorf("no socket under the client's connection %T: %w", start, err)
		}
		c = next
	}
}

// wrappedConn is the connection the wrapper c holds: its field socket when it has a net.Conn of
// that name, which the bus's severable connection keeps its TCP socket in beside the net.Conn it
// embeds, and else the net.Conn it embeds, as testnats' deadlineConn does. A wrapper of any other
// shape is its error, naming its type, so no other field of a wrapper is taken for the socket.
func wrappedConn(c net.Conn) (net.Conn, error) {
	value := reflect.ValueOf(c)
	if value.Kind() != reflect.Pointer || value.IsNil() || value.Elem().Kind() != reflect.Struct {
		return nil, fmt.Errorf("%T is neither a socket nor a pointer to a wrapper struct", c)
	}
	wrapper := value.Elem()
	netConn := reflect.TypeFor[net.Conn]()
	field, ok := wrapper.Type().FieldByName("socket")
	if !ok || len(field.Index) != 1 || field.Type != netConn {
		field, ok = wrapper.Type().FieldByName("Conn")
		if !ok || len(field.Index) != 1 || !field.Anonymous || field.Type != netConn {
			return nil, fmt.Errorf("%T holds neither a socket net.Conn field nor an embedded net.Conn", c)
		}
	}
	held := wrapper.Field(field.Index[0])
	next, _ := reflect.NewAt(held.Type(), unsafe.Pointer(held.UnsafeAddr())).Elem().Interface().(net.Conn)
	if next == nil {
		return nil, fmt.Errorf("%T's %s field holds no connection", c, field.Name)
	}
	return next, nil
}
