package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const firstCountGate = 1

// heldFirstCount runs the server's search upkeep on the database, each first count of which waits
// at its first statement for the lock that this holds.
type heldFirstCount struct {
	t        *testing.T
	database *store.Store
	gate     *pgx.Conn
}

func holdFirstCount(t *testing.T, database *store.Store) *heldFirstCount {
	t.Helper()
	ctx := testwait.Context(t)
	gate, err := pgx.Connect(ctx, database.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = gate.Close(context.Background()) })
	for _, statement := range []string{
		fmt.Sprintf(`create function hold_first_count() returns trigger language plpgsql as $$
			begin perform pg_advisory_xact_lock(%d); return null; end $$`, firstCountGate),
		`create trigger hold_first_count before delete on search_upkeep_issues
			for each statement execute function hold_first_count()`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := gate.Exec(ctx, `select pg_advisory_lock($1)`, firstCountGate); err != nil {
		t.Fatal(err)
	}
	leases := storetest.RawLeases(t, database.Pool)
	running, stop := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		upkeep.Run(running, upkeep.Config{Leases: leases, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	}()
	t.Cleanup(func() {
		stop()
		testwait.Receive(t, "the search upkeep to stop", stopped)
	})
	return &heldFirstCount{t: t, database: database, gate: gate}
}

// next waits for the count after the last one cut, and answers the session that runs it.
func (h *heldFirstCount) next() int32 {
	h.t.Helper()
	return testwait.Until(h.t, "the next first count to wait at its first statement", func() (int32, bool) {
		var pid int32
		if err := h.gate.QueryRow(h.t.Context(), `select coalesce(max(pid), 0) from pg_locks
			where locktype = 'advisory' and objid = $1 and not granted
				and database = (select oid from pg_database where datname = current_database())`, firstCountGate).Scan(&pid); err != nil {
			h.t.Fatal(err)
		}
		return pid, pid != 0
	})
}

// cancel ends the running count's statement, as its time limit does.
func (h *heldFirstCount) cancel() {
	h.t.Helper()
	pid := h.next()
	virtual := func() (id string) {
		if err := h.gate.QueryRow(h.t.Context(), sqlUpkeepCounting).Scan(&id); err != nil {
			h.t.Fatal(err)
		}
		return id
	}
	before := virtual()
	if _, err := h.gate.Exec(h.t.Context(), `select pg_cancel_backend($1)`, pid); err != nil {
		h.t.Fatal(err)
	}
	testwait.Until(h.t, "the cut count's transaction to end", func() (string, bool) { now := virtual(); return now, now != before })
}

func (h *heldFirstCount) release() {
	h.t.Helper()
	if _, err := h.gate.Exec(h.t.Context(), `select pg_advisory_unlock($1)`, firstCountGate); err != nil {
		h.t.Fatal(err)
	}
	testwait.Until(h.t, "the first count to end", func() (bool, bool) { on := h.counted(); return on, on })
}

func (h *heldFirstCount) counted() (on bool) {
	h.t.Helper()
	if err := h.gate.QueryRow(h.t.Context(), `select marking and activated_at is not null from search_upkeep_state`).Scan(&on); err != nil {
		h.t.Fatal(err)
	}
	return on
}

func loggedUpkeepCount(t *testing.T, logged string) upkeepCount {
	t.Helper()
	_, record, found := strings.Cut(logged, upkeepCountLine)
	if !found {
		t.Fatalf("the log holds no record of the first count:\n%s", logged)
	}
	record, _, _ = strings.Cut(record, "\n")
	var count upkeepCount
	if err := json.Unmarshal([]byte(record), &count); err != nil {
		t.Fatalf("%s: %v", record, err)
	}
	return count
}

// A server counts each window and issue once before it embeds, and starts a cut count again from
// its beginning. Before a database is saved, seed-finish waits until that count has ended, records
// each start it saw and the end, and stops after the second start without an end.
func TestSeedFinishWaitsForTheFirstCountOfTheSearchUpkeep(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		cuts    int
		starts  int
		refusal string
	}{
		{name: "ends at its first start", starts: 1},
		{name: "cut once", cuts: 1, starts: 2},
		{name: "cut twice", cuts: 2, starts: 2, refusal: "search_upkeep: the first count started 2 times and none of them ended"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			held := holdFirstCount(t, database)
			if held.counted() {
				t.Fatal("UNKNOWN: the database reads counted before any count ended")
			}
			if err := requireUpkeepCounted(t.Context(), database.Pool); err == nil || !strings.Contains(err.Error(), "search_upkeep") {
				t.Errorf("a database whose first count has not ended was taken for a run: %v", err)
			}
			var logged logtest.Buffer
			f, clock := fakeFinisher(time.Hour, &logged)
			f.only = seedFinishUpkeep
			held.next()
			polls, cuts := 0, 0
			f.sleep = func(_ context.Context, d time.Duration) bool {
				*clock = clock.Add(d)
				polls++
				if polls > 2*(c.cuts+2) {
					t.Fatalf("seed-finish still waits after %d polls:\n%s", polls, logged.String())
				}
				if cuts < c.cuts {
					cuts++
					held.cancel()
					if cuts < c.cuts || c.refusal == "" {
						held.next()
					}
					return true
				}
				held.release()
				return true
			}
			err := f.finish(t.Context(), database.Pool)
			count := loggedUpkeepCount(t, logged.String())
			if count.ActiveAtFirstRead || count.CountsStarted < c.starts || len(count.Starts) != count.CountsStarted {
				t.Errorf("the record %+v, want %d starts, each with its time, on a database not counted at the first read", count, c.starts)
			}
			if c.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), c.refusal) || count.ActivatedAt != nil {
					t.Fatalf("seed-finish ended with %v and the record %+v, want it stopped with %q", err, count, c.refusal)
				}
				return
			}
			if err != nil || count.ActivatedAt == nil || count.CountsStarted != c.starts || !held.counted() {
				t.Fatalf("seed-finish ended with %v and the record %+v, want it to end with the count", err, count)
			}
			if err := requireUpkeepCounted(t.Context(), database.Pool); err != nil {
				t.Errorf("a counted database was refused for a run: %v", err)
			}
			var relogged logtest.Buffer
			f.lg = log.New(&relogged, "", 0)
			if err := f.finish(t.Context(), database.Pool); err != nil {
				t.Fatal(err)
			}
			if again := loggedUpkeepCount(t, relogged.String()); !again.ActiveAtFirstRead || again.CountsStarted != 0 {
				t.Errorf("the record of a wait on a counted database is %+v, want it active at the first read with no start seen", again)
			}
		})
	}
}

// A build older than the search upkeep makes no first count, so there is none to wait for.
func TestSeedFinishOnlyTheFirstCountPassesABuildWithoutIt(t *testing.T) {
	t.Parallel()
	f, _ := fakeFinisher(10*time.Second, &logtest.Buffer{})
	f.only = seedFinishUpkeep
	db := &fakeSeedDB{}
	if err := f.finish(t.Context(), db); err != nil || len(db.ran) != 1 || !strings.HasPrefix(db.ran[0], "select to_regclass(") {
		t.Errorf("seed-finish ended with %v after %q, want it to end at the table check", err, db.ran)
	}
}
