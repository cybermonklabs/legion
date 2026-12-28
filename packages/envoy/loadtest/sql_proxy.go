package main

import (
	"context"
	"fmt"
	"log"
	"net"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

const sqlProxyDialTimeout = 30 * time.Second

// proxyReading is what the server behind the Auth Proxy says of itself: when its postmaster started, and
// whether it holds the session that the direct address serves.
type proxyReading struct {
	Started time.Time
	Holds   bool
}

// proveProxyInstance refuses an Auth Proxy, listening at address, whose server is not the one that dsn's
// own address reaches. The postmaster's start time tells a clone from its source, which its system
// identifier, copied with the disk, does not; the direct session, seen from the proxy's side, needs no
// privilege that Cloud SQL may keep from a login.
func proveProxyInstance(ctx context.Context, dsn, address string, logger *log.Logger) error {
	ctx, cancel := context.WithTimeout(ctx, sqlProxyDialTimeout)
	defer cancel()
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return fmt.Errorf("the DSN of the direct address does not parse: %w", err)
	}
	direct := net.JoinHostPort(cfg.Host, strconv.Itoa(int(cfg.Port)))
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return fmt.Errorf("connect to the direct address %s: %w", direct, err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	var started, session time.Time
	var pid int32
	if err := conn.QueryRow(ctx, `select pg_postmaster_start_time(), pid, backend_start from pg_stat_activity where pid = pg_backend_pid()`).Scan(&started, &pid, &session); err != nil {
		return fmt.Errorf("read the start of the server at the direct address %s: %w", direct, err)
	}

	through, err := proxyConfig(dsn, address)
	if err != nil {
		return err
	}
	proxied, err := pgx.ConnectConfig(ctx, through)
	if err != nil {
		return fmt.Errorf("connect through the Auth Proxy at %s: %w", address, err)
	}
	defer proxied.Close(context.WithoutCancel(ctx))
	var reading proxyReading
	if err := proxied.QueryRow(ctx, `select pg_postmaster_start_time(), exists (select 1 from pg_stat_activity where pid = $1 and backend_start = $2)`,
		pid, session).Scan(&reading.Started, &reading.Holds); err != nil {
		return fmt.Errorf("read the start of the server behind the Auth Proxy at %s: %w", address, err)
	}
	if err := proxyDifference(direct, started, address, reading); err != nil {
		return err
	}
	logger.Printf("the Auth Proxy at %s reaches the server of the direct address %s, started %s", address, direct, proxyTime(started))
	return nil
}

// proxyConfig is dsn's login at the Auth Proxy, which takes plain connections and encrypts them itself.
func proxyConfig(dsn, address string) (*pgx.ConnConfig, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, fmt.Errorf("-proxy-address %q is not HOST:PORT: %w", address, err)
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 {
		return nil, fmt.Errorf("-proxy-address %q names no port", address)
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("the DSN of the direct address does not parse: %w", err)
	}
	cfg.Host, cfg.Port, cfg.TLSConfig, cfg.Fallbacks = host, uint16(n), nil, nil
	return cfg, nil
}

func proxyDifference(direct string, started time.Time, address string, proxy proxyReading) error {
	switch {
	case !proxy.Started.Equal(started):
		return fmt.Errorf("the direct address %s is a server started %s and the Auth Proxy at %s reaches one started %s: they are not one instance, so no load goes through it",
			direct, proxyTime(started), address, proxyTime(proxy.Started))
	case !proxy.Holds:
		return fmt.Errorf("the direct address %s and the Auth Proxy at %s both reach a server started %s, but the proxy's does not hold the session that the direct address serves: they are not one instance, so no load goes through it",
			direct, address, proxyTime(started))
	}
	return nil
}

func proxyTime(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }
