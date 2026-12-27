package indexupkeep

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/dbgauge"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// passingGauge is a fixed gauge's file that every guard of a rebuild admits: 90 GiB free of 100 and
// 1.6 of 16 cores busy, a minute ago.
const passingGauge = `{"quota_bytes":107374182400,"used_bytes":10737418240,"current_cores":16,
	"samples":[{"age":"1m","utilization":0.1,"reserved_cores":16}]}`

// harness is one test's database, its fixed gauge's file, the log the Upkeep writes, and the
// Upkeep New built over them.
type harness struct {
	t      *testing.T
	ctx    context.Context
	db     *store.Store
	gauge  string
	logs   *logtest.Buffer
	upkeep *Upkeep
}

// newHarness builds an Upkeep with config over a database of its own and a fixed gauge whose file
// reads passingGauge.
func newHarness(t *testing.T, config Config) *harness {
	t.Helper()
	h := &harness{t: t, ctx: testwait.Context(t), db: storetest.Open(t), gauge: filepath.Join(t.TempDir(), "gauge.json"), logs: &logtest.Buffer{}}
	h.writeGauge(passingGauge)
	h.upkeep = h.build(dbgauge.Fixed{Path: h.gauge}, config)
	return h
}

// build is New over h's database and log with gauge and config.
func (h *harness) build(gauge dbgauge.Gauge, config Config) *Upkeep {
	h.t.Helper()
	upkeep, err := New(Options{Store: h.db, Gauge: gauge, GaugeConfig: "fixed:" + h.gauge, Config: config, Logger: slog.New(slog.NewTextHandler(h.logs, nil))})
	if err != nil {
		h.t.Fatalf("New = %v", err)
	}
	return upkeep
}

func (h *harness) writeGauge(body string) {
	h.t.Helper()
	if err := os.WriteFile(h.gauge, []byte(body), 0o600); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) exec(sql string, args ...any) {
	h.t.Helper()
	if _, err := h.db.Pool.Exec(h.ctx, sql, args...); err != nil {
		h.t.Fatalf("%s: %v", sql, err)
	}
}

// table creates public.<name> with a primary key, rows, and dead rows a vacuum has work on.
func (h *harness) table(name string) {
	h.t.Helper()
	ident := pgx.Identifier{name}.Sanitize()
	h.exec(`create table ` + ident + ` (id int primary key, body text) with (autovacuum_enabled = false)`)
	h.exec(`insert into ` + ident + ` select g, md5(g::text) from generate_series(1, 500) g`)
	h.exec(`delete from ` + ident + ` where id % 5 = 0`)
}

// connect opens a connection of the test's own to h's database, closed when the test ends.
func (h *harness) connect() *pgx.Conn {
	h.t.Helper()
	conn, err := pgx.ConnectConfig(h.ctx, h.db.Pool.Config().ConnConfig)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// slow takes SHARE UPDATE EXCLUSIVE on public.<name> in a transaction of its own, which a VACUUM of
// the table waits behind, and answers the release, which ends that transaction.
func (h *harness) slow(name string) (release func()) {
	h.t.Helper()
	holder := h.connect()
	tx, err := holder.Begin(h.ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := tx.Exec(h.ctx, `lock table `+pgx.Identifier{name}.Sanitize()+` in share update exclusive mode`); err != nil {
		h.t.Fatal(err)
	}
	// A release called twice, as a deferred one after an explicit one, has nothing left to end.
	return func() { _ = tx.Rollback(context.Background()) }
}

// logged counts the lines h's Upkeep wrote with message.
func (h *harness) logged(message string) int {
	return strings.Count(h.logs.Lines(`msg="`+message+`"`), "\n")
}

// line is the last line h's Upkeep wrote with message, "" where it wrote none.
func (h *harness) line(message string) string {
	lines := strings.Split(strings.TrimSuffix(h.logs.Lines(`msg="`+message+`"`), "\n"), "\n")
	return lines[len(lines)-1]
}

// field is key's value on line, failing the test where line has no such field.
func (h *harness) field(line, key string) string {
	h.t.Helper()
	value, ok := horizontest.Field(line, key)
	if !ok {
		h.t.Fatalf("the line has no %s:\n%s\nthe log:\n%s", key, line, h.logs.String())
	}
	return value
}

// keyHolders counts the backends that hold the maintenance key in h's database. An advisory key
// is a database's own, so the tests beside this one, each on a database of its own, hold theirs
// apart from it.
func (h *harness) keyHolders() int {
	h.t.Helper()
	var n int
	if err := h.db.Pool.QueryRow(h.ctx, `select count(*) from pg_locks where locktype = 'advisory' and classid = $1
		and objid = 0 and objsubid = 2 and granted
		and database = (select oid from pg_database where datname = current_database())`, uint32(KeyNamespace)).Scan(&n); err != nil {
		h.t.Fatal(err)
	}
	return n
}

// vacuumCount reads public.<name>'s vacuum_count.
func (h *harness) vacuumCount(name string) int64 {
	h.t.Helper()
	var n int64
	if err := h.db.Pool.QueryRow(h.ctx, `select vacuum_count from pg_stat_user_tables where relid = $1::regclass`, "public."+name).Scan(&n); err != nil {
		h.t.Fatal(err)
	}
	return n
}
