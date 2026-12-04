package dispatchstack

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"syscall"

	"github.com/sjawhar/envoy/listenfd"
)

// The sockets a stack's Dispatch serves on. Each server inherits a listening socket on descriptor
// 3 (DISPATCH_LISTEN_FD) rather than binding a port itself, so a port the kernel chose is held
// from that choice until the server serves on it and no other process can take it between: the
// launcher opens the socket (holdLoopbackSocket), or takes it from a scripts/e2e/lib/held-port.py
// keeper a caller runs, which holds one port for the whole of the caller's run
// (receiveListeningSocket, --listen-from). With --no-peers the server's Envoy and GitHub are an
// address the launcher holds bound and never listening (holdRefusedLoopback), so every call to
// them is refused at once.

// receiveListeningSocket takes the listening TCP socket the `held-port.py keep` process serving
// the unix socket unixSocketPath hands each connection, as `held-port.py exec --from` takes it: it
// connects, reads the one byte the keeper sends with one descriptor beside it (SCM_RIGHTS), and
// refuses anything but one descriptor of a listening IPv4 or IPv6 stream socket. It returns that
// socket as a file of its own, close-on-exec (Go reads the message with MSG_CMSG_CLOEXEC), for
// the server's ExtraFiles, and the port it listens on.
func receiveListeningSocket(unixSocketPath string) (*os.File, int, error) {
	refusal := func(format string, args ...any) error {
		return fmt.Errorf("receive the held socket from the keeper at %s: "+format, append([]any{unixSocketPath}, args...)...)
	}
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: unixSocketPath, Net: "unix"})
	if err != nil {
		return nil, 0, refusal("%w", err)
	}
	defer conn.Close()
	data := make([]byte, 1)
	control := make([]byte, syscall.CmsgSpace(4))
	_, controlLength, flags, _, err := conn.ReadMsgUnix(data, control)
	if err != nil {
		return nil, 0, refusal("%w", err)
	}
	messages, err := syscall.ParseSocketControlMessage(control[:controlLength])
	if err != nil {
		return nil, 0, refusal("read its message: %w", err)
	}
	var fds []int
	for _, message := range messages {
		rights, err := syscall.ParseUnixRights(&message)
		if err != nil {
			continue
		}
		fds = append(fds, rights...)
	}
	if len(fds) != 1 || flags&syscall.MSG_CTRUNC != 0 {
		for _, fd := range fds {
			_ = syscall.Close(fd)
		}
		return nil, 0, refusal("it sent %d descriptors, not one socket", len(fds))
	}
	socket, err := listenfd.Inspect("the keeper's descriptor", strconv.Itoa(fds[0]))
	if err != nil {
		_ = syscall.Close(fds[0])
		return nil, 0, refusal("%w", err)
	}
	return os.NewFile(uintptr(fds[0]), "held socket from "+unixSocketPath), socket.Addr().Port, nil
}

// holdLoopbackSocket opens a socket listening on 127.0.0.1:port, a port the kernel chooses for
// port 0, and returns a descriptor of its own for it, for a server's ExtraFiles, and the port it
// listens on. The listener it was opened through is closed; the socket listens on through the
// file until the server, which inherits a copy, serves on it. A port another process holds fails
// with an error syscall.EADDRINUSE matches.
func holdLoopbackSocket(port int) (*os.File, int, error) {
	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return nil, 0, err
	}
	file, err := listener.(*net.TCPListener).File()
	_ = listener.Close()
	if err != nil {
		return nil, 0, fmt.Errorf("take the listening socket's descriptor: %w", err)
	}
	return file, listener.Addr().(*net.TCPAddr).Port, nil
}

// holdRefusedLoopback holds a TCP socket bound to 127.0.0.1 on a port the kernel chooses and never
// listening, as internal/testport's Refused does for a test: every dial to it is refused
// (ECONNREFUSED), as a dial to a server that is down is, and no other process can bind the port
// meanwhile, since the socket sets neither SO_REUSEADDR nor SO_REUSEPORT. It returns the port and
// the release, which closes the socket.
func holdRefusedLoopback() (int, func(), error) {
	// Under ForkLock, so no child started between the two calls inherits the descriptor.
	syscall.ForkLock.RLock()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err == nil {
		syscall.CloseOnExec(fd)
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return 0, nil, fmt.Errorf("make the socket that holds a refusing port: %w", err)
	}
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		_ = syscall.Close(fd)
		return 0, nil, fmt.Errorf("bind a loopback port to refuse dials at: %w", err)
	}
	name, err := syscall.Getsockname(fd)
	if err != nil {
		_ = syscall.Close(fd)
		return 0, nil, fmt.Errorf("read the refusing port: %w", err)
	}
	address, ok := name.(*syscall.SockaddrInet4)
	if !ok {
		_ = syscall.Close(fd)
		return 0, nil, errors.New("the refusing socket is bound to no IPv4 address")
	}
	return address.Port, func() { _ = syscall.Close(fd) }, nil
}
