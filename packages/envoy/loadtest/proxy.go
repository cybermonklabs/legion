package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"sync/atomic"
	"time"
)

func runProxy(args []string) error {
	fs := newCommandFlagSet("proxy", "[flags]", "Adds round-trip latency to TCP connections to Postgres, the listener or NATS.\nWith -socks5, every requested NATS server uses the same shaping route, including discovered servers.\nWith -stats, serves connection counts at /stats and Postgres wire counts outside SOCKS5 mode.")
	listen := fs.String("listen", "127.0.0.1:15433", "listen address")
	target := fs.String("target", "127.0.0.1:15432", "target address")
	rtt := fs.Duration("rtt", time.Millisecond, "added round trip")
	stats := fs.String("stats", "", "loopback address that serves the wire counts at /stats (empty: no wire parsing)")
	socks := fs.Bool("socks5", false, "serve SOCKS5 CONNECT rather than one fixed -target; use a loopback listen address")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *rtt < 0 {
		return fmt.Errorf("-rtt must be nonnegative")
	}
	if *socks {
		return runSOCKS5Shaper(*listen, *stats, *rtt)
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
		lg.Printf("stats on http://%s/stats", *stats)
	}
	lg.Printf("listening %s -> %s rtt=%s", *listen, *target, *rtt)
	delay := *rtt / 2
	for {
		client, err := ln.Accept()
		if err != nil {
			return err
		}
		server, err := net.Dial("tcp", *target)
		if err != nil {
			lg.Printf("dial %s: %v", *target, err)
			_ = client.Close()
			continue
		}
		var toServer, fromServer *wireTap
		if counters != nil {
			wc := newWireConn(counters)
			toServer, fromServer = newWireTap(wc, wc.frontend), newWireTap(wc, wc.backend)
		}
		go relay(server, client, delay, nil, toServer)
		go relay(client, server, delay, fromServer, nil)
	}
}

func runSOCKS5Shaper(listen, stats string, rtt time.Duration) error {
	host, _, err := net.SplitHostPort(listen)
	if err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() {
		return fmt.Errorf("-socks5 needs a loopback -listen address")
	}
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	defer func() { _ = ln.Close() }()
	var connections atomic.Int64
	var active atomic.Int64
	if stats != "" {
		statsLn, err := net.Listen("tcp", stats)
		if err != nil {
			return err
		}
		defer func() { _ = statsLn.Close() }()
		mux := http.NewServeMux()
		mux.HandleFunc("GET /stats", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"connections": connections.Load(), "active_connections": active.Load(), "listen": listen, "added_rtt_ms": float64(rtt) / float64(time.Millisecond)})
		})
		go func() { _ = http.Serve(statsLn, mux) }()
	}
	for {
		client, err := ln.Accept()
		if err != nil {
			return err
		}
		go func() {
			server, err := acceptSOCKS5(client)
			if err != nil {
				_ = client.Close()
				return
			}
			connections.Add(1)
			active.Add(1)
			defer active.Add(-1)
			go relay(server, client, rtt/2, nil, nil)
			relay(client, server, rtt/2, nil, nil)
		}()
	}
}

func relay(dst, src net.Conn, delay time.Duration, read, written *wireTap) {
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
		if _, err := dst.Write(c.data); err != nil {
			break
		}
		written.send(c.data, time.Now())
	}
	_ = dst.Close()
	_ = src.Close()
}
