// Command origin serves a staged tool payload tree until SIGTERM or SIGINT.
//
// Invocation:
//
//	ci-tools-origin -payload /path/to/payload -control /path/to/control -log /path/to/origin.jsonl [-listen 127.0.0.1:0]
//
// The payload directory is written by citoolsproof.BuildPayloadTree. After binding
// its listener, the command writes exactly one JSON record to stdout:
//
//	{"pid":123,"github":"http://127.0.0.1:4567/github","ghcr":"http://127.0.0.1:4567/ghcr","npm":"http://127.0.0.1:4567/npm","url":"http://127.0.0.1:4567/url"}
//
// The workflow reads this record from its owned stdout pipe and retains the exact
// PID. Requests append citoolsproof.OriginRecord JSON lines to -log. Diagnostics
// go to stderr; no readiness file, test execution or verdict is produced.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/sjawhar/legion/tools/citoolsproof"
)

func main() {
	if err := originMain(); err != nil {
		fmt.Fprintln(os.Stderr, "origin:", err)
		os.Exit(1)
	}
}

func originMain() error {
	payload := flag.String("payload", "", "staged payload directory")
	control := flag.String("control", "", "per-request corruption control file")
	logPath := flag.String("log", "", "request JSON-lines log")
	listen := flag.String("listen", "127.0.0.1:0", "HTTP listen address")
	flag.Parse()
	if *payload == "" || *control == "" || *logPath == "" || flag.NArg() != 0 {
		return errors.New("-payload, -control and -log are required; positional arguments are not accepted")
	}
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	defer listener.Close()
	tree, err := citoolsproof.OpenPayloadTree(*payload)
	if err != nil {
		return err
	}
	log, err := os.OpenFile(*logPath, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer log.Close()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	server := &http.Server{Handler: citoolsproof.NewOrigin(tree, *control, log), ReadHeaderTimeout: 10 * time.Second}
	if err := json.NewEncoder(os.Stdout).Encode(citoolsproof.NewOriginReady(os.Getpid(), listener.Addr().String())); err != nil {
		return err
	}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	select {
	case err := <-served:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			server.Close()
			return err
		}
		if err := <-served; !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}
