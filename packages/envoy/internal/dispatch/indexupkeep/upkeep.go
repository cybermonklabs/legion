// Package indexupkeep is the server's sole owner of maintenance on the tables its setting names: on
// each it rebuilds the HNSW indexes with REINDEX INDEX CONCURRENTLY and then runs one vacuum with
// index cleanup, and it rebuilds a table's HNSW indexes first where another part of the server wants
// them (store.WantIndexUpkeep), each statement under one advisory key, its guards and its record.
package indexupkeep

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgconn/ctxwatch"

	"github.com/sjawhar/envoy/internal/dispatch/dbgauge"
	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep/namedtables"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Options are what New builds the one Upkeep of a process from.
type Options struct {
	Store       *store.Store
	Gauge       dbgauge.Gauge // nil: no gauge
	GaugeConfig string        // "cloudsql:<name>", "fixed:<path>" or ""
	Config      Config
	Logger      *slog.Logger // nil: slog.Default()
	// Now is the clock a rebuild's load guard judges its reading's newest sample against; nil is
	// time.Now. A test that replays a captured reading sets it to the capture's own time.
	Now func() time.Time
}

// Upkeep holds the process's one maintenance connection slot and its dial; only New builds one.
// Every method of an Upkeep New did not build answers ErrNotBuilt, naming New, rather than
// blocking or opening a connection.
type Upkeep struct {
	store       *store.Store
	gauge       dbgauge.Gauge
	gaugeConfig string
	config      Config
	logger      *slog.Logger
	now         func() time.Time
	// base is the shared pool's connection configuration, of which each dial takes a copy, so a
	// maintenance connection signs in as the pool does.
	base *pgx.ConnConfig
	// slot is the process's one maintenance connection, which store.IndexUpkeepConnections
	// counts: a statement takes it before it dials and gives it back once its connection is
	// closed, so the process never holds two.
	slot chan struct{}
	// retired is whether an index's schema-qualified name is retired, so no rebuild or cycle
	// counts it.
	retired func(qualifiedName string) bool
	// progressEvery is how often a cycle cleanup's goroutine samples pg_stat_progress_vacuum:
	// progressInterval, which a test shortens.
	progressEvery time.Duration
	// noGaugeLogged is whether this process logged that it has no gauge, which it logs once.
	noGaugeLogged atomic.Bool
	// beforeKeyCheck, set only by this package's tests, runs once a pass has read the record and the
	// catalog and made its writes, just before it checks the key, so a test can end a statement
	// between the two.
	beforeKeyCheck func()
}

// ErrNotBuilt is what every method of an Upkeep that New did not build answers.
var ErrNotBuilt = errors.New("indexupkeep: this Upkeep was not built by indexupkeep.New, which owns its one maintenance connection")

// connectionTimeout bounds a maintenance connection's dial, and the unlock and close that end it.
const connectionTimeout = 5 * time.Second

// cancelDeadline is how long after the end of a statement's context a maintenance connection waits
// for the server's answer to the cancel it sends before it closes the connection.
const cancelDeadline = 10 * time.Second

// New builds the process's one Upkeep. It refuses a nil Store, a build memory that ParseMemory or
// ValidateBuildMemory, at the configuration's build workers, refuses or that disagrees with
// BuildMemoryBytes, and a table match that namedtables.Parse would refuse. It gives the build
// memory, the CPU bar and the disk factor their defaults where they are zero, and each duration of
// the configuration its default where it is zero or less. The retired test is store.IndexRetired,
// or with Config.ExtraRetired under the test hook.
func New(o Options) (*Upkeep, error) {
	if o.Store == nil {
		return nil, errors.New("indexupkeep.New needs a Store")
	}
	config := o.Config
	if config.BuildMemory == "" && config.BuildMemoryBytes == 0 {
		config.BuildMemory = DefaultBuildMemory
	}
	if config.BuildMemory != "" {
		bytes, err := ParseMemory(config.BuildMemory)
		if err != nil {
			return nil, err
		}
		if config.BuildMemoryBytes != 0 && config.BuildMemoryBytes != bytes {
			return nil, fmt.Errorf("the build memory %q is %d bytes, not the %d its configuration also gives", config.BuildMemory, bytes, config.BuildMemoryBytes)
		}
		config.BuildMemoryBytes = bytes
	}
	if err := ValidateBuildMemory(config.BuildMemoryBytes, config.BuildWorkers); err != nil {
		return nil, err
	}
	if config.BuildMemory == "" {
		if config.BuildMemoryBytes%(1<<10) != 0 {
			return nil, fmt.Errorf("the build memory of %d bytes is no whole number of kB, as PostgreSQL takes it", config.BuildMemoryBytes)
		}
		config.BuildMemory = fmt.Sprintf("%dkB", config.BuildMemoryBytes>>10)
	}
	for _, match := range config.Tables {
		entry := match.Schema + "." + match.Name
		if match.Prefix {
			entry += "*"
		}
		if _, err := namedtables.Parse(entry); err != nil {
			return nil, err
		}
	}
	if config.CPUBar == 0 {
		config.CPUBar = DefaultCPUBar
	}
	if config.DiskFactor == 0 {
		config.DiskFactor = DefaultDiskFactor
	}
	for _, duration := range []struct {
		value *time.Duration
		unset time.Duration
	}{
		{&config.RestartWindow, DefaultRestartWindow}, {&config.CycleDeadline, DefaultCycleDeadline},
		{&config.FailingAge, DefaultFailingAge}, {&config.Interval, Interval}, {&config.RebuildWait, RebuildWait},
		{&config.OptionWait, OptionWait},
	} {
		if *duration.value <= 0 {
			*duration.value = duration.unset
		}
	}
	extra := slices.Clone(config.ExtraRetired)
	now := o.Now
	if now == nil {
		now = time.Now
	}
	return &Upkeep{
		store:       o.Store,
		gauge:       o.Gauge,
		gaugeConfig: o.GaugeConfig,
		config:      config,
		logger:      o.Logger,
		now:         now,
		base:        o.Store.Pool.Config().ConnConfig,
		slot:        make(chan struct{}, 1),
		retired: func(name string) bool {
			return store.IndexRetired(name) || slices.Contains(extra, name)
		},
		progressEvery: progressInterval,
	}, nil
}

// built answers ErrNotBuilt for an Upkeep New did not build, nil or zero.
func (u *Upkeep) built() error {
	if u == nil || u.slot == nil {
		return ErrNotBuilt
	}
	return nil
}

func (u *Upkeep) log() *slog.Logger {
	if u.logger != nil {
		return u.logger
	}
	return slog.Default()
}

// take takes the process's maintenance slot where it is free, and answers whether it did.
func (u *Upkeep) take() bool {
	select {
	case u.slot <- struct{}{}:
		return true
	default:
		return false
	}
}

// release gives the slot back.
func (u *Upkeep) release() { <-u.slot }

// dial opens a direct connection named application from a copy of the shared pool's connection
// configuration, which the caller holds the slot for. The end of a statement's context sends the
// server a cancel for that statement, so the statement ends with its call, rather than closing the
// connection under a statement that would run on until it next wrote to its client; the connection
// is closed only if the server has not answered the cancel within cancelDeadline.
func (u *Upkeep) dial(ctx context.Context, application string) (*pgx.Conn, error) {
	config := u.base.Copy()
	config.RuntimeParams["application_name"] = application
	config.OnNotice = nil
	config.BuildContextWatcherHandler = func(conn *pgconn.PgConn) ctxwatch.Handler {
		return &pgconn.CancelRequestContextWatcherHandler{Conn: conn, DeadlineDelay: cancelDeadline}
	}
	dial, cancel := context.WithTimeout(ctx, connectionTimeout)
	defer cancel()
	conn, err := pgx.ConnectConfig(dial, config)
	if err != nil {
		return nil, fmt.Errorf("dial the maintenance connection: %w", err)
	}
	return conn, nil
}

// takeKey tries UPKP, session-level, on conn, and answers whether it holds it.
func takeKey(ctx context.Context, conn *pgx.Conn) (bool, error) {
	var held bool
	if err := conn.QueryRow(ctx, `select pg_try_advisory_lock($1, 0)`, KeyNamespace).Scan(&held); err != nil {
		return false, fmt.Errorf("try the maintenance key: %w", err)
	}
	return held, nil
}

// hangUp ends a maintenance connection on a context of its own: where the connection is still open
// and holds the key, it gives the key back first, so no backend holds it once the caller returns;
// a connection the end of a statement's context or a lost backend closed holds nothing to give.
func (u *Upkeep) hangUp(conn *pgx.Conn, keyHeld bool) {
	ctx, cancel := context.WithTimeout(context.Background(), connectionTimeout)
	defer cancel()
	if keyHeld && !conn.IsClosed() {
		var unlocked bool
		if err := conn.QueryRow(ctx, `select pg_advisory_unlock($1, 0)`, KeyNamespace).Scan(&unlocked); err != nil || !unlocked {
			u.log().Error("dispatch: index upkeep key unlock", "unlocked", unlocked, "error", err)
		}
	}
	if err := conn.Close(ctx); err != nil {
		u.log().Error("dispatch: index upkeep connection close", "error", err)
	}
}

// splitTable splits a <schema>.<table> name as the catalog spells it at its first dot.
func splitTable(table string) (schema, name string, ok bool) {
	schema, name, ok = strings.Cut(table, ".")
	return schema, name, ok && schema != "" && name != ""
}
