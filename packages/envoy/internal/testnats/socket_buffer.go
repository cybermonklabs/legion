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

const smallBuffer = 8 << 10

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
