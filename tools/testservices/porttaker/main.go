// Command porttaker is the itest_service of //tools/testservices/porttaker:port_hold_test that
// tries to take the port svcinit assigned a PostgreSQL server, after svcinit assigned it and before
// the server starts: the server's service depends on this one, so svcinit starts the server only
// once this one's health check passes.
//
// It binds 127.0.0.1:<port> with a socket that does not set SO_REUSEADDR. If the port is free, the
// bind succeeds and porttaker listens there for as long as it runs, so the server cannot bind its
// port, as when another test's socket was handed it. If svcinit holds the port, the bind fails with
// EADDRINUSE. Then porttaker writes one line to the verdict file, which its health check waits for,
// and waits to be stopped:
//
//	taken: porttaker listens on the port
//	refused: the port is bound
//
// Usage: porttaker <port> <verdict file>
package main

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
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

	// A socket of syscall's, not net.Listen's: net.Listen sets SO_REUSEADDR, which on Linux would
	// let it bind beside svcinit's hold, as the server does.
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, syscall.IPPROTO_TCP)
	if err != nil {
		fmt.Fprintf(os.Stderr, "porttaker: socket: %v\n", err)
		os.Exit(1)
	}
	syscall.CloseOnExec(fd)
	line := "taken: porttaker listens on the port"
	err = syscall.Bind(fd, &syscall.SockaddrInet4{Port: port, Addr: [4]byte{127, 0, 0, 1}})
	switch {
	case err == nil:
		if err := syscall.Listen(fd, 1); err != nil {
			fmt.Fprintf(os.Stderr, "porttaker: listen on port %d: %v\n", port, err)
			os.Exit(1)
		}
	case errors.Is(err, syscall.EADDRINUSE):
		line = "refused: the port is bound"
		syscall.Close(fd)
	default:
		fmt.Fprintf(os.Stderr, "porttaker: bind port %d: %v\n", port, err)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "porttaker: port %d %s\n", port, line)

	// The health check reads the file once it exists, so it appears whole.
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
		fmt.Fprintf(os.Stderr, "porttaker: write %s: %v\n", verdict, err)
		os.Exit(1)
	}

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	<-stop
}
