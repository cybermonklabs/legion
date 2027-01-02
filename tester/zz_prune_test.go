package processes

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/processes/processestest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type ztAnswer struct {
	pruned int64
	err    error
}

func TestZTAReadmissionAndAPruneAtOneTime(t *testing.T) {
	for name, pruneBy := range map[string]func(context.Context, store.Queryer) (int64, error){
		"this build's prune": prune,
		"v69.0.0's prune": func(ctx context.Context, q store.Queryer) (n int64, err error) {
			err = q.QueryRow(ctx, olderPrune, PruneAge.Seconds()).Scan(&n)
			return n, err
		},
	} {
		for _, admissionFirst := range []bool{true, false} {
			order := "prune first"
			if admissionFirst {
				order = "admission first"
			}
			t.Run(name+", "+order, func(t *testing.T) {
				ctx := context.Background()
				database := storetest.Open(t)
				instance := instanceHolding(t, "mine", "K0", clocktest.New(time.Now()))
				instance.DashboardBuild = ""
				mine, err := Register(ctx, database.Pool, instance, nil)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = mine.Deregister(context.Background()) })
				processestest.AgeHeartbeat(t, database, mine.ID, PruneAge+time.Second)
				held, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = held.Rollback(ctx) }()
				answered := make(chan ztAnswer, 1)
				var pid uint32
				if admissionFirst {
					if err := LockRegistry(ctx, held); err != nil {
						t.Fatal(err)
					}
					if refusal, err := admit(ctx, held, mine.ID, mine.instance); refusal != nil || err != nil {
						t.Fatalf("admit: %v %v", refusal, err)
					}
					conn, err := database.Pool.Acquire(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer conn.Release()
					pid = conn.Conn().PgConn().PID()
					go func() { n, err := pruneBy(ctx, conn); answered <- ztAnswer{n, err} }()
				} else {
					if n, err := pruneBy(ctx, held); n != 1 || err != nil {
						t.Fatalf("the held prune removed %d, %v", n, err)
					}
					if err := mine.pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
						t.Fatal(err)
					}
					go func() {
						refusal, err := mine.renew(ctx)
						if err == nil {
							err = refusal
						}
						answered <- ztAnswer{0, err}
					}()
				}
				if early, was := storetest.WaitForQueuedBehind(t, held, pid, answered); was {
					t.Fatalf("the second one did not wait: %+v", early)
				}
				if err := held.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				select {
				case got := <-answered:
					t.Logf("the second one answered %+v", got)
					if got.err != nil || got.pruned != 0 {
						t.Errorf("the second one answered %+v, want none pruned and no error", got)
					}
				case <-time.After(20 * time.Second):
					t.Fatal("the second one did not answer in 20 s")
				}
				requireFactTables(t, database.Pool, mine.ID, "after both", true, nil)
				var recording, upkeep int
				if err := database.Pool.QueryRow(ctx, `select (select count(*) from server_process_session_recording where instance = $1), (select count(*) from server_process_search_upkeep where instance = $1)`, mine.ID).Scan(&recording, &upkeep); err != nil || recording != 1 || upkeep != 1 {
					t.Errorf("after both: %d rows of the session recording and %d of the search upkeep, %v; want one of each", recording, upkeep, err)
				}
				live, err := Live(ctx, database.Pool)
				if err != nil || len(live) != 1 {
					t.Errorf("after both: %d live processes, %v", len(live), err)
				}
				requireNoOlderQuestionNamesAProcess(t, database, "after both")
			})
		}
	}
	_ = pgx.ErrNoRows
}
