package indexupkeep

import (
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// givingStore opens a second store over h's database, as a server opens its own, with a give-way
// that tells gave of each maintenance backend its lock watch signals.
func (h *harness) givingStore(gave func(pgmigrate.GaveWay)) *store.Store {
	h.t.Helper()
	giving, err := store.Open(h.ctx, h.db.Pool.Config().ConnString(), store.WithGiveWay(pgmigrate.GiveWay{
		Namespace: KeyNamespace, Key: 0, ApplicationPrefix: store.MaintenanceApplicationPrefix, Gave: gave,
	}))
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() {
		testwait.Returns(h.t, "every connection of the giving store's pool to come back, so the pool closes", giving.Pool.Close)
	})
	return giving
}

// dropGivingWay drops public.<index> concurrently through giving's index-build lock discipline, its
// lock waits bounded at 5 s so its watch reads every 200 ms, on a connection of giving's pool, and
// answers the channel the drop's error comes on.
func (h *harness) dropGivingWay(giving *store.Store, index string) <-chan error {
	h.t.Helper()
	pooled, err := giving.Pool.Acquire(h.ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	locking := giving.IndexBuildLocking()
	locking.IndexBuildTimeout = 5 * time.Second
	done := make(chan error, 1)
	go func() {
		defer pooled.Release()
		done <- locking.ExecIndexDrop(h.ctx, pooled.Conn(), pgmigrate.IndexDrop{Name: "drop " + index, Schema: "public", Index: index}, nil)
	}()
	return done
}

// TestAGiveWayIsRecordedAsWhatHeldTheCycle (cf-rebuild g, n): while a rebuild runs, a concurrent drop
// of another index of its table, run by a store whose give-way a GiveWays bound to it hears, cancels
// the rebuild's backend; the GiveWays logs the give-way, naming the backend, the rebuild, its table
// and the drop it gave way to, and the record keeps the give-way as what held the cycle, over the
// cancel the rebuild's own end reads. The drop finishes, and the next overdue warning names the
// give-way.
func TestAGiveWayIsRecordedAsWhatHeldTheCycle(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	h.upkeep = h.buildWith(Config{Tables: named(t, "public.gw"), CycleDeadline: time.Millisecond})
	h.graphTable("gw", true, "a")
	h.exec(`create index gw_extra on gw (kind)`)
	release := h.writer("gw")
	h.pass()
	pid := h.waiting(store.MaintenanceReindexApplication)

	ways := &GiveWays{logger: slog.New(slog.NewTextHandler(h.logs, nil))}
	giving := h.givingStore(ways.Gave)
	ways.Bind(giving)
	dropped := h.dropGivingWay(giving, "gw_extra")
	h.idle(h.upkeep)
	release()
	if err := testwait.Receive(t, "the drop's end", dropped); err != nil {
		t.Fatalf("the drop beside the rebuild ended with %v, want it done", err)
	}

	gave := h.lines(LineGaveWay)
	if len(gave) != 1 {
		t.Fatalf("the give-way lines are %q, want one", gave)
	}
	for key, want := range map[string]string{"pid": strconv.FormatUint(uint64(pid), 10), "application": store.MaintenanceReindexApplication,
		"statement": string(StatementRebuild), "table": "public.gw", "to": "drop gw_extra"} {
		if got := h.field(gave[0], key); got != want {
			t.Errorf("the give-way's %s is %q, want %q: %s", key, got, want, gave[0])
		}
	}
	h.field(gave[0], "backend_start")
	h.field(gave[0], "lock")
	ended := h.linesWhere(LineRebuild, "index", "public.gw_a")
	if len(ended) != 1 || h.field(ended[0], "outcome") != string(OutcomeCancelled) {
		t.Fatalf("the rebuild ended %q, want cancelled", ended)
	}
	held := h.held("gw")
	if held["reason"] != "give_way" || held["to"] != "drop gw_extra" {
		t.Fatalf("the record keeps %v as what held the cycle, want the give-way to drop gw_extra", held)
	}
	h.passAndSettle()
	overdue := h.line(LineOverdue)
	if h.field(overdue, "held") != "give_way" || !strings.Contains(h.field(overdue, "held_reading"), "drop gw_extra") {
		t.Errorf("the overdue line reads %q, want the give-way as what held the cycle", overdue)
	}
}
