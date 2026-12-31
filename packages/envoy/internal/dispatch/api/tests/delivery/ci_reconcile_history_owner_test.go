//go:build testhooks

package delivery_test

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestARequestReadsTheCIReconcileHistoryFromTablesClosedToIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	live := apitest.SeedServerProcess(t, database, 0)
	ended := apitest.EndedCIPass(t, database, live, 6*time.Hour, "complete")
	abandoned := apitest.OpenCIPass(t, database, apitest.SeedServerProcess(t, database, 2*time.Hour), 3*time.Minute)
	running := apitest.OpenCIPass(t, database, live, time.Minute)
	testserver.HoldCIReconcileLease(t, database)
	apitest.SeedExec(t, database, "close the passes and the processes to requests", `
		alter table ci_reconcile_passes enable row level security;
		alter table server_processes enable row level security`)
	requests, err := store.OpenRequestPoolForTest(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: "alice", Open: true})
	var visible int
	if err := requests.QueryRow(ctx, `select (select count(*) from ci_reconcile_passes) + (select count(*) from server_processes)`).Scan(&visible); err != nil || visible != 0 {
		t.Fatalf("a request reads %d passes and processes itself: %v, want none", visible, err)
	}
	want := []core.PassRecord{{ID: running, State: "running"}, {ID: abandoned, State: "ended_without_completing"}, {ID: ended, State: "complete"}}
	for name, read := range map[string]func(context.Context) ([]core.PassRecord, error){
		"the last day": func(ctx context.Context) ([]core.PassRecord, error) {
			return delivery.RecentCIPassesForTest(ctx, requests, time.Hour)
		},
		"a given window": func(ctx context.Context) ([]core.PassRecord, error) {
			return delivery.CiPassesWithinForTest(ctx, requests, time.Hour, nil, nil)
		},
	} {
		passes, err := read(ctx)
		if err != nil || len(passes) != len(want) {
			t.Errorf("%s holds %d passes: %v, want %d", name, len(passes), err, len(want))
			continue
		}
		for i, pass := range passes {
			if pass.ID != want[i].ID || pass.State != want[i].State || (pass.Counts != nil) != (pass.ID == ended) {
				t.Errorf("%s holds pass %+v at place %d, want %d in state %s", name, pass, i, want[i].ID, want[i].State)
			}
		}
	}
}
