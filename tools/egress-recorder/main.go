package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

const usage = "usage: egress-recorder --dispatch URL --record FILE --port-file FILE --client-pid-file FILE --ca-dir DIR [--listen ADDRESS]"

type options struct {
	dispatch, record, portFile, pidFile, caDir, listen string
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stderr))
}

func run(ctx context.Context, args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("egress-recorder", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { _, _ = fmt.Fprintln(stderr, usage) }
	var opts options
	flags.StringVar(&opts.dispatch, "dispatch", "", "the Dispatch base URL a request in origin form is passed to")
	flags.StringVar(&opts.record, "record", "", "the file each request appends one JSON line to")
	flags.StringVar(&opts.portFile, "port-file", "", "the file the port is written to once the recorder serves")
	flags.StringVar(&opts.pidFile, "client-pid-file", "", "the file naming the process whose requests are the daemon's")
	flags.StringVar(&opts.caDir, "ca-dir", "", "the directory ca.pem and trust.pem are written to")
	flags.StringVar(&opts.listen, "listen", "127.0.0.1:0", "the address the recorder listens on")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if opts.dispatch == "" || opts.record == "" || opts.portFile == "" || opts.pidFile == "" || opts.caDir == "" || flags.NArg() != 0 {
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
	if err := serve(ctx, opts, stderr); err != nil {
		_, _ = fmt.Fprintf(stderr, "egress-recorder: %v\n", err)
		return 1
	}
	return 0
}

func serve(ctx context.Context, opts options, stderr io.Writer) error {
	dispatch, err := url.Parse(opts.dispatch)
	if err != nil || (dispatch.Scheme != "http" && dispatch.Scheme != "https") || dispatch.Host == "" {
		return fmt.Errorf("--dispatch %q is no http or https base URL", opts.dispatch)
	}
	authority, err := newAuthority(time.Now())
	if err != nil {
		return err
	}
	if err := authority.write(opts.caDir, os.Getenv); err != nil {
		return err
	}
	lines, err := openLog(opts.record)
	if err != nil {
		return err
	}
	defer func() { _ = lines.close() }()
	failed := make(chan error, 1)
	rec := newRecorder(dispatch, lines, authority, clients{proc: "/proc", pidFile: opts.pidFile, wait: 10 * time.Second})
	rec.failed = func(err error) {
		select {
		case failed <- err:
		default:
		}
	}
	listener, err := net.Listen("tcp", opts.listen)
	if err != nil {
		return err
	}
	server := rec.server()
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	if err := writeAtomically(opts.portFile, strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)+"\n"); err != nil {
		_ = server.Close()
		return err
	}
	_, _ = fmt.Fprintf(stderr, "egress-recorder: serving on %s, recording to %s\n", listener.Addr(), opts.record)
	select {
	case <-ctx.Done():
		_ = server.Close()
		return nil
	case err := <-failed:
		_ = server.Close()
		return fmt.Errorf("the record could not be written, so the recorder stops: %w", err)
	case err := <-served:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

func writeAtomically(path, content string) error {
	temporary, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	if _, err := temporary.WriteString(content); err != nil {
		_ = temporary.Close()
		_ = os.Remove(temporary.Name())
		return err
	}
	if err := temporary.Close(); err != nil {
		_ = os.Remove(temporary.Name())
		return err
	}
	return os.Rename(temporary.Name(), path)
}
