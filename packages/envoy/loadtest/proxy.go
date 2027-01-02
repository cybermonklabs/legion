package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"time"
)

func runProxy(args []string) error {
	fs := newCommandFlagSet("proxy", "[flags]", "Adds round-trip latency to TCP connections to Postgres or the listener.\nWith -stats, serves Postgres wire counts as JSON at /stats.")
	listen := fs.String("listen", "127.0.0.1:15433", "listen address")
	target := fs.String("target", "127.0.0.1:15432", "target address")
	rtt := fs.Duration("rtt", time.Millisecond, "added round trip")
	stats := fs.String("stats", "", "loopback address that serves the wire counts at /stats (empty: no wire parsing)")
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
	lg.Printf("listening %s -> %s rtt=%s", ln.Addr(), *target, *rtt)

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
