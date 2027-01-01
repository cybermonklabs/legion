package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"time"
)

func runProxy(args []string) error {
	fs := newCommandFlagSet("proxy", "[flags]", "Adds round-trip latency to TCP connections to Postgres or the listener.\nWith -stats, serves Postgres wire counts as JSON at /stats.\nWith -control, POST /freeze?what=all&for=<length> has it pass nothing on and close nothing until POST /thaw?what=all\nor the length's end; what=cancels holds only the requests to cancel a statement.")
	listen := fs.String("listen", "127.0.0.1:15433", "listen address")
	target := fs.String("target", "127.0.0.1:15432", "target address")
	rtt := fs.Duration("rtt", time.Millisecond, "added round trip")
	stats := fs.String("stats", "", "loopback address that serves the wire counts at /stats (empty: no wire parsing)")
	control := fs.String("control", "", "address that freezes and thaws the proxy (empty: none)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	lg := newLogger("proxy")
	var counters *wireCounters
	if *stats != "" {
		statsLn, err := net.Listen("tcp", *stats)
		if err != nil {
			return err
		}
		counters = &wireCounters{}
		mux := http.NewServeMux()
		mux.HandleFunc("GET /stats", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(counters.snapshot())
		})
		go func() { lg.Printf("stats: %v", http.Serve(statsLn, mux)) }()
		lg.Printf("stats on http://%s/stats", statsLn.Addr())

	}
	var hold *proxyHold
	if *control != "" {
		controlLn, err := net.Listen("tcp", *control)
		if err != nil {
			return err
		}
		hold = &proxyHold{}
		go func() { lg.Printf("control: %v", http.Serve(controlLn, hold.handler())) }()
		lg.Printf("control on http://%s", controlLn.Addr())
	}
	lg.Printf("listening %s -> %s rtt=%s", ln.Addr(), *target, *rtt)
	return serveProxy(ln, *target, *rtt/2, counters, hold, lg)
}

func serveProxy(ln net.Listener, target string, delay time.Duration, counters *wireCounters, hold *proxyHold, lg *log.Logger) error {
	for {
		client, err := ln.Accept()
		if err != nil {
			return err
		}
		if hold != nil {
			go joinProxied(client, target, delay, counters, hold, lg)
			continue
		}
		joinProxied(client, target, delay, counters, nil, lg)
	}
}

func joinProxied(client net.Conn, target string, delay time.Duration, counters *wireCounters, hold *proxyHold, lg *log.Logger) {
	var toServer, fromServer *wireTap
	if counters != nil {
		wc := newWireConn(counters)
		toServer, fromServer = newWireTap(wc, wc.frontend), newWireTap(wc, wc.backend)
	}
	var held heldConn
	if hold != nil {
		first := bufio.NewReader(client)
		head, _ := first.Peek(8)
		hold.waitToDial(head)
		held = heldConn{hold, startupPool(first)}
		held.waitToPass()
		client = peekedConn{client, first}
	}
	server, err := net.Dial("tcp", target)
	if err != nil {
		lg.Printf("dial %s: %v", target, err)
		_ = client.Close()
		return
	}
	go relay(server, client, delay, nil, toServer, held)
	go relay(client, server, delay, fromServer, nil, held)
}

type peekedConn struct {
	net.Conn
	first *bufio.Reader
}

func (c peekedConn) Read(b []byte) (int, error) { return c.first.Read(b) }

func relay(dst, src net.Conn, delay time.Duration, read, written *wireTap, hold heldConn) {
	type chunk struct {
		data []byte
		due  time.Time
	}
	queue := make(chan chunk, 4096)
	go func() {
		defer close(queue)
		defer read.close()
		buf := make([]byte, 64<<10)
		for {
			n, err := src.Read(buf)
			if n > 0 {
				now := time.Now()
				data := bytes.Clone(buf[:n])
				queue <- chunk{data: data, due: now.Add(delay)}
				read.send(data, now)
			}
			if err != nil {
				return
			}
		}
	}()
	defer written.close()
	for c := range queue {
		if d := time.Until(c.due); d > 0 {
			time.Sleep(d)
		}
		hold.waitToPass()
		if _, err := dst.Write(c.data); err != nil {
			break
		}
		written.send(c.data, time.Now())
	}
	hold.waitToPass()
	_ = dst.Close()
	_ = src.Close()
}
