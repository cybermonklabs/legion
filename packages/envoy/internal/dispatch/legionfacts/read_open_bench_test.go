package legionfacts

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
)

const (
	benchmarkedRows     = 13000
	benchmarkedOpenRows = benchmarkedRows / 5
)

func BenchmarkReadOpenAtInfrasSize(b *testing.B) {
	ctx := b.Context()
	pool := storetest.Open(b).Pool
	if _, err := pool.Exec(ctx, `
		insert into issue_facts (project_key, issue_key, opened_at, closed_at, hours_by_phase, work_hours,
		                         review_rounds, root_key, tree_depth, slot_hours, waiting_reason,
		                         work_first_at, work_last_at, updated_at, as_of, growth)
		select 'INFRA', 'INFRA-' || n, $1::timestamptz - make_interval(hours => 48 + n % 500),
		       case when n % 5 <> 0 then $1::timestamptz - make_interval(hours => n % 400) end,
		       case when n % 5 = 0
		            then jsonb_build_object('queue', 1.5 + (n % 37) * 0.7311, 'design', 2.25 + (n % 37) * 0.7311,
		                                    'implementing', 3.5 + (n % 37) * 0.7311, 'reviewing', 1.25 + (n % 37) * 0.7311)
		            else jsonb_build_object('queue', 1.5 + (n % 37) * 0.7311, 'design', 2.25 + (n % 37) * 0.7311,
		                                    'implementing', 3.5 + (n % 37) * 0.7311, 'reviewing', 1.25 + (n % 37) * 0.7311,
		                                    'testing', 0.75 + (n % 37) * 0.7311, 'merging', 0.5 + (n % 37) * 0.7311) end,
		       8.5 + (n % 37) * 0.7311, n % 3, 'INFRA-' || (n - n % 5), least(n % 5, 2), 6 + (n % 37) * 0.7311,
		       case when n % 20 = 0 then 'waiting for a slot' end,
		       $1::timestamptz - make_interval(hours => 47 + n % 500), $1::timestamptz - make_interval(hours => n % 400),
		       $1::timestamptz - make_interval(secs => n), $1::timestamptz,
		       case when n % 5 = 0
		            then '{"work_hours": 1, "slot_hours": 1, "work_last_at": 1, "phase_hours.implementing": 1}'::jsonb
		            else '{}'::jsonb end
		from generate_series(1, $2::int) as n
	`, time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC), benchmarkedRows); err != nil {
		b.Fatalf("seed the stored rows: %v", err)
	}
	if err := testdb.ExecSetupMaintenance(ctx, pool, `analyze issue_facts`); err != nil {
		b.Fatalf("analyze issue_facts: %v", err)
	}
	at := time.Date(2026, 11, 27, 12, 30, 0, 0, time.UTC)
	var growing time.Duration
	for b.Loop() {
		rows, grew, err := ReadOpen(ctx, pool, "INFRA", at)
		if err != nil {
			b.Fatalf("ReadOpen: %v", err)
		}
		if len(rows) != benchmarkedOpenRows {
			b.Fatalf("ReadOpen answered %d rows, want the %d open rows", len(rows), benchmarkedOpenRows)
		}
		growing += grew
	}
	b.ReportMetric(float64(growing.Nanoseconds())/float64(b.N), "grow-ns/op")
}
