// Command mirrororigin serves the copier harness's file-backed registry fixture.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/sjawhar/legion/tools/citoolsproof"
)

func main() {
	if err := mirrorRun(); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}

func mirrorRun() error {
	if len(os.Args) != 3 {
		return errors.New("usage: mirrororigin <state-directory> <port-file>")
	}
	for _, name := range []string{"ORIGIN_PULL_TOKEN", "ORIGIN_PUSH_TOKEN", "ORIGIN_BASIC"} {
		if _, ok := os.LookupEnv(name); !ok {
			return fmt.Errorf("missing %s", name)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer listener.Close()
	portfile := os.Args[2]
	ready, err := os.CreateTemp(filepath.Dir(portfile), ".mirror-origin-port-*")
	if err != nil {
		return err
	}
	defer os.Remove(ready.Name())
	_, writeErr := fmt.Fprint(ready, listener.Addr().(*net.TCPAddr).Port)
	closeErr := ready.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	if err := os.Rename(ready.Name(), portfile); err != nil {
		return err
	}
	server := &http.Server{
		Handler:           citoolsproof.NewMirrorOrigin(os.Args[1], os.Getenv("ORIGIN_PULL_TOKEN"), os.Getenv("ORIGIN_PUSH_TOKEN"), os.Getenv("ORIGIN_BASIC")),
		ReadHeaderTimeout: 10 * time.Second,
	}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	select {
	case err := <-served:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			return err
		}
		if err := <-served; !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}
