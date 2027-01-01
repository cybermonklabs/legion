//go:build testhooks

package rest_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestAKeyedCommitCostsTheSameWhileAnotherSessionHoldsFiveThousandLocks(t *testing.T) {
	if os.Getenv("DISPATCH_MARK_COST_MEASURE") != "1" {
		t.Skip("set DISPATCH_MARK_COST_MEASURE=1 to measure what a keyed commit costs")
	}
	storetest.WithoutWriteOracle(t)
	const locks, samples, blockSize = 5000, 200, 20
	ctx := t.Context()
	database := storetest.Open(t)
	holder, err := database.Pool.Dedicated(ctx, "mark cost lock holder")
	if err != nil {
		t.Fatalf("open the lock holder's session: %v", err)
	}
	defer holder.Close(context.Background())

	sent := &storetest.SentStatements{}
	var elapsed time.Duration
	rig := testserver.NewWritingRigWith(t, testserver.TestServerOptions{Store: storetest.SentStore(t, database, sent)},
		func(run int32, w http.ResponseWriter, r *http.Request, write testserver.RigWrite) {
			var start time.Time
			err := write(r.Context(), func() { start = time.Now() })
			elapsed = time.Since(start)
			if err != nil {
				t.Errorf("commit keyed write %d: %v", run, err)
			}
			testserver.AnswerRun(run, w, r)
		})

	heldTimes := make([]time.Duration, 0, samples)
	noneTimes := make([]time.Duration, 0, samples)
	for block := range 2 * samples / blockSize {
		times, wantLocks := &noneTimes, 0
		if block%2 == 0 {
			if _, err := holder.Exec(ctx, `select pg_advisory_lock(i) from generate_series(1, $1) as locks(i)`, locks); err != nil {
				t.Fatalf("take %d advisory locks: %v", locks, err)
			}
			times, wantLocks = &heldTimes, locks
		} else if _, err := holder.Exec(ctx, `select pg_advisory_unlock_all()`); err != nil {
			t.Fatalf("release the advisory locks: %v", err)
		}
		var count int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from pg_locks where pid = $1 and locktype = 'advisory' and granted
		`, holder.PgConn().PID()).Scan(&count); err != nil {
			t.Fatalf("count the holder's advisory locks: %v", err)
		}
		if count != wantLocks {
			t.Fatalf("block %d: the holder has %d advisory locks, want %d", block, count, wantLocks)
		}
		for i := range blockSize {
			key := fmt.Sprintf("mark-cost-%d", block*blockSize+i)
			if response := rig.Send(t, "a", nil, "alice", key); response.Code != http.StatusCreated || apitest.Replayed(response) {
				t.Fatalf("key %s: status=%d replayed=%v body=%s, want a new 201", key, response.Code, apitest.Replayed(response), response.Body.String())
			}
			*times = append(*times, elapsed)
		}
	}

	if blind := sent.Blind(); len(blind) != 0 {
		t.Fatalf("could not record all statements: %v", blind)
	}
	lockReads := commitLockReads(t, sent.RoundTrips(), 2*samples)
	ms := func(duration time.Duration) float64 { return float64(duration) / float64(time.Millisecond) }
	held, none := medianOf(heldTimes), medianOf(noneTimes)
	delta := held - none
	fmt.Printf("mark cost: held median=%.3f ms none median=%.3f ms delta=%.3f ms pg_locks statements=%d\n", ms(held), ms(none), ms(delta), lockReads)
	if lockReads != 0 {
		t.Errorf("the timed commits sent %d statements that read pg_locks, want 0", lockReads)
	}
	if delta > 500*time.Microsecond {
		t.Errorf("%d locks of another session added %.3f ms to the median commit, want at most 0.500 ms", locks, ms(delta))
	}
}

func commitLockReads(t *testing.T, trips []storetest.RoundTrip, wantCommits int) int {
	t.Helper()
	inCommit := map[int]bool{}
	commits, reads := 0, 0
	for _, trip := range trips {
		for _, statement := range trip.Statements {
			sql := strings.TrimSpace(statement.SQL)
			open := inCommit[trip.Connection]
			switch {
			case strings.HasPrefix(sql, "insert into keyed_rig_writes "):
				if open {
					t.Fatal("the recorder saw a second insert of the rig on one connection before its COMMIT")
				}
				inCommit[trip.Connection] = true
			case open && strings.EqualFold(sql, "commit"):
				commits++
				delete(inCommit, trip.Connection)
			case open && apitest.NamesPGLocks.MatchString(sql):
				reads++
			}
		}
	}
	if len(inCommit) != 0 || commits != wantCommits {
		t.Fatalf("the recorder saw %d timed commits, want %d (unfinished on %d connections)", commits, wantCommits, len(inCommit))
	}
	return reads
}

func medianOf(times []time.Duration) time.Duration {
	slices.Sort(times)
	mid := len(times) / 2
	return (times[mid-1] + times[mid]) / 2
}
