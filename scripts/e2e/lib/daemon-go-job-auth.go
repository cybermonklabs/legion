//go:build ignore

// The daemon Go Job builds this probe explicitly. psql's connection diagnostics
// do not expose the server's SQLSTATE separately from its message.
package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func main() {
	if err := check(); err != nil {
		fmt.Fprintln(os.Stderr, "invalid PostgreSQL settings:", err)
		os.Exit(1)
	}
}

func check() error {
	dsn := os.Getenv("LEGION_PG_AUTH_DSN")
	if dsn == "" {
		return errors.New("missing PostgreSQL fixture URL")
	}
	cfg, err := pgconn.ParseConfig(dsn)
	if err != nil {
		return errors.New("cannot parse the PostgreSQL fixture URL")
	}
	endpoint := net.JoinHostPort(cfg.Host, strconv.Itoa(int(cfg.Port)))
	cfg.Password = "wrong-preflight-password"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := pgconn.ConnectConfig(ctx, cfg)
	if err == nil {
		_ = conn.Close(ctx)
		return fmt.Errorf("%s accepted a wrong password", endpoint)
	}
	var refusal *pgconn.PgError
	if !errors.As(err, &refusal) {
		return fmt.Errorf("%s did not report password authentication failure (no SQLSTATE)", endpoint)
	}
	if refusal.Code != "28P01" {
		return fmt.Errorf("%s did not report password authentication failure (SQLSTATE %s)", endpoint, refusal.Code)
	}
	fmt.Printf("PostgreSQL at %s: wrong password refused (SQLSTATE 28P01)\n", endpoint)
	return nil
}
