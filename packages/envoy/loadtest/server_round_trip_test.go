package main

import (
	"bytes"
	"encoding/json"
	"net"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func behindLink(t *testing.T, dsn string, connectDelay, messageDelay time.Duration, lastConnection int) string {
	t.Helper()
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	network, address := pgconn.NetworkAddress(cfg.Host, cfg.Port)
	go func() {
		for taken := 1; ; taken++ {
			client, err := ln.Accept()
			if err != nil {
				return
			}
			if taken == lastConnection {
				_ = ln.Close()
			}
			time.Sleep(connectDelay)
			server, err := net.Dial(network, address)
			if err != nil {
				_ = client.Close()
				continue
			}
			go relay(server, client, messageDelay, nil, nil, heldConn{})
			go relay(client, server, messageDelay, nil, nil, heldConn{})
		}
	}()
	u := url.URL{Scheme: "postgres", User: url.UserPassword(cfg.User, cfg.Password), Host: ln.Addr().String(), Path: "/" + cfg.Database, RawQuery: "sslmode=disable"}
	return u.String()
}

func TestServerRoundTripTimesCallsOnAnOpenConnection(t *testing.T) {
	t.Parallel()
	dsn := serverNetworkTestDSN(t, behindLink(t, storetest.Open(t).Pool.Config().ConnString(), 300*time.Millisecond, 4*time.Millisecond, 0))
	var out bytes.Buffer
	if err := serverRoundTripCommand([]string{"-dsn-file", dsn, "-route", "proxy", "-times", "20"}, &out); err != nil {
		t.Fatal(err)
	}
	var got struct {
		At       time.Time `json:"at"`
		Route    string    `json:"route"`
		Times    int       `json:"times"`
		MedianMS float64   `json:"median_ms"`
		P95MS    float64   `json:"p95_ms"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Route != "proxy" || got.Times != 20 || got.At.IsZero() || got.P95MS < got.MedianMS {
		t.Errorf("server-round-trip printed %s, want 20 calls over the proxy with their median and p95", &out)
	}
	if got.MedianMS < 8 || got.MedianMS >= 300 {
		t.Errorf("the median over a link of 4 ms each way that takes 300 ms to open is %g ms, want the way there and back without the opening", got.MedianMS)
	}
}

func TestServerRoundTripSaysWhyItReadNothing(t *testing.T) {
	t.Parallel()
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := closed.Addr().String()
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	file := serverNetworkTestDSN(t, "postgres://postgres:secret@"+address+"/postgres?sslmode=disable")
	for want, args := range map[string][]string{
		"connect to the instance": {"-dsn-file", file, "-route", "direct"},
		"-dsn-file is required":   {"-route", "direct"},
		"-route must be":          {"-dsn-file", file, "-route", "sideways"},
		"-times must be":          {"-dsn-file", file, "-route", "direct", "-times", "0"},
	} {
		var out bytes.Buffer
		if err := serverRoundTripCommand(args, &out); err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "secret") || out.Len() > 0 {
			t.Errorf("%v gave the error %v and printed %q, want %q and nothing printed", args, err, &out, want)
		}
	}
}
