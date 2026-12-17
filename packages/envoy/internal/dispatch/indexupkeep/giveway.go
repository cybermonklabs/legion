package indexupkeep

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// GiveWays hears each maintenance backend the store's lock watch cancels so a release or one of the
// server's own builds or drops goes first (pgmigrate.GiveWay's Gave), logs the give-way and keeps it
// in the record as what held the backend's cycle. The server opens its store with Gave as the
// give-way's Gave, so the watch of the migrations that Open runs hears too, and then binds the
// store it opened: a give-way heard before Bind is logged at once and recorded at Bind. Its zero
// value is ready, and logs to the default logger.
type GiveWays struct {
	mu      sync.Mutex
	store   *store.Store
	pending []heardWay
	logger  *slog.Logger
}

// heardWay is one give-way and when it was heard.
type heardWay struct {
	way pgmigrate.GaveWay
	at  time.Time
}

func (g *GiveWays) log() *slog.Logger {
	if g.logger != nil {
		return g.logger
	}
	return slog.Default()
}

// Bind gives the GiveWays the store whose record it writes, and records each give-way it heard
// before.
func (g *GiveWays) Bind(s *store.Store) {
	g.mu.Lock()
	g.store = s
	pending := g.pending
	g.pending = nil
	g.mu.Unlock()
	for _, heard := range pending {
		g.record(s, heard)
	}
}

// Gave logs one give-way, on the watch's goroutine, and records it where the GiveWays is bound.
func (g *GiveWays) Gave(w pgmigrate.GaveWay) {
	heard := heardWay{way: w, at: time.Now()}
	g.mu.Lock()
	s := g.store
	if s == nil {
		g.pending = append(g.pending, heard)
	}
	g.mu.Unlock()
	if s == nil {
		logGaveWay(g.log(), w.PID, w.BackendStart, w.Application, statementOf(w.Application), "", w.Waiter, w.Lock)
		return
	}
	statement, table := g.record(s, heard)
	logGaveWay(g.log(), w.PID, w.BackendStart, w.Application, statement, table, w.Waiter, w.Lock)
}

// record writes a give-way as what held the cycle of the table whose start names its backend, pid
// and backend_start both, and answers the statement and the table, "" where no start names it, as
// for a CleanupVacuum call, which keeps no record.
func (g *GiveWays) record(s *store.Store, heard heardWay) (Statement, string) {
	ctx, cancel := context.WithTimeout(context.Background(), connectionTimeout)
	defer cancel()
	w := heard.way
	var table string
	var statement Statement
	err := s.Pool.QueryRow(ctx, `select table_name, 'rebuild' from public.index_upkeep where rebuild_backend = $1 and rebuild_backend_start = $2
		union all select table_name, 'cleanup' from public.index_upkeep_tables where cleanup_backend = $1 and cleanup_backend_start = $2
		limit 1`, w.PID, w.BackendStart).Scan(&table, &statement)
	if err == pgx.ErrNoRows {
		return statementOf(w.Application), ""
	}
	if err != nil {
		g.log().Error("dispatch: index upkeep give-way record", "pid", w.PID, "error", err)
		return statementOf(w.Application), ""
	}
	held, err := json.Marshal(map[string]any{"reason": "give_way", "statement": statement, "pid": w.PID,
		"backend_start": w.BackendStart.UTC().Format(time.RFC3339Nano), "to": w.Waiter, "lock": w.Lock,
		"at": heard.at.UTC().Format(time.RFC3339Nano)})
	if err == nil {
		_, err = s.Pool.Exec(ctx, `update public.index_upkeep_tables set held = $2 where table_name = $1`, table, held)
	}
	if err != nil {
		g.log().Error("dispatch: index upkeep give-way record", "pid", w.PID, "table", table, "error", fmt.Errorf("record what held %s: %w", table, err))
	}
	return statement, table
}

// statementOf is the statement a maintenance backend named application runs, where no start of the
// record names it: a cleanup backend that no cycle recorded is a CleanupVacuum call's.
func statementOf(application string) Statement {
	switch application {
	case store.MaintenanceReindexApplication:
		return StatementRebuild
	case store.MaintenanceCleanupApplication:
		return StatementCleanupVacuum
	}
	return Statement(strings.ReplaceAll(strings.TrimPrefix(application, store.MaintenanceApplicationPrefix), "-", "_"))
}

// logGaveWay writes the give-way line: the backend signalled, by its pid and backend_start, its
// name, its statement and table, what it gave way to and the waiter's lock.
func logGaveWay(logger *slog.Logger, pid uint32, backendStart time.Time, application string, statement Statement, table, to, lock string) {
	logger.Info(LineGaveWay, "pid", pid, "backend_start", backendStart.UTC().Format(time.RFC3339Nano), "application", application,
		"statement", statement, "table", table, "to", to, "lock", lock)
}
