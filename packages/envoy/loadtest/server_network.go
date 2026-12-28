package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
)

const networkLimitFile = "network-limit.json"

// serverNetworkSQL sends rows of 100 kB that the server makes itself: it reads no table, so neither the
// disk nor the cache holds the bytes back.
const serverNetworkSQL = `select repeat('x', 100000) from generate_series(1, 100000)`

// networkLimit is what one pod took of an otherwise idle instance's bytes. The pod's own machine can be
// the lower of the two limits, so the instance may send more than this and never less.
type networkLimit struct {
	At        time.Time `json:"at"`
	Seconds   float64   `json:"seconds"`
	Conns     int       `json:"conns"`
	BytesPerS float64   `json:"bytes_per_s"`
}

func runServerNetwork(args []string) error { return serverNetworkCommand(args, os.Stdout) }

func serverNetworkCommand(args []string, out io.Writer) error {
	fs := newCommandFlagSet("server-network", "-dsn-file <file> [-conns <n>] [-warmup <d>] [-duration <d>]",
		"Takes rows that the server makes itself on every connection at once, over no table, and prints the bytes\n"+
			"that arrived each second over -duration as JSON ("+networkLimitFile+"). On an otherwise idle instance that is\n"+
			"the most it sends to this machine: its own network limit, or this machine's where that is lower.")
	dsnFile := fs.String("dsn-file", "", "file holding the run instance's login as a Postgres DSN (required)")
	conns := fs.Int("conns", 32, "how many connections take rows at once")
	warmup := fs.Duration("warmup", 10*time.Second, "how long the connections take rows before the bytes are counted")
	duration := fs.Duration("duration", time.Minute, "how long the bytes are counted")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *dsnFile == "":
		return errors.New("-dsn-file is required: the file that holds the instance's login")
	case *conns < 1:
		return fmt.Errorf("-conns must be 1 or more, not %d", *conns)
	case *warmup < 0:
		return fmt.Errorf("-warmup must not be below 0, not %s", *warmup)
	case *duration <= 0:
		return fmt.Errorf("-duration must be above 0, not %s", *duration)
	}
	dsn, err := readNeighbourDSN(*dsnFile)
	if err != nil {
		return err
	}
	limit, err := measureServerNetwork(context.Background(), dsn, *conns, *warmup, *duration)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(limit)
}

type countedConn struct {
	net.Conn
	read *atomic.Int64
}

func (c countedConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.read.Add(int64(n))
	return n, err
}

func countedConfig(dsn string, read *atomic.Int64) (*pgx.ConnConfig, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("read the instance's login: %w", err)
	}
	dial := cfg.DialFunc
	cfg.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return countedConn{Conn: c, read: read}, nil
	}
	return cfg, nil
}

func measureServerNetwork(ctx context.Context, dsn string, conns int, warmup, duration time.Duration) (networkLimit, error) {
	var read atomic.Int64
	cfg, err := countedConfig(dsn, &read)
	if err != nil {
		return networkLimit{}, err
	}
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer stop(nil)
	for range conns {
		c, err := pgx.ConnectConfig(ctx, cfg)
		if err != nil {
			return networkLimit{}, fmt.Errorf("connect to the instance: %w", err)
		}
		wg.Go(func() {
			defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
			for ctx.Err() == nil {
				if err := takeServerRows(ctx, c, serverNetworkSQL); err != nil {
					stop(fmt.Errorf("take the instance's rows: %w", err))
				}
			}
		})
	}
	if err := sleepNetwork(ctx, warmup); err != nil {
		return networkLimit{}, err
	}
	at, before := time.Now(), read.Load()
	if err := sleepNetwork(ctx, duration); err != nil {
		return networkLimit{}, err
	}
	took := time.Since(at).Seconds()
	return networkLimit{At: at.UTC(), Seconds: took, Conns: conns, BytesPerS: float64(read.Load()-before) / took}, nil
}

func takeServerRows(ctx context.Context, c *pgx.Conn, sql string) error {
	results := c.PgConn().Exec(ctx, sql)
	for results.NextResult() {
		for rows := results.ResultReader(); rows.NextRow(); {
		}
	}
	return results.Close()
}

func sleepNetwork(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-t.C:
		return nil
	}
}
