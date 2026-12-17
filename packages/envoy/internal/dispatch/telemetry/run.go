package telemetry

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
)

// RetryInterval is the pause between two runs of the migrations that did not apply them all: a
// ClickHouse that is down or refuses a statement costs Dispatch nothing but its event store, so
// the boot goes on serving and tries again at this pace rather than hold the boot or ask
// ClickHouse every few seconds.
const RetryInterval = 5 * time.Minute

// Config is ClickHouse as Dispatch's server reaches it for the schema (DISPATCH_CLICKHOUSE_*). A
// Config with no URL is a deployment without ClickHouse.
type Config struct {
	// URL is the base URL of ClickHouse's HTTP interface.
	URL string
	// Schema is the login the migrations run as.
	Schema Login
	// NATSCollection is the named collection in ClickHouse's server configuration that holds the
	// NATS servers and the credential (nats_username, nats_password) the NATS tables read the bus
	// with.
	NATSCollection string
}

// Enabled reports whether the deployment configures ClickHouse.
func (c Config) Enabled() bool { return c.URL != "" }

// The log lines of a run: the store at the embedded set's newest version, and a run that did not
// get there, which says Dispatch serves on. DISPATCH_CLICKHOUSE_URL's description quotes
// FailedLine, which cmd/dispatch's settings test holds it to.
const (
	currentLine = "dispatch: the ClickHouse event store is at its newest migration"
	FailedLine  = "dispatch: the ClickHouse migrations did not all apply; Dispatch serves without the event store and tries again"
)

// Run applies the migrations through lock until a run applies every one (Migrate), pausing retry
// on clk between two runs that fail, and returns then or when ctx ends. Dispatch's boot starts it
// in the background once its Postgres migrations have run, so a ClickHouse that is down, slow or
// refusing never stops the boot: each failed run is one ERROR line, and everything else serves.
func Run(ctx context.Context, cfg Config, lock Lock, clk clock.Clock, retry time.Duration) {
	client := NewClient(cfg.URL, cfg.Schema)
	for {
		applied, err := Migrate(ctx, client, lock, cfg.NATSCollection)
		if err == nil {
			slog.Info(currentLine, "applied", applied)
			return
		}
		if ctx.Err() != nil {
			return
		}
		slog.Error(FailedLine, "applied", applied, "retry", retry.String(), "error", err)
		if clk.Sleep(ctx, retry) != nil {
			return
		}
	}
}
