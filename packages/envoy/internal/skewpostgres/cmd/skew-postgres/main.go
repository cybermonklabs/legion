// Command skew-postgres starts, verifies and removes the PostgreSQL container of the daemon and
// Dispatch skew proof; scripts/e2e/docs/skew-postgres.md describes it.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/cybermonklabs/legion/packages/envoy/internal/skewpostgres"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := skewpostgres.Run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}
