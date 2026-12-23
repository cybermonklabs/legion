package indexupkeep

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/dbgauge"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestANamedTableIsCutOverOnlyAfterEachGraphIsRebuilt (cf-rebuild a): a named table whose option
// is not set keeps its index pass through its first passes, which record its two graphs; once
// one is due, the cycle rebuilds the smaller and then the larger, and the option stays unset after
// the first rebuild; only the pass after the last rebuild sets it off, logs the change, and starts
// the cleanup.
func TestANamedTableIsCutOverOnlyAfterEachGraphIsRebuilt(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	h.upkeep = h.buildWith(Config{Tables: named(t, "public.cut")})
	h.graphTable("cut", false, "a", "all")
	h.passAndSettle()
	if started := h.lines(LineStarted); len(started) != 0 || h.option("cut") != "" {
		t.Fatalf("the first pass over a table not yet due started %q and left the option %q, want nothing and unset", started, h.option("cut"))
	}
	if tables, indexes := h.recorded("cut"); tables != 1 || indexes != 2 {
		t.Fatalf("the first pass recorded %d table row(s) and %d index row(s), want 1 and 2", tables, indexes)
	}
	h.churn("cut")
	h.passAndSettle()
	if got := h.started(StatementRebuild); !slices.Equal(got, []string{"public.cut_a"}) {
		t.Fatalf("the pass after the churn started the rebuilds %q, want the smaller graph's, public.cut_a", got)
	}
	if option := h.option("cut"); option != "" {
		t.Fatalf("after the first of two rebuilds the option reads %q, want it unset", option)
	}
	h.passAndSettle()
	if got := h.started(StatementRebuild); !slices.Equal(got, []string{"public.cut_a", "public.cut_all"}) {
		t.Fatalf("the cycle started the rebuilds %q, want public.cut_a then public.cut_all", got)
	}
	if option := h.option("cut"); option != "" || len(h.started(StatementCleanup)) != 0 {
		t.Fatalf("after the last rebuild and before the next pass the option reads %q and %d cleanup(s) started, want unset and none",
			option, len(h.started(StatementCleanup)))
	}
	h.passAndSettle()
	if option := h.option("cut"); option != "off" {
		t.Fatalf("the pass after the last rebuild left the option %q, want off", option)
	}
	changed := h.linesWhere(LineOption, "table", "public.cut")
	if len(changed) != 1 || h.field(changed[0], "action") != "off" || h.field(changed[0], "outcome") != "done" {
		t.Errorf("the option lines are %q, want one with action off and outcome done", changed)
	}
	if got := h.started(StatementCleanup); !slices.Equal(got, []string{"public.cut"}) {
		t.Errorf("the pass that set the option off started the cleanups %q, want public.cut's", got)
	}
}

// TestAnUnnamedTableIsNeverTouched (cf-rebuild a): while a named table's cycle runs to its end, a
// table the setting does not name, with HNSW indexes and its option off, keeps its option and each
// index's OID, gets no row in the record, and no line names it.
func TestAnUnnamedTableIsNeverTouched(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	h.upkeep = h.buildWith(Config{Tables: named(t, "public.named_t")})
	h.graphTable("named_t", true, "a")
	h.graphTable("other_t", true, "a", "all")
	before := []uint32{h.oid("other_t_a"), h.oid("other_t_all")}
	h.cycleOf(h.upkeep, "named_t")
	if after := []uint32{h.oid("other_t_a"), h.oid("other_t_all")}; !slices.Equal(after, before) {
		t.Errorf("the unnamed table's indexes went from OIDs %v to %v, want them unchanged", before, after)
	}
	if option := h.option("other_t"); option != "off" {
		t.Errorf("the unnamed table's option reads %q, want its own off", option)
	}
	if tables, indexes := h.recorded("other_t"); tables != 0 || indexes != 0 {
		t.Errorf("the record holds %d table row(s) and %d index row(s) of the unnamed table, want none", tables, indexes)
	}
	if lines := h.logs.Lines("other_t"); lines != "" {
		t.Errorf("lines name the unnamed table:\n%s", lines)
	}
}

// TestTheOptionAlreadyOffMakesEveryGraphDueAtOnce (cf-rebuild a): a named table whose option is
// already off when the server first reads it has every graph due at once: the first pass starts
// the smaller graph's rebuild, the cycle rebuilds both and cleans up, each graph gets a new OID, and
// the option stays off throughout.
func TestTheOptionAlreadyOffMakesEveryGraphDueAtOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	h.upkeep = h.buildWith(Config{Tables: named(t, "public.off_t")})
	h.graphTable("off_t", true, "a", "all")
	before := []uint32{h.oid("off_t_a"), h.oid("off_t_all")}
	h.passAndSettle()
	if got := h.started(StatementRebuild); !slices.Equal(got, []string{"public.off_t_a"}) {
		t.Fatalf("the first pass started the rebuilds %q, want public.off_t_a at once", got)
	}
	if option := h.option("off_t"); option != "off" {
		t.Fatalf("after the first rebuild the option reads %q, want off", option)
	}
	h.cycleOf(h.upkeep, "off_t")
	if got := h.started(StatementRebuild); !slices.Equal(got, []string{"public.off_t_a", "public.off_t_all"}) {
		t.Errorf("the cycle started the rebuilds %q, want both graphs, smaller first", got)
	}
	if after := []uint32{h.oid("off_t_a"), h.oid("off_t_all")}; after[0] == before[0] || after[1] == before[1] {
		t.Errorf("the graphs went from OIDs %v to %v, want each new", before, after)
	}
	if option := h.option("off_t"); option != "off" || len(h.lines(LineOption)) != 0 {
		t.Errorf("the option reads %q after %d change(s), want off after none", option, len(h.lines(LineOption)))
	}
}

// TestAGraphFirstSeenIsNotRebuilt (cf-rebuild c): a named table whose option is on keeps its
// graphs, recorded at first sight and not due, through passes before and after inserts that double
// its rows, since inserts grow the population with the graph.
func TestAGraphFirstSeenIsNotRebuilt(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	h.upkeep = h.buildWith(Config{Tables: named(t, "public.seen_t")})
	h.graphTable("seen_t", false, "a", "all")
	before := []uint32{h.oid("seen_t_a"), h.oid("seen_t_all")}
	for range 2 {
		h.passAndSettle()
	}
	h.exec(`insert into seen_t (kind, embedding) select case when g % 3 = 0 then 'a' else 'b' end,
		array[random(), random(), random()]::vector from generate_series(1, 300) g`)
	h.exec(`analyze seen_t`)
	for range 2 {
		h.passAndSettle()
	}
	if started := h.lines(LineStarted); len(started) != 0 {
		t.Errorf("passes over graphs first seen started %q, want nothing", started)
	}
	if after := []uint32{h.oid("seen_t_a"), h.oid("seen_t_all")}; !slices.Equal(after, before) {
		t.Errorf("the graphs went from OIDs %v to %v, want them unchanged", before, after)
	}
	var due int
	var cycle *time.Time
	if err := h.db.Pool.QueryRow(h.ctx, `select (select count(*) from index_upkeep where table_name = 'public.seen_t' and due_now),
		(select cycle_due_at from index_upkeep_tables where table_name = 'public.seen_t')`).Scan(&due, &cycle); err != nil {
		t.Fatal(err)
	}
	if due != 0 || cycle != nil {
		t.Errorf("the record holds %d index(es) due at once and the cycle due at %v, want none and none", due, cycle)
	}
}

// TestAPartitionsCountersResetMakeItsGraphDue (cf-rebuild c): of two meaning_vectors partitions the
// prefix names, each with a graph and a few updates and deletes, the one whose counters are reset
// below its baseline has its graph due: it stays due through the pause's refusal and rebuilds once
// the pause lifts, while its neighbour, whose counters stand, starts nothing.
func TestAPartitionsCountersResetMakeItsGraphDue(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	h.upkeep = h.buildWith(Config{Tables: named(t, "public.meaning_vectors_p_upkw*")})
	writes := h.connect()
	for _, key := range []string{"upkwa", "upkwb"} {
		partition := "meaning_vectors_p_" + key
		h.exec(`create table ` + partition + ` partition of meaning_vectors for values in ('` + key + `') with (autovacuum_enabled = false)`)
		h.exec(`insert into meaning_vectors (project_key, kind, id, owner_id, model, embedding)
			select $1, 'issue', 'i' || g, 'o', 'm', (select array_agg(random()::real) from generate_series(1, 1536) x where g > 0)::halfvec(1536)
			from generate_series(1, 200) g`, key)
		h.exec(`create index ` + partition + `_graph on ` + partition + ` using hnsw (embedding_prefix halfvec_l2_ops)`)
		if _, err := writes.Exec(h.ctx, `update `+partition+` set model = 'n' where id in ('i1', 'i2', 'i3', 'i4', 'i5')`); err != nil {
			t.Fatal(err)
		}
		if _, err := writes.Exec(h.ctx, `delete from `+partition+` where id in ('i6', 'i7', 'i8')`); err != nil {
			t.Fatal(err)
		}
		h.exec(`analyze ` + partition)
	}
	if _, err := writes.Exec(h.ctx, `select pg_stat_force_next_flush()`); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "both partitions' update and delete counters", func() (struct{}, bool) {
		var n int
		err := h.db.Pool.QueryRow(h.ctx, `select count(*) from pg_stat_user_tables where relname like 'meaning_vectors_p_upkw%'
			and n_tup_upd = 5 and n_tup_del = 3`).Scan(&n)
		return struct{}{}, err == nil && n == 2
	})
	h.passAndSettle()
	if started := h.lines(LineStarted); len(started) != 0 {
		t.Fatalf("the first pass over the partitions started %q, want nothing", started)
	}
	h.exec(`select pg_stat_reset_single_table_counters('public.meaning_vectors_p_upkwa'::regclass)`)
	h.exec(`update index_upkeep_state set paused = true`)
	h.passAndSettle()
	refused := h.linesWhere(LineRefused, "table", "public.meaning_vectors_p_upkwa")
	if len(refused) != 1 || h.field(refused[0], "guard") != string(GuardPause) || len(h.lines(LineStarted)) != 0 {
		t.Fatalf("with the pause standing the reset partition logged the refusals %q and %d start(s), want one by the pause and none",
			refused, len(h.lines(LineStarted)))
	}
	h.exec(`update index_upkeep_state set paused = false`)
	h.passAndSettle()
	if got := h.started(StatementRebuild); !slices.Equal(got, []string{"public.meaning_vectors_p_upkwa_graph"}) {
		t.Fatalf("once the pause lifted the pass started the rebuilds %q, want the reset partition's graph", got)
	}
	for range 3 {
		h.passAndSettle()
	}
	if started := h.linesWhere(LineStarted, "table", "public.meaning_vectors_p_upkwb"); len(started) != 0 {
		t.Errorf("the neighbour, whose counters stand, started %q, want nothing", started)
	}
}

// TestARefusedStartLogsItsGuardAndStartsNothing (cf-rebuild d): a graph due at once starts no
// rebuild under each guard in turn: free disk below 2.0 times the graph while room to grow would
// cover it; a fresh reading at the CPU bar; a reading whose newest sample is 7 minutes old; samples
// of 32 reserved cores at 40% on an instance of 16 cores; a gauge error; a relation past the freeze
// threshold; another index build in the same database; a session holding
// store.MeaningGraphBuildsKey, as meaning graph builds do also between their builds; and the pause.
// Each pass logs the refusal with its guard and reading, and the record keeps the guard as what held
// the cycle. With the guard lifted, the next pass starts the rebuild.
func TestARefusedStartLogsItsGuardAndStartsNothing(t *testing.T) {
	t.Parallel()
	const gib = int64(1) << 30
	for _, row := range []struct {
		name    string
		guard   Guard
		reading string
		gauge   string
		config  Config
		hold    func(h *harness) (release func())
	}{
		{name: "free disk below the need, room to grow above it", guard: GuardDisk, reading: "need_bytes",
			gauge: gauged(100*gib-9*gib-1000, 1<<40, 16, "1m", 0.1, 16)},
		{name: "a fresh reading at the bar", guard: GuardLoad, reading: "busy_cores", gauge: gauged(10*gib, 0, 16, "1m", 0.54, 16)},
		{name: "a newest sample 7 minutes old", guard: GuardLoad, reading: "sample_age", gauge: gauged(10*gib, 0, 16, "7m", 0.1, 16)},
		{name: "32 reserved cores at 40% on 16 current", guard: GuardLoad, reading: "busy_cores", gauge: gauged(10*gib, 0, 16, "1m", 0.4, 32)},
		{name: "a gauge error", guard: GuardGauge, reading: "error",
			gauge: `{"quota_bytes":107374182400,"used_bytes":1,"current_cores":16,"samples":[],"error":"timeSeries.list answered 403"}`},
		{name: "a relation past the freeze threshold", guard: GuardFreezing, reading: "freeze_threshold", config: Config{FreezeThreshold: 1}},
		{name: "another index build in this database", guard: GuardOtherBuilds, reading: "other_builds",
			hold: func(h *harness) func() { return h.otherBuild("elsewhere") }},
		{name: "meaning graph builds holding their key", guard: GuardGraphBuilds, reading: "graph_builds",
			hold: func(h *harness) func() {
				holder := h.connect()
				if _, err := holder.Exec(h.ctx, `select pg_advisory_lock_shared($1)`, store.MeaningGraphBuildsKey); err != nil {
					h.t.Fatalf("hold the meaning graph builds' key: %v", err)
				}
				return func() {
					if _, err := holder.Exec(h.ctx, `select pg_advisory_unlock_shared($1)`, store.MeaningGraphBuildsKey); err != nil {
						h.t.Fatalf("free the meaning graph builds' key: %v", err)
					}
				}
			}},
		{name: "the pause", guard: GuardPause, reading: "paused", hold: func(h *harness) func() {
			h.exec(`update index_upkeep_state set paused = true`)
			return func() { h.exec(`update index_upkeep_state set paused = false`) }
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, Config{})
			config := row.config
			config.Tables = named(t, "public.refused_t")
			h.upkeep = h.buildWith(config)
			h.graphTable("refused_t", true, "a")
			if row.gauge != "" {
				h.writeGauge(row.gauge)
			}
			release := func() {}
			if row.hold != nil {
				release = row.hold(h)
			}
			for range 2 {
				h.passAndSettle()
			}
			if started := h.lines(LineStarted); len(started) != 0 {
				t.Fatalf("under %s the passes started %q, want nothing", row.name, started)
			}
			refused := h.linesWhere(LineRefused, "table", "public.refused_t")
			if len(refused) != 2 {
				t.Fatalf("the two passes logged the refusals %q, want two; the log:\n%s", refused, h.logs.String())
			}
			for _, line := range refused {
				if h.field(line, "guard") != string(row.guard) || h.field(line, "statement") != string(StatementRebuild) ||
					h.field(line, "index") != "public.refused_t_a" {
					t.Errorf("a refusal reads %q, want guard %s, statement rebuild and index public.refused_t_a", line, row.guard)
				}
				h.field(line, row.reading)
			}
			if held := h.held("refused_t"); held["reason"] != "guard" || held["guard"] != string(row.guard) {
				t.Errorf("the record keeps %v as what held the cycle, want the guard %s", held, row.guard)
			}
			release()
			h.writeGauge(passingGauge)
			h.upkeep = h.buildWith(Config{Tables: config.Tables})
			h.passAndSettle()
			if got := h.started(StatementRebuild); !slices.Equal(got, []string{"public.refused_t_a"}) {
				t.Errorf("with the guard lifted the pass started the rebuilds %q, want public.refused_t_a", got)
			}
		})
	}
}

// TestTheCycleCleanupChecksOnlyThePause (cf-rebuild d): an owed cycle cleanup starts and completes
// under free disk below any need, load at the bar, a gauge error, a relation past the freeze
// threshold and another index build in the same database; under the pause it is refused, logged
// with the pause, and starts once the pause lifts.
func TestTheCycleCleanupChecksOnlyThePause(t *testing.T) {
	t.Parallel()
	const gib = int64(1) << 30
	for _, row := range []struct {
		name   string
		gauge  string
		config Config
		hold   func(h *harness) (release func())
	}{
		{name: "free disk below any need", gauge: gauged(100*gib-9*gib, 0, 16, "1m", 0.1, 16)},
		{name: "load at the bar", gauge: gauged(10*gib, 0, 16, "1m", 0.9, 16)},
		{name: "a gauge error", gauge: `{"quota_bytes":1,"used_bytes":1,"current_cores":16,"samples":[],"error":"timeSeries.list answered 403"}`},
		{name: "a relation past the freeze threshold", config: Config{FreezeThreshold: 1}},
		{name: "another index build in this database", hold: func(h *harness) func() { return h.otherBuild("elsewhere") }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, Config{})
			config := row.config
			config.Tables = named(t, "public.owed_t")
			h.upkeep = h.buildWith(config)
			h.graphTable("owed_t", false, "a")
			h.owe("owed_t")
			if row.gauge != "" {
				h.writeGauge(row.gauge)
			}
			if row.hold != nil {
				defer row.hold(h)()
			}
			h.passAndSettle()
			if got := h.started(StatementCleanup); !slices.Equal(got, []string{"public.owed_t"}) {
				t.Fatalf("under %s the owed cleanup's pass started %q, want public.owed_t's cleanup; the log:\n%s", row.name, got, h.logs.String())
			}
			if cleaned := h.cleaned("owed_t"); len(cleaned) != 1 {
				t.Errorf("the cleanup logged %q, want one completion", cleaned)
			}
		})
	}
	t.Run("the pause", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, Config{})
		h.upkeep = h.buildWith(Config{Tables: named(t, "public.owed_t")})
		h.graphTable("owed_t", false, "a")
		h.owe("owed_t")
		h.exec(`update index_upkeep_state set paused = true`)
		h.passAndSettle()
		refused := h.linesWhere(LineRefused, "table", "public.owed_t")
		if len(h.started(StatementCleanup)) != 0 || len(refused) != 1 || h.field(refused[0], "guard") != string(GuardPause) ||
			h.field(refused[0], "statement") != string(StatementCleanup) {
			t.Fatalf("under the pause the owed cleanup started %q and was refused %q, want nothing started and one refusal by the pause",
				h.started(StatementCleanup), refused)
		}
		h.exec(`update index_upkeep_state set paused = false`)
		h.passAndSettle()
		if got := h.started(StatementCleanup); !slices.Equal(got, []string{"public.owed_t"}) {
			t.Errorf("once the pause lifted the pass started %q, want the owed cleanup", got)
		}
	})
}

// TestAKeyHolderStopsEveryStart (cf-rebuild f, k): while a session of the test's own holds UPKP, a
// due cycle starts nothing at either of two passes and the record holds no start. Of two upkeeps
// over the same database, as two servers, the second starts nothing while the first's rebuild runs,
// and starts the next statement once it has ended.
func TestAKeyHolderStopsEveryStart(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	config := Config{Tables: named(t, "public.kh_a", "public.kh_b")}
	h.upkeep = h.buildWith(config)
	h.graphTable("kh_a", true, "a")
	h.graphTable("kh_b", true, "a")
	holder := h.connect()
	if _, err := holder.Exec(h.ctx, `select pg_advisory_lock($1, 0)`, KeyNamespace); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		h.passAndSettle()
	}
	if started := h.lines(LineStarted); len(started) != 0 {
		t.Fatalf("while another session held UPKP the passes started %q, want nothing", started)
	}
	if _, ok := h.recordedStart("kh_a_a", false); ok {
		t.Fatal("while another session held UPKP the record holds a start")
	}
	if _, err := holder.Exec(h.ctx, `select pg_advisory_unlock($1, 0)`, KeyNamespace); err != nil {
		t.Fatal(err)
	}
	second := h.buildWith(config)
	release := h.writer("kh_a")
	h.pass()
	h.waiting(store.MaintenanceReindexApplication)
	h.passOf(second)
	if got := h.started(StatementRebuild); !slices.Equal(got, []string{"public.kh_a_a"}) {
		t.Fatalf("with the first upkeep's rebuild running the second's pass left the starts %q, want the first's alone", got)
	}
	release()
	h.idle(h.upkeep)
	h.passOf(second)
	h.idle(second)
	if got := h.lines(LineStarted); len(got) != 2 {
		t.Errorf("once the first rebuild ended the second upkeep's pass left the starts %q, want a second start", got)
	}
}

// TestABtreeIndexIsNeverRebuilt (cf-rebuild l): a cycle of a table with three HNSW indexes and two
// btree indexes rebuilds the three graphs, smallest first, then cleans up; each btree index keeps
// its OID.
func TestABtreeIndexIsNeverRebuilt(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	h.upkeep = h.buildWith(Config{Tables: named(t, "public.bt")})
	h.graphTable("bt", true, "a", "b", "all")
	h.exec(`create index bt_kind on bt (kind)`)
	h.exec(`create index bt_id_kind on bt (id, kind)`)
	btrees := []uint32{h.oid("bt_pkey"), h.oid("bt_kind"), h.oid("bt_id_kind")}
	graphs := []string{"public.bt_a", "public.bt_b", "public.bt_all"}
	slices.SortFunc(graphs, func(a, b string) int {
		return int(h.size(strings.TrimPrefix(a, "public.")) - h.size(strings.TrimPrefix(b, "public.")))
	})
	h.cycleOf(h.upkeep, "bt")
	if got := h.started(StatementRebuild); !slices.Equal(got, graphs) {
		t.Errorf("the cycle started the rebuilds %q, want the three graphs smallest first, %q", got, graphs)
	}
	if after := []uint32{h.oid("bt_pkey"), h.oid("bt_kind"), h.oid("bt_id_kind")}; !slices.Equal(after, btrees) {
		t.Errorf("the btree indexes went from OIDs %v to %v, want them unchanged", btrees, after)
	}
}

// TestARetiredIndexIsNeverRebuilt (cf-rebuild m): with the retired list naming one of a table's two
// graphs, the cycle rebuilds the other alone and cleans up, and the retired graph keeps its OID; the
// control, with the list empty, rebuilds both.
func TestARetiredIndexIsNeverRebuilt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		retired []string
		want    []string
	}{
		{"retired", []string{"public.ret_all"}, []string{"public.ret_a"}},
		{"control: none retired", nil, []string{"public.ret_a", "public.ret_all"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, Config{})
			h.upkeep = h.buildWith(Config{Tables: named(t, "public.ret"), ExtraRetired: row.retired})
			h.graphTable("ret", true, "a", "all")
			before := h.oid("ret_all")
			h.cycleOf(h.upkeep, "ret")
			if got := h.started(StatementRebuild); !slices.Equal(got, row.want) {
				t.Errorf("the cycle started the rebuilds %q, want %q", got, row.want)
			}
			if kept := h.oid("ret_all") == before; kept != (row.retired != nil) {
				t.Errorf("public.ret_all kept its OID: %t, want %t", kept, row.retired != nil)
			}
		})
	}
}

// TestAServerWithNoGaugeStartsNothingAndSaysSo (cf-rebuild m): an upkeep with no gauge starts no
// rebuild of a graph due at once over three passes and logs the no-gauge line once; the control,
// the same table with a gauge, starts its rebuild at the next pass.
func TestAServerWithNoGaugeStartsNothingAndSaysSo(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	config := Config{Tables: named(t, "public.ng")}
	h.upkeep = h.build(nil, config)
	h.graphTable("ng", true, "a")
	for range 3 {
		h.passAndSettle()
	}
	if started := h.lines(LineStarted); len(started) != 0 {
		t.Fatalf("an upkeep with no gauge started %q, want nothing", started)
	}
	if n := h.logged(LineNoGauge); n != 1 {
		t.Errorf("three passes with no gauge logged the no-gauge line %d time(s), want once", n)
	}
	h.upkeep = h.buildWith(config)
	h.passAndSettle()
	if got := h.started(StatementRebuild); !slices.Equal(got, []string{"public.ng_a"}) {
		t.Errorf("control: with a gauge the pass started %q, want public.ng_a's rebuild", got)
	}
}

// TestTheWarningsSurviveANewUpkeep (cf-rebuild n): a cycle the disk guard refuses at every pass
// logs the overdue warning, past a lowered deadline, with its due time and the guard that held it,
// and after each of two new upkeeps over the same record, as two restarts, it names the same due
// time and the same guard. A gauge that never answers logs the telemetry warning, past a lowered
// age, with its last error and that it never answered, measured from the first pass with that
// gauge, which two new upkeeps keep.
func TestTheWarningsSurviveANewUpkeep(t *testing.T) {
	t.Parallel()
	t.Run("overdue", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, Config{})
		config := Config{Tables: named(t, "public.warn"), CycleDeadline: time.Millisecond}
		h.writeGauge(gauged(100<<30-9<<30-1000, 0, 16, "1m", 0.1, 16))
		h.graphTable("warn", true, "a")
		h.upkeep = h.buildWith(config)
		h.passAndSettle()
		var due time.Time
		if err := h.db.Pool.QueryRow(h.ctx, `select cycle_due_at from index_upkeep_tables where table_name = 'public.warn'`).Scan(&due); err != nil {
			t.Fatal(err)
		}
		for restart := range 3 {
			if restart > 0 {
				h.upkeep = h.buildWith(config)
			}
			before := len(h.lines(LineOverdue))
			h.databaseClockPast("the cycle's deadline", due, config.CycleDeadline)
			h.passAndSettle()
			lines := h.lines(LineOverdue)
			if len(lines) != before+1 {
				t.Fatalf("after %d restart(s) the pass logged %d overdue line(s), want one more than %d", restart, len(lines), before)
			}
			line := lines[len(lines)-1]
			var heldReading struct {
				Guard string `json:"guard"`
			}
			if err := json.Unmarshal([]byte(h.field(line, "held_reading")), &heldReading); err != nil {
				t.Fatalf("the overdue line's held_reading is no JSON: %v: %s", err, line)
			}
			if h.field(line, "level") != "WARN" || h.field(line, "table") != "public.warn" || h.field(line, "due_at") != due.UTC().Format(time.RFC3339Nano) ||
				h.field(line, "held") != "guard" || heldReading.Guard != string(GuardDisk) {
				t.Errorf("after %d restart(s) the overdue line reads %q, want WARN, due_at %s and the disk guard", restart, line, due.UTC().Format(time.RFC3339Nano))
			}
			h.field(line, "held_at")
			h.field(line, "deadline")
		}
	})
	t.Run("telemetry", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, Config{})
		config := Config{FailingAge: time.Millisecond}
		h.writeGauge(`{"quota_bytes":1,"used_bytes":1,"current_cores":16,"samples":[],"error":"timeSeries.list answered 403"}`)
		h.upkeep = h.buildWith(config)
		h.passAndSettle()
		var first time.Time
		if err := h.db.Pool.QueryRow(h.ctx, `select gauge_first_pass_at from index_upkeep_state`).Scan(&first); err != nil {
			t.Fatal(err)
		}
		for restart := range 3 {
			if restart > 0 {
				h.upkeep = h.buildWith(config)
			}
			before := len(h.lines(LineGaugeFailing))
			h.databaseClockPast("the gauge's failing age", first, config.FailingAge)
			h.passAndSettle()
			lines := h.lines(LineGaugeFailing)
			if len(lines) != before+1 {
				t.Fatalf("after %d restart(s) the pass logged %d telemetry line(s), want one more than %d", restart, len(lines), before)
			}
			line := lines[len(lines)-1]
			if h.field(line, "level") != "WARN" || h.field(line, "never_answered") != "true" || h.field(line, "first_pass_at") != first.UTC().Format(time.RFC3339Nano) ||
				!strings.Contains(h.field(line, "last_error"), "403") || h.field(line, "gauge") != "fixed:"+h.gauge {
				t.Errorf("after %d restart(s) the telemetry line reads %q, want WARN, never_answered, first_pass_at %s and the 403", restart, line, first.UTC().Format(time.RFC3339Nano))
			}
			h.field(line, "failing_after")
		}
	})
}

// TestACyclePastItsDeadlineIsWarnedAndRunsToItsCleanup (cf-rebuild p): a rebuild slowed past a
// lowered deadline is not cancelled: each of three passes while it runs logs the overdue warning with
// the due time and that nothing held the cycle, and its backend runs on; once it ends the cycle
// completes with its cleanup.
func TestACyclePastItsDeadlineIsWarnedAndRunsToItsCleanup(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	config := Config{Tables: named(t, "public.late"), CycleDeadline: time.Millisecond}
	h.upkeep = h.buildWith(config)
	h.graphTable("late", true, "a")
	release := h.writer("late")
	h.pass()
	pid := h.waiting(store.MaintenanceReindexApplication)
	due := h.cycleDueAt("late")
	for i := range 3 {
		h.databaseClockPast("the cycle's deadline", due, config.CycleDeadline)
		h.pass()
		if n := len(h.lines(LineOverdue)); n < i+1 {
			t.Fatalf("after %d pass(es) past the deadline the log holds %d overdue line(s), want at least %d", i+1, n, i+1)
		}
	}
	if again := h.waiting(store.MaintenanceReindexApplication); again != pid {
		t.Fatalf("the rebuild's backend %d is gone, and %d waits instead: the deadline ended it", pid, again)
	}
	line := h.line(LineOverdue)
	if h.field(line, "table") != "public.late" || h.field(line, "held") != "none" {
		t.Errorf("the overdue line reads %q, want public.late with nothing held", line)
	}
	release()
	h.idle(h.upkeep)
	rebuilt := h.linesWhere(LineRebuild, "index", "public.late_a")
	if len(rebuilt) != 1 || h.field(rebuilt[0], "outcome") != string(OutcomeCompleted) {
		t.Fatalf("the slowed rebuild ended %q, want completed", rebuilt)
	}
	h.cycleOf(h.upkeep, "late")
}

// TestACycleWhoseCleanupDidNotStartInTimeStartsAgain (cf-rebuild l): a cycle whose cleanup has not
// started within a lowered restart window of its last rebuild starts again: the pass logs the
// restart with the last rebuild's time and the window, and rebuilds the smaller graph again rather
// than the larger one the cycle had not reached. The control, with the default window, goes on to
// the larger graph.
func TestACycleWhoseCleanupDidNotStartInTimeStartsAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		window time.Duration
		want   []string
	}{
		{"a window of 1 ms", time.Millisecond, []string{"public.stale_a", "public.stale_a"}},
		{"control: the default window", 0, []string{"public.stale_a", "public.stale_all"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, Config{})
			h.upkeep = h.buildWith(Config{Tables: named(t, "public.stale"), RestartWindow: row.window})
			h.graphTable("stale", true, "a", "all")
			h.passAndSettle()
			h.databaseClockPast("a millisecond past the cycle's last rebuild", h.lastRebuildAt("stale"), time.Millisecond)
			h.passAndSettle()
			if got := h.started(StatementRebuild); !slices.Equal(got, row.want) {
				t.Fatalf("the two passes started the rebuilds %q, want %q", got, row.want)
			}
			restarted := h.lines(LineCycleRestarted)
			if row.window == 0 {
				if len(restarted) != 0 {
					t.Errorf("control: the default window restarted %q, want nothing", restarted)
				}
				return
			}
			if len(restarted) != 1 || h.field(restarted[0], "table") != "public.stale" || h.field(restarted[0], "restart_window") != "1ms" {
				t.Errorf("the restart lines are %q, want one naming public.stale and the 1ms window", restarted)
			}
			h.field(restarted[0], "last_rebuild_at")
		})
	}
}

// TestARunningRebuildKeepsItsCycleFromStartingAgain (cf-rebuild l): while the rebuild of a cycle's
// second graph runs, its start undecided, a pass of an upkeep whose restart window of 1 ms has long
// passed since the first graph's rebuild starts the cycle no sooner: it logs no restart, and the
// cycle keeps the first graph it rebuilt. Once that rebuild ends, the cycle holds both graphs. The
// window's restart itself, once no start is undecided, is TestACycleWhoseCleanupDidNotStartInTimeStartsAgain's.
func TestARunningRebuildKeepsItsCycleFromStartingAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	tables := named(t, "public.running")
	h.upkeep = h.buildWith(Config{Tables: tables})
	h.graphTable("running", true, "a", "all")
	rebuilt := func() []string {
		t.Helper()
		var names []string
		if err := h.db.Pool.QueryRow(h.ctx, `select rebuilt from index_upkeep_tables where table_name = 'public.running'`).Scan(&names); err != nil {
			t.Fatal(err)
		}
		return names
	}
	h.passAndSettle()
	if got := rebuilt(); !slices.Equal(got, []string{"public.running_a"}) {
		t.Fatalf("after the first rebuild the cycle holds %q, want public.running_a", got)
	}
	release := h.writer("running")
	h.pass()
	h.waiting(store.MaintenanceReindexApplication)
	if _, ok := h.recordedStart("running_all", false); !ok {
		t.Fatal("the second graph's rebuild runs but the record holds no start of it")
	}
	h.databaseClockPast("the restart window past the cycle's first rebuild", h.lastRebuildAt("running"), time.Millisecond)
	h.passOf(h.buildWith(Config{Tables: tables, RestartWindow: time.Millisecond}))
	if restarted := h.lines(LineCycleRestarted); len(restarted) != 0 {
		t.Errorf("with a rebuild of the cycle running, a pass past the restart window logged %q, want no restart", restarted)
	}
	if got := rebuilt(); !slices.Equal(got, []string{"public.running_a"}) {
		t.Errorf("with a rebuild of the cycle running, a pass past the restart window left the cycle holding %q, want public.running_a", got)
	}
	release()
	h.idle(h.upkeep)
	if got := rebuilt(); !slices.Equal(got, []string{"public.running_a", "public.running_all"}) {
		t.Errorf("once the running rebuild ended the cycle holds %q, want both graphs", got)
	}
}

// TestAGraphAddedInMidCycleIsRebuiltBeforeTheCleanup: a graph made after the cycle's first rebuild
// joins the cycle, which rebuilds it before its cleanup.
func TestAGraphAddedInMidCycleIsRebuiltBeforeTheCleanup(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	h.upkeep = h.buildWith(Config{Tables: named(t, "public.mid")})
	h.graphTable("mid", true, "a")
	h.passAndSettle()
	h.hnsw("mid", "all")
	h.cycleOf(h.upkeep, "mid")
	var order []string
	for _, line := range h.lines(LineStarted) {
		target, _ := horizontest.Field(line, "index")
		if target == "" {
			target, _ = horizontest.Field(line, "table")
		}
		order = append(order, h.field(line, "statement")+" "+target)
	}
	if want := []string{"rebuild public.mid_a", "rebuild public.mid_all", "cleanup public.mid"}; !slices.Equal(order, want) {
		t.Errorf("the cycle started %q, want %q", order, want)
	}
}

// TestATableThatLeavesTheSettingMidRebuildStartsNothingMore: a table that leaves the setting while
// its rebuild runs, and that no process has stamped for NamedSettle, keeps its option and its rows
// while that rebuild runs; once the rebuild has ended, the next pass resets its option and removes
// its rows, and no pass starts its other graph.
func TestATableThatLeavesTheSettingMidRebuildStartsNothingMore(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	first := h.buildWith(Config{Tables: named(t, "public.leave")})
	h.graphTable("leave", true, "a", "all")
	other := h.oid("leave_all")
	release := h.writer("leave")
	h.passOf(first)
	h.waiting(store.MaintenanceReindexApplication)
	after := h.buildWith(Config{})
	h.unname("leave")
	h.passOf(after)
	if option := h.option("leave"); option != "off" {
		t.Errorf("while the table's rebuild runs the pass left its option %q, want it untouched, off", option)
	}
	if tables, indexes := h.recorded("leave"); tables != 1 || indexes != 2 {
		t.Errorf("while the table's rebuild runs the record holds %d and %d row(s), want 1 and 2", tables, indexes)
	}
	release()
	h.idle(first)
	for range 2 {
		h.passOf(after)
		h.idle(after)
	}
	if option := h.option("leave"); option != "" {
		t.Errorf("after the rebuild the option reads %q, want it reset", option)
	}
	if tables, indexes := h.recorded("leave"); tables != 0 || indexes != 0 {
		t.Errorf("after the rebuild the record holds %d and %d row(s) of the table, want none", tables, indexes)
	}
	if got := h.started(StatementRebuild); !slices.Equal(got, []string{"public.leave_a"}) || h.oid("leave_all") != other {
		t.Errorf("the starts are %q and public.leave_all's OID moved: %t, want the first rebuild alone and the other graph untouched",
			got, h.oid("leave_all") != other)
	}
}

// TestTheNearLimitCancelsARunningRebuild (cf-rebuild h): while a rebuild runs, a second upkeep
// whose near-limit age every relation passes cancels it at its pass and logs the give-way to
// freezing, naming the backend, the rebuild and its table; the rebuild ends cancelled, and the
// record keeps freezing as what held the cycle.
func TestTheNearLimitCancelsARunningRebuild(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	tables := named(t, "public.near")
	h.upkeep = h.buildWith(Config{Tables: tables})
	h.graphTable("near", true, "a")
	release := h.writer("near")
	defer release()
	h.pass()
	pid := h.waiting(store.MaintenanceReindexApplication)
	h.passOf(h.buildWith(Config{Tables: tables, NearLimit: 1}))
	gave := h.lines(LineGaveWay)
	if len(gave) != 1 {
		t.Fatalf("the near-limit pass logged the give-ways %q, want one", gave)
	}
	if h.field(gave[0], "pid") != strconv.FormatUint(uint64(pid), 10) || h.field(gave[0], "statement") != string(StatementRebuild) ||
		h.field(gave[0], "table") != "public.near" || !strings.HasPrefix(h.field(gave[0], "to"), "freezing ") {
		t.Errorf("the give-way reads %q, want the rebuild's backend %d, its table and freezing", gave[0], pid)
	}
	h.idle(h.upkeep)
	ended := h.linesWhere(LineRebuild, "index", "public.near_a")
	if len(ended) != 1 || h.field(ended[0], "outcome") != string(OutcomeCancelled) {
		t.Fatalf("the rebuild ended %q, want cancelled", ended)
	}
	if held := h.held("near"); held["reason"] != "freezing" {
		t.Errorf("the record keeps %v as what held the cycle, want freezing", held)
	}
}

// afterGiveWay is a slog handler that runs then, once, after it has written a give-way line: a test
// holds there the pass that gave way, on that pass's own goroutine.
type afterGiveWay struct {
	slog.Handler
	once *sync.Once
	then func()
}

func (a afterGiveWay) Handle(ctx context.Context, r slog.Record) error {
	err := a.Handler.Handle(ctx, r)
	if r.Message == LineGaveWay {
		a.once.Do(a.then)
	}
	return err
}

// TestAPassThatGaveWayStartsNothingMoreOnceItsRebuildHasEnded (cf-rebuild h): the pass that cancels
// a running rebuild for freezing starts nothing more and drops no leftover, also where the
// cancelled rebuild has ended and given UPKP back before the pass reaches its starts. The pass is
// held at its give-way line until the rebuild's goroutine has ended, no backend holds UPKP and the
// writer the rebuild waited behind has rolled back; it then logs no other start, no refusal and no
// leftover drop, the rebuild's invalid _ccnew stays for the next pass, and the record keeps
// freezing as what held the cycle.
func TestAPassThatGaveWayStartsNothingMoreOnceItsRebuildHasEnded(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	tables := named(t, "public.ended")
	h.upkeep = h.buildWith(Config{Tables: tables})
	h.graphTable("ended", true, "a")
	release := h.writer("ended")
	defer release()
	h.pass()
	h.waiting(store.MaintenanceReindexApplication)
	hold := afterGiveWay{Handler: slog.NewTextHandler(h.logs, nil), once: &sync.Once{}, then: func() {
		h.idle(h.upkeep)
		h.keyFree()
		release()
	}}
	near, err := New(Options{Store: h.db, Gauge: dbgauge.Fixed{Path: h.gauge}, GaugeConfig: "fixed:" + h.gauge,
		Config: Config{Tables: tables, NearLimit: 1}, Logger: slog.New(hold)})
	if err != nil {
		t.Fatalf("New = %v", err)
	}
	h.passOf(near)
	if gave := h.lines(LineGaveWay); len(gave) != 1 {
		t.Fatalf("the near-limit pass logged the give-ways %q, want one", gave)
	}
	if ended := h.linesWhere(LineRebuild, "index", "public.ended_a"); len(ended) != 1 || h.field(ended[0], "outcome") != string(OutcomeCancelled) {
		t.Fatalf("the rebuild ended %q, want cancelled", ended)
	}
	if started, refused, dropped := h.lines(LineStarted), h.lines(LineRefused), h.lines(LineLeftoverDropped); len(started) != 1 || len(refused) != 0 || len(dropped) != 0 {
		t.Errorf("after its give-way the pass left the starts %q, the refusals %q and the drops %q, want the cancelled rebuild's start alone", started, refused, dropped)
	}
	if left := h.invalidLeftovers("ended"); len(left) == 0 {
		t.Errorf("the cancelled rebuild's invalid _ccnew is gone after the pass that gave way, want it left for the next pass")
	}
	if held := h.held("ended"); held["reason"] != "freezing" {
		t.Errorf("the record keeps %v as what held the cycle, want freezing", held)
	}
	h.idle(near)
}

// TestTheNearLimitCancelsNoVacuum: with every relation past the near-limit age, a pass does not
// signal the cycle's cleanup slowed behind its table's lock; it completes once the lock is free.
func TestTheNearLimitCancelsNoVacuum(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	tables := named(t, "public.nv_cycle")
	h.upkeep = h.buildWith(Config{Tables: tables})
	near := h.buildWith(Config{Tables: tables, NearLimit: 1})
	h.graphTable("nv_cycle", true, "a")
	h.owe("nv_cycle")
	release := h.slow("nv_cycle")
	h.pass()
	pid := h.waiting(store.MaintenanceCleanupApplication)
	h.passOf(near)
	if gave := h.lines(LineGaveWay); len(gave) != 0 || h.waiting(store.MaintenanceCleanupApplication) != pid {
		t.Fatalf("past the near limit the pass logged %q beside the cycle cleanup's waiting backend %d, want no give-way and the cleanup waiting", gave, pid)
	}
	release()
	h.idle(h.upkeep)
	if cleaned := h.cleaned("nv_cycle"); len(cleaned) != 1 {
		t.Errorf("the cycle's cleanup logged %q, want one completion", cleaned)
	}
}

// TestAStartLostToTheSlotRecordsNoTurnAndNoHold (cf-want): a want of one table and a due cycle of
// another, each statement with a recorded duration, so the want's rebuild goes first. A pass made
// while the process's maintenance slot is still taken, as by a statement whose connection is still
// closing, starts nothing, and records neither the turn (cycle_turn) nor the want as what held the
// due cycle, and logs no held want: no statement began. The control frees the slot: the next pass
// starts the wanted rebuild and records both.
func TestAStartLostToTheSlotRecordsNoTurnAndNoHold(t *testing.T) {
	// Not parallel: the want has priority only while no older transaction runs on the server.
	h := newHarness(t, Config{})
	h.upkeep = h.buildWith(Config{Tables: named(t, "public.ls_due", "public.ls_want")})
	h.graphTable("ls_due", true, "a")
	h.graphTable("ls_want", false, "a")
	h.record()
	h.timed("ls_due", "ls_want")
	wanted := h.want("ls_want")
	h.noOlderTransaction(wanted)
	turn := func() bool {
		t.Helper()
		var turn bool
		if err := h.db.Pool.QueryRow(h.ctx, `select cycle_turn from index_upkeep_state`).Scan(&turn); err != nil {
			t.Fatal(err)
		}
		return turn
	}
	h.upkeep.slot <- struct{}{}
	h.pass()
	if got := h.started(StatementRebuild); len(got) != 0 {
		t.Fatalf("with the slot taken the pass started %q, want nothing", got)
	}
	if held, cycleTurn, logged := h.held("ls_due"), turn(), h.lines(LineWantHeld); held["reason"] == "want" || cycleTurn || len(logged) != 0 {
		t.Errorf("after a pass whose wanted rebuild did not begin the due cycle's hold is %v, cycle_turn is %t and the held wants logged are %q, "+
			"want no want's hold, false and none", held, cycleTurn, logged)
	}
	<-h.upkeep.slot
	h.passAndSettle()
	if got := h.started(StatementRebuild); !slices.Equal(got, []string{"public.ls_want_a"}) {
		t.Fatalf("control: with the slot free the pass started %q, want the wanted rebuild public.ls_want_a", got)
	}
	if held, cycleTurn := h.held("ls_due"), turn(); held["reason"] != "want" || held["wanted_xid"] != float64(wanted) || !cycleTurn {
		t.Errorf("control: after the wanted rebuild began the due cycle's hold is %v and cycle_turn is %t, want the want %d and true", held, cycleTurn, wanted)
	}
}
