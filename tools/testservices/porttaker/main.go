// Command porttaker is the itest_service of //tools/testservices/porttaker:port_hold_test that
// tries to take the port svcinit assigned a PostgreSQL server, from after svcinit assigned it until
// the server listens on it. The server's service depends on this one, so svcinit starts the server
// only once this one's health check passes, which is after porttaker's first try.
//
// Each try binds 127.0.0.1:<port> with a socket that does not set SO_REUSEADDR. If the port is
// free, the bind succeeds and porttaker listens there for as long as it runs, so the server cannot
// bind its port, as when another test's socket was handed it. If something holds the port, the
// bind fails with EADDRINUSE. porttaker tries once before the server starts, then every 5 ms while
// the server starts (pg_server.sh runs initdb before it binds), until the server answers on the
// port; so a hold that ends before the server's bind lets one of the tries take the port.
//
// It writes one line to the verdict file, which its health check waits for, after each step:
//
//	probing: the port was bound at the first bind
//	taken: porttaker listens on the port, after <n> refused binds
//	refused: the port was bound at each of <n> binds, until the server listened on it
//
// then waits to be stopped.
//
// Usage: porttaker <port> <verdict file>
package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: porttaker <port> <verdict file>")
		os.Exit(2)
	}
	port, err := strconv.Atoi(os.Args[1])
	if err != nil || port <= 0 || port > 65535 {
		fmt.Fprintf(os.Stderr, "porttaker: %q is no port\n", os.Args[1])
		os.Exit(2)
	}
	verdict := os.Args[2]
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))

	refused := 0
	for {
		if take(port) {
			record(verdict, port, fmt.Sprintf("taken: porttaker listens on the port, after %d refused binds", refused))
			break
		}
		refused++
		if refused == 1 {
			record(verdict, port, "probing: the port was bound at the first bind")
		}
		// The server listens: from now on nothing but the server can hold the port.
		if conn, err := net.DialTimeout("tcp4", address, time.Second); err == nil {
			conn.Close()
			record(verdict, port, fmt.Sprintf("refused: the port was bound at each of %d binds, until the server listened on it", refused))
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	<-stop
}

// take binds 127.0.0.1:port with a socket that does not set SO_REUSEADDR (net.Listen sets it,
// which on Linux would let it bind beside svcinit's hold, as the server does), and listens there,
// keeping the socket open until porttaker exits. It reports false when the bind fails with
// EADDRINUSE, and exits on any other error.
func take(port int) bool {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, syscall.IPPROTO_TCP)
	if err != nil {
		fatal("socket: %v", err)
	}
	syscall.CloseOnExec(fd)
	err = syscall.Bind(fd, &syscall.SockaddrInet4{Port: port, Addr: [4]byte{127, 0, 0, 1}})
	if errors.Is(err, syscall.EADDRINUSE) {
		syscall.Close(fd)
		return false
	}
	if err != nil {
		fatal("bind port %d: %v", port, err)
	}
	if err := syscall.Listen(fd, 1); err != nil {
		fatal("listen on port %d: %v", port, err)
	}
	return true
}

// record replaces the verdict file with line, whole: the health check reads the file once it exists.
func record(verdict string, port int, line string) {
	fmt.Fprintf(os.Stderr, "porttaker: port %d %s\n", port, line)
	tmp, err := os.CreateTemp(filepath.Dir(verdict), ".porttaker-*")
	if err == nil {
		_, err = fmt.Fprintln(tmp, line)
		if closeErr := tmp.Close(); err == nil {
			err = closeErr
		}
		if err == nil {
			err = os.Rename(tmp.Name(), verdict)
		}
	}
	if err != nil {
		fatal("write %s: %v", verdict, err)
	}
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "porttaker: "+format+"\n", args...)
	os.Exit(1)
}
