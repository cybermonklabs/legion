package indexupkeep

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/dbgauge"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// operatorReindex starts REINDEX INDEX CONCURRENTLY of public.<index> on a session of the test's
// own, as an operator or another program would, and answers its backend's pid once it waits for a
// lock, and the channel its error comes on.
func (h *harness) operatorReindex(index string) (uint32, <-chan error) {
	h.t.Helper()
	conn := h.connect()
	var pid uint32
	if err := conn.QueryRow(h.ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		h.t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := conn.Exec(h.ctx, `reindex index concurrently `+pgx.Identifier{"public", index}.Sanitize())
		done <- err
	}()
	testwait.Until(h.t, "the operator's reindex waiting for a lock", func() (struct{}, bool) {
		var waits bool
		err := h.db.Pool.QueryRow(h.ctx, `select exists (select from pg_locks where pid = $1 and not granted)`, pid).Scan(&waits)
		return struct{}{}, err == nil && waits
	})
	return pid, done
}

// droppedLeftovers is every leftover the log says a pass dropped from public.<table>, done, by name.
func (h *harness) droppedLeftovers(table string) []string {
	var names []string
	for _, line := range h.linesWhere(LineLeftoverDropped, "table", "public."+table) {
		if h.field(line, "outcome") == "done" {
			names = append(names, h.field(line, "leftover"))
		}
	}
	return names
}

// TestAnUnfinishedRebuildsLeftoverIsDroppedAndNoOtherIndex (cf-rebuild f): a rebuild whose sender
// stopped and whose backend was then terminated mid-build leaves an invalid _ccnew: a new upkeep's
// pass logs it unfinished, not a failure, drops the _ccnew and rebuilds the graph again, while an
// invalid index of another name on the table, as another program's failed build leaves, stays.
// While another program's REINDEX INDEX CONCURRENTLY of the graph waits with its _ccnew present,
// passes drop nothing and the program's rebuild completes. An operator's REINDEX INDEX CONCURRENTLY
// of the graph, cancelled mid-build, leaves a _ccnew that the next pass drops.
func TestAnUnfinishedRebuildsLeftoverIsDroppedAndNoOtherIndex(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	config := Config{Tables: named(t, "public.unf")}
	h.upkeep = h.buildWith(config)
	h.graphTable("unf", true, "a")
	if _, err := h.db.Pool.Exec(h.ctx, `create unique index concurrently unf_other on unf (kind)`); err == nil {
		t.Fatal("the unique build over duplicate kinds succeeded; it was to fail and leave an invalid index")
	}

	release := h.writer("unf")
	stopping, stop := context.WithCancel(h.ctx)
	h.upkeep.Pass(stopping)
	pid := h.waiting(store.MaintenanceReindexApplication)
	stop()
	h.signal(pid, true)
	h.keyFree()
	h.idle(h.upkeep)
	release()
	if left := h.invalidLeftovers("unf"); !slices.Equal(left, []string{"unf_a_ccnew"}) {
		t.Fatalf("control: the terminated rebuild left the invalid leftovers %q, want unf_a_ccnew", left)
	}
	successor := h.buildWith(config)
	h.passOf(successor)
	h.idle(successor)
	unfinished := h.linesWhere(LineRebuild, "index", "public.unf_a")
	if len(unfinished) < 1 || h.field(unfinished[0], "outcome") != string(OutcomeUnfinished) || h.field(unfinished[0], "level") != "INFO" {
		t.Fatalf("the successor logged %q first, want an INFO line, unfinished", unfinished)
	}
	if got := h.droppedLeftovers("unf"); !slices.Equal(got, []string{"public.unf_a_ccnew"}) {
		t.Errorf("the successor dropped %q, want public.unf_a_ccnew", got)
	}
	if left := h.invalidLeftovers("unf"); len(left) != 0 {
		t.Errorf("after the successor's pass the invalid leftovers %q remain, want none", left)
	}
	if h.oid("unf_other") == 0 {
		t.Error("the pass dropped unf_other, another program's invalid index")
	}
	if got := h.started(StatementRebuild); len(got) != 2 {
		t.Errorf("the starts are %q, want the graph rebuilt again", got)
	}
	h.cycleOf(successor, "unf")

	release = h.writer("unf")
	_, program := h.operatorReindex("unf_a")
	for range 2 {
		h.passOf(successor)
		h.idle(successor)
	}
	if left := h.invalidLeftovers("unf"); !slices.Equal(left, []string{"unf_a_ccnew"}) {
		t.Errorf("while another program's rebuild ran the passes left %q, want its unf_a_ccnew", left)
	}
	release()
	if err := testwait.Receive(t, "the other program's rebuild", program); err != nil {
		t.Errorf("the other program's rebuild ended with %v, want it done", err)
	}

	release = h.writer("unf")
	operator, cancelled := h.operatorReindex("unf_a")
	h.signal(operator, false)
	var pgErr *pgconn.PgError
	if err := testwait.Receive(t, "the operator's cancelled rebuild", cancelled); !errors.As(err, &pgErr) || pgErr.Code != "57014" {
		t.Fatalf("the operator's rebuild ended with %v, want SQLSTATE 57014", err)
	}
	release()
	h.exec(`update index_upkeep_state set paused = true`)
	h.passOf(successor)
	if left := h.invalidLeftovers("unf"); len(left) != 0 {
		t.Errorf("after the operator's cancelled rebuild the next pass left %q, want none", left)
	}
	if got := h.droppedLeftovers("unf"); len(got) != 2 {
		t.Errorf("the passes dropped %q, want two leftovers of public.unf_a", got)
	}
}

// TestTheLeftoverCheckDropsWhatEveryUnfinishedEndLeaves (cf-rebuild g, h, i, j, o): after a rebuild
// ended by a give-way, the near-limit cancel, pg_cancel_backend, pg_terminate_backend, its lock wait
// and a 53100 refusal, from more build memory than the server's /dev/shm holds (refusedBuildMemory),
// each of which leaves an invalid _ccnew, the next pass, paused so it starts nothing, leaves no
// invalid _ccnew or _ccold on the table and logs the drop of each.
func TestTheLeftoverCheckDropsWhatEveryUnfinishedEndLeaves(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		config Config
		shm    bool
		snap   bool
		end    func(h *harness, pid uint32)
	}{
		{name: "a give-way", end: func(h *harness, _ uint32) {
			ways := &GiveWays{}
			giving := h.givingStore(ways.Gave)
			ways.Bind(giving)
			dropped := h.dropGivingWay(giving, "lo_extra")
			h.idle(h.upkeep)
			h.t.Cleanup(func() {
				if err := testwait.Receive(h.t, "the drop's end", dropped); err != nil {
					h.t.Errorf("the drop beside the rebuild ended with %v, want it done", err)
				}
			})
		}},
		{name: "the near-limit cancel", end: func(h *harness, _ uint32) {
			h.passOf(h.buildWith(Config{Tables: named(h.t, "public.lo"), NearLimit: 1}))
		}},
		{name: "pg_cancel_backend", end: func(h *harness, pid uint32) { h.signal(pid, false) }},
		{name: "pg_terminate_backend", end: func(h *harness, pid uint32) { h.signal(pid, true) }},
		{name: "its lock wait", config: Config{RebuildWait: time.Second}, snap: true},
		{name: "a 53100 refusal", config: Config{BuildWorkers: 2}, shm: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, Config{})
			config := row.config
			if row.shm {
				config.BuildMemory = h.refusedBuildMemory()
			}
			config.Tables = named(t, "public.lo")
			h.upkeep = h.buildWith(config)
			h.graphTable("lo", true, "all")
			h.exec(`create index lo_extra on lo (kind)`)
			if row.shm {
				h.exec(`alter table lo set (parallel_workers = 2)`)
			}
			release := func() {}
			switch {
			case row.snap:
				old, err := h.connect().BeginTx(h.ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := old.Exec(h.ctx, `select 1`); err != nil {
					t.Fatal(err)
				}
				// A second call, after the test's end has rolled back, has nothing to end.
				release = func() { _ = old.Rollback(context.Background()) }
			case row.end != nil:
				release = h.writer("lo")
			}
			h.pass()
			if row.end != nil {
				row.end(h, h.waiting(store.MaintenanceReindexApplication))
			}
			h.idle(h.upkeep)
			release()
			left := h.invalidLeftovers("lo")
			if len(left) == 0 {
				t.Fatalf("control: the rebuild ended by %s left no invalid _ccnew; the log:\n%s", row.name, h.logs.String())
			}
			h.exec(`update index_upkeep_state set paused = true`)
			h.passOf(h.buildWith(config))
			if after := h.invalidLeftovers("lo"); len(after) != 0 {
				t.Errorf("after the next pass the invalid leftovers %q remain, want none", after)
			}
			want := make([]string, len(left))
			for i, name := range left {
				want[i] = "public." + name
			}
			if got := h.droppedLeftovers("lo"); !slices.Equal(got, want) {
				t.Errorf("the pass logged the drops %q, want %q", got, want)
			}
		})
	}
}

// TestATableRemovedAfterACancelledRebuildLeavesNoLeftover: an operator's REINDEX INDEX
// CONCURRENTLY of a named table's graph, cancelled with pg_cancel_backend, leaves its _ccnew; the
// table then leaves the setting, and no process has stamped it for NamedSettle. At the first pass
// after the removal, run while another named table's slowed rebuild holds UPKP, its option is
// already reset and its rows are still there; after the passes that follow that rebuild's end no
// invalid _ccnew remains on it and its rows are gone. The control deletes the rows at the removal,
// as a build that forgot the table at once would, and the _ccnew stays.
func TestATableRemovedAfterACancelledRebuildLeavesNoLeftover(t *testing.T) {
	t.Parallel()
	for _, forget := range []bool{false, true} {
		name := "rows kept until the leftover is dropped"
		if forget {
			name = "control: rows deleted at the removal"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, Config{})
			first := h.buildWith(Config{Tables: named(t, "public.kept", "public.removed")})
			h.graphTable("kept", true, "a")
			h.graphTable("removed", true, "a")
			releaseKept := h.writer("kept")
			h.passOf(first)
			h.waiting(store.MaintenanceReindexApplication)
			releaseRemoved := h.writer("removed")
			operator, cancelled := h.operatorReindex("removed_a")
			h.signal(operator, false)
			// The cancel is the operator's; the leftover it leaves is what the test is about.
			_ = testwait.Receive(t, "the operator's cancelled rebuild", cancelled)
			releaseRemoved()
			if left := h.invalidLeftovers("removed"); !slices.Equal(left, []string{"removed_a_ccnew"}) {
				t.Fatalf("control: the cancelled rebuild left %q, want removed_a_ccnew", left)
			}
			after := h.buildWith(Config{Tables: named(t, "public.kept")})
			h.unname("removed")
			h.passOf(after)
			if option := h.option("removed"); option != "" {
				t.Errorf("at the first pass after the removal the option reads %q, want it reset", option)
			}
			if tables, indexes := h.recorded("removed"); tables != 1 || indexes != 1 {
				t.Fatalf("at the first pass after the removal the record holds %d and %d row(s), want 1 and 1", tables, indexes)
			}
			if forget {
				h.exec(`delete from index_upkeep_tables where table_name = 'public.removed'`)
				h.exec(`delete from index_upkeep where table_name = 'public.removed'`)
			}
			releaseKept()
			h.idle(first)
			for range 2 {
				h.passOf(after)
				h.idle(after)
			}
			left := h.invalidLeftovers("removed")
			if forget {
				if !slices.Equal(left, []string{"removed_a_ccnew"}) {
					t.Errorf("control: with the rows deleted at the removal the passes left %q, want removed_a_ccnew kept", left)
				}
				return
			}
			if len(left) != 0 {
				t.Errorf("after the passes the invalid leftovers %q remain, want none", left)
			}
			if tables, indexes := h.recorded("removed"); tables != 0 || indexes != 0 {
				t.Errorf("after the passes the record holds %d and %d row(s), want none", tables, indexes)
			}
		})
	}
}

// readerUpkeep is an Upkeep with config over h's database that signs in as a login of the test's
// own: no superuser, no member of pg_read_all_stats or of the login h signs in as, so PostgreSQL
// shows it the table of no index build h's login runs (pg_stat_progress_create_index's relid is
// null). It may read and write the upkeep's record and read and maintain each of tables. It logs to
// h's log.
func (h *harness) readerUpkeep(config Config, tables ...string) *Upkeep {
	h.t.Helper()
	parsed, err := url.Parse(h.db.Pool.Config().ConnString())
	if err != nil || !strings.HasPrefix(parsed.Scheme, "postgres") {
		h.t.Fatalf("the test database's connection string is no URL: %v", err)
	}
	// A role is the whole server's, so its name carries the test's own database's.
	role := strings.TrimPrefix(parsed.Path, "/") + "_reader"
	if _, err := h.db.Pool.Exec(h.ctx, `create role `+pgx.Identifier{role}.Sanitize()+` login password 'reader'`); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "42501" {
			testdb.SkipOutsideCI(h.t, "the test server's login may not create the login the test reads as: %v", err)
		}
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() {
		ident := pgx.Identifier{role}.Sanitize()
		if _, err := h.db.Pool.Exec(context.Background(), `drop owned by `+ident+`; drop role `+ident); err != nil {
			h.t.Errorf("drop the test's login %s: %v", role, err)
		}
	})
	ident := pgx.Identifier{role}.Sanitize()
	h.exec(`grant usage on schema public to ` + ident)
	h.exec(`grant select, insert, update, delete on index_upkeep, index_upkeep_tables, index_upkeep_wants, index_upkeep_state to ` + ident)
	for _, table := range tables {
		h.exec(`grant select, maintain on ` + pgx.Identifier{table}.Sanitize() + ` to ` + ident)
	}
	parsed.User = url.UserPassword(role, "reader")
	reader, err := store.Open(h.ctx, parsed.String())
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() {
		testwait.Returns(h.t, "every connection of the reader's pool to come back, so the pool closes", reader.Pool.Close)
	})
	upkeep, err := New(Options{Store: reader, Gauge: dbgauge.Fixed{Path: h.gauge}, GaugeConfig: "fixed:" + h.gauge, Config: config,
		Logger: slog.New(slog.NewTextHandler(h.logs, nil))})
	if err != nil {
		h.t.Fatal(err)
	}
	return upkeep
}

// TestABuildOnATableTheLoginCannotSeeRefusesARebuildAndKeepsEveryLeftover (cf-rebuild d, f): an
// upkeep whose login PostgreSQL shows no table of another login's index build (relid null) counts
// that build as one on an unknown table. A named table, due at once, holds the leftover of an
// operator's cancelled REINDEX INDEX CONCURRENTLY, and another login builds an index of another
// table. The upkeep's pass drops no leftover of any table, logs no drop, and refuses the table's
// rebuild on the other-builds guard, which it logs with that build counted.
func TestABuildOnATableTheLoginCannotSeeRefusesARebuildAndKeepsEveryLeftover(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	config := Config{Tables: named(t, "public.hidden")}
	h.upkeep = h.buildWith(config)
	h.graphTable("hidden", true, "a")
	h.exec(`update index_upkeep_state set paused = true`)
	h.pass()
	h.exec(`update index_upkeep_state set paused = false`)
	release := h.writer("hidden")
	operator, cancelled := h.operatorReindex("hidden_a")
	h.signal(operator, false)
	var pgErr *pgconn.PgError
	if err := testwait.Receive(t, "the operator's cancelled rebuild", cancelled); !errors.As(err, &pgErr) || pgErr.Code != "57014" {
		t.Fatalf("the operator's rebuild ended with %v, want SQLSTATE 57014", err)
	}
	release()
	if left := h.invalidLeftovers("hidden"); !slices.Equal(left, []string{"hidden_a_ccnew"}) {
		t.Fatalf("control: the cancelled rebuild left the invalid leftovers %q, want hidden_a_ccnew", left)
	}
	defer h.otherBuild("hidden_elsewhere")()
	// The paused pass above logged the pause's refusal; the reader's pass logs what follows it.
	before := len(h.linesWhere(LineRefused, "table", "public.hidden"))
	h.passOf(h.readerUpkeep(config, "hidden"))
	refused := h.linesWhere(LineRefused, "table", "public.hidden")[before:]
	if len(refused) != 1 || h.field(refused[0], "guard") != string(GuardOtherBuilds) || h.field(refused[0], "other_builds") != "1" {
		t.Errorf("the reader's pass logged the refusals %q of public.hidden and the pass errors %q, want one on the other-builds guard counting one build",
			refused, h.lines(LinePass))
	}
	if dropped := h.linesWhere(LineLeftoverDropped, "table", "public.hidden"); len(dropped) != 0 {
		t.Errorf("the pass logged the drops %q while a build of an unknown table ran, want none", dropped)
	}
	if left := h.invalidLeftovers("hidden"); !slices.Equal(left, []string{"hidden_a_ccnew"}) {
		t.Errorf("after the pass the invalid leftovers are %q, want hidden_a_ccnew kept", left)
	}
}
