package indexupkeep

import (
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// rebuildBackend is the backend, pid and backend_start, the record holds for public.<index>'s
// undecided rebuild.
func (h *harness) rebuildBackend(index string) (uint32, time.Time) {
	h.t.Helper()
	var pid uint32
	var start time.Time
	if err := h.db.Pool.QueryRow(h.ctx, `select rebuild_backend, rebuild_backend_start from index_upkeep
		where index_name = $1 and rebuild_started_at is not null`, "public."+index).Scan(&pid, &start); err != nil {
		h.t.Fatal(err)
	}
	return pid, start
}

// gone waits until no backend runs with pid and backendStart both: a closed connection's backend
// leaves pg_stat_activity in its own time, after its client has gone.
func (h *harness) gone(pid uint32, backendStart time.Time) {
	h.t.Helper()
	testwait.Until(h.t, "backend "+strconv.FormatUint(uint64(pid), 10)+" to exit", func() (struct{}, bool) {
		var alive bool
		if err := h.db.Pool.QueryRow(h.ctx, `select exists (select from pg_catalog.pg_stat_activity where pid = $1 and backend_start = $2)`,
			pid, backendStart).Scan(&alive); err != nil {
			h.t.Fatal(err)
		}
		return struct{}{}, !alive
	})
}

// endBeforeKeyCheck sets second's seam so that, once its next pass has read the record and the
// catalog, the writer release holds rolls back, the rebuild upkeep sent completes, its own process
// records its end and frees the key, and its backend exits; the pass then checks the key.
func (h *harness) endBeforeKeyCheck(second, upkeep *Upkeep, index string, release func()) {
	h.t.Helper()
	pid, start := h.rebuildBackend(index)
	second.beforeKeyCheck = func() {
		second.beforeKeyCheck = nil
		release()
		h.idle(upkeep)
		h.keyFree()
		h.gone(pid, start)
	}
}

// TestAStartEndedAfterThePassReadTheRecordIsNotDecidedAgain: a rebuild waits behind a writer while
// it holds the key; a second upkeep's pass reads the record and the catalog, and before that pass
// checks the key the writer rolls back, the rebuild completes, its own process records its end and
// frees the key, and its backend exits. The pass decides no start a second time from the record it
// read before: the rebuild logs one end line, its own.
func TestAStartEndedAfterThePassReadTheRecordIsNotDecidedAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	config := Config{Tables: named(t, "public.rr")}
	h.upkeep = h.buildWith(config)
	h.graphTable("rr", true, "a")
	release := h.writer("rr")
	defer release()
	h.pass()
	h.waiting(store.MaintenanceReindexApplication)
	second := h.buildWith(config)
	h.endBeforeKeyCheck(second, h.upkeep, "rr_a", release)
	h.passOf(second)
	h.idle(second)
	ended := h.linesWhere(LineRebuild, "index", "public.rr_a")
	if len(ended) != 1 || h.field(ended[0], "outcome") != string(OutcomeCompleted) {
		t.Errorf("the rebuild logged the ends %q, want one, completed, from its own process: a pass decided the start a second time "+
			"from the record it read before the start ended", ended)
	}
}

// TestAWantedRebuildEndedAfterThePassReadTheCatalogIsNotStartedAgain (cf-want): a wanted rebuild of a
// one-graph table with no cycle due waits behind a writer; a second upkeep's pass reads the record
// and the catalog, and before it checks the key the rebuild completes with a horizon above the
// want's transaction ID and its own process records the new index. That pass starts nothing, since
// the catalog it read names the index the rebuild replaced; the next pass reads both again and
// serves the want, and the graph is rebuilt once.
func TestAWantedRebuildEndedAfterThePassReadTheCatalogIsNotStartedAgain(t *testing.T) {
	// Not parallel: the want has priority only while no older transaction runs on the server.
	h := newHarness(t, Config{})
	config := Config{Tables: named(t, "public.rc")}
	h.upkeep = h.buildWith(config)
	h.graphTable("rc", false, "a")
	h.record()
	wanted := h.want("rc")
	release := h.writer("rc")
	defer release()
	h.noOlderTransaction(wanted)
	h.pass()
	h.waiting(store.MaintenanceReindexApplication)
	second := h.buildWith(config)
	h.endBeforeKeyCheck(second, h.upkeep, "rc_a", release)
	h.passOf(second)
	h.idle(second)
	if got := h.started(StatementRebuild); !slices.Equal(got, []string{"public.rc_a"}) {
		t.Fatalf("the pass that read the catalog before the wanted rebuild ended started the rebuilds %q, want the first alone: "+
			"it took the replaced index for one with no horizon and rebuilt the graph again", got)
	}
	h.passAndSettle()
	if got, rebuilt := h.wants("rc"), h.started(StatementRebuild); len(got) != 0 || !slices.Equal(rebuilt, []string{"public.rc_a"}) {
		t.Errorf("after the next pass the wants read %v and the rebuilds %q, want the want served by the one rebuild", got, rebuilt)
	}
}
