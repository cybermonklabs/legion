//go:build testhooks

package routes_test

import (
	"context"
	"flag"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

var requestKeysSweepOff = flag.Bool("request-keys-sweep-off", false,
	"run no maintenance pass in TestAMaintenancePassKeepsOnlyTheRequestKeysInTheirWindow, which the test must fail")

// A maintenance pass leaves request_keys and request_key_steps the rows of the keys younger than
// contracts.IdempotencyKeyTTL, however many batches the older ones fill, which is what bounds the two
// tables. A kept key then answers a repeat with its first answer, and a deleted key runs again, both
// here and on a restore.
func TestAMaintenancePassKeepsOnlyTheRequestKeysInTheirWindow(t *testing.T) {
	t.Parallel()
	rig := testserver.NewKeyedRig(t, testserver.AnswerRun)
	kept, first := []string{"kept-1", "kept-2"}, map[string]string{}
	for _, key := range append([]string{"gone"}, kept...) {
		response := rig.Send(t, "a", nil, "alice", key)
		if response.Code != http.StatusCreated || apitest.Replayed(response) {
			t.Fatalf("the first request under %s: status=%d replayed=%v, want a run of its own", key, response.Code, apitest.Replayed(response))
		}
		first[key] = response.Body.String()
	}
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := rig.Database.Pool.Exec(context.Background(), statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	exec(apitest.SeedExpiredSweepKeys, core.MaintenanceSweepBatchForTest+1)
	exec(`insert into request_key_steps (login, idempotency_key, entry) select login, idempotency_key, '{}' from request_keys`)
	exec(`update request_keys
		set created_at = now() - make_interval(hours => case when idempotency_key = any($1) then 23 else 25 end)`, kept)

	if !*requestKeysSweepOff {
		testserver.OneTickOfMaintenance(t, clocktest.New(time.Now()), rig.Database.Pool, apitest.SweepLeases(t, rig.Database))
	}
	for _, table := range []string{"request_keys", "request_key_steps"} {
		rows, err := rig.Database.Pool.Query(context.Background(), `select idempotency_key from `+table+` order by idempotency_key`)
		if err != nil {
			t.Fatalf("read %s: %v", table, err)
		}
		left, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the keys of %s: %v", table, err)
		}
		if !slices.Equal(left, kept) {
			t.Errorf("after a maintenance pass %s holds %d rows, want one for each of %v, the keys of 23 hours, and none of 25 hours", table, len(left), kept)
		}
	}
	if t.Failed() {
		return
	}

	restored := testserver.NewKeyedRigWith(t, testserver.TestServerOptions{Store: storetest.Restore(t, rig.Database)}, apitest.KeyedRigPattern, testserver.AnswerRun)
	restored.Runs.Store(rig.Runs.Load())
	for _, side := range []struct {
		name string
		rig  *testserver.KeyedRig
	}{{"the database", rig}, {"its restore", restored}} {
		runs := side.rig.Runs.Load()
		for _, key := range kept {
			again := side.rig.Send(t, "a", nil, "alice", key)
			if again.Code != http.StatusCreated || !apitest.Replayed(again) || again.Body.String() != first[key] {
				t.Errorf("%s: a repeat under %s: status=%d replayed=%v body=%s, want its first answer %s",
					side.name, key, again.Code, apitest.Replayed(again), again.Body.String(), first[key])
			}
		}
		if after := side.rig.Runs.Load(); after != runs {
			t.Errorf("%s: repeats under %v ran the request %d times, want none", side.name, kept, after-runs)
		}
		again := side.rig.Send(t, "a", nil, "alice", "gone")
		if after := side.rig.Runs.Load(); again.Code != http.StatusCreated || apitest.Replayed(again) || after != runs+1 {
			t.Errorf("%s: a repeat under the deleted key: status=%d replayed=%v runs=%d, want one new run",
				side.name, again.Code, apitest.Replayed(again), after-runs)
		}
	}
}
