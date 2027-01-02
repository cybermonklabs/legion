package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/sjawhar/envoy/loadtest/exactwait"
)

const relayChunk = 64 << 10

type delayed struct {
	due  time.Time
	data []byte
}

func relay(ctx context.Context, args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("relay", flag.ContinueOnError)
	listen := flags.String("listen", "", "the address to listen on")
	to := flags.String("to", "", "the server's address")
	trip := flags.Duration("trip", 0, "the time to add to each round trip")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *listen == "" || *to == "" || *trip <= 0 {
		return errors.New("relay needs -listen, -to and a -trip above 0")
	}
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	fmt.Fprintln(stdout, "ready")
	return serveRelay(ctx, listener, *to, *trip)
}

func serveRelay(ctx context.Context, listener net.Listener, to string, trip time.Duration) error {
	defer context.AfterFunc(ctx, func() { _ = listener.Close() })()
	clock := exactwait.NewClock(ctx)
	for {
		client, err := listener.Accept()
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return err
		}
		go relayConnection(ctx, clock, client, to, trip)
	}
}

func relayConnection(ctx context.Context, clock *exactwait.Clock, client net.Conn, to string, trip time.Duration) {
	defer client.Close()
	server, err := (&net.Dialer{}).DialContext(ctx, "tcp", to)
	if err != nil {
		return
	}
	defer server.Close()
	defer context.AfterFunc(ctx, func() { _, _ = client.Close(), server.Close() })()
	var ways sync.WaitGroup
	ways.Go(func() { delayInto(clock, server, client, trip) })
	ways.Go(func() {
		_, _ = io.Copy(client, server)
		_ = client.Close()
	})
	ways.Wait()
}

func delayInto(clock *exactwait.Clock, to, from net.Conn, trip time.Duration) {
	chunks := make(chan delayed, 1024)
	go func() {
		defer close(chunks)
		for {
			data := make([]byte, relayChunk)
			n, err := from.Read(data)
			if n > 0 {
				chunks <- delayed{due: time.Now().Add(trip), data: data[:n]}
			}
			if err != nil {
				return
			}
		}
	}()
	broken := false
	for chunk := range chunks {
		if broken {
			continue
		}
		clock.Until(chunk.due)
		if _, err := to.Write(chunk.data); err != nil {
			broken = true
			_ = from.Close()
		}
	}
	_ = to.Close()
}
