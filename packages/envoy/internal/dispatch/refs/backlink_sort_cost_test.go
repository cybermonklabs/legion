package refs

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A count's tuple-history sort fits in the issue read's work_mem on a large target. The 4 MB
// control must spill so this check cannot pass when its fixture or plan has stopped exercising it.
func TestIssueCountSortFitsItsWorkMemory(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into graph_tuples (from_kind,from_id,kind,to_kind,to_id,at,who,source_event,asserted)
		select 'block','SORT-2/doc-'||(n/2)::text||'#b1',
		       'mentions','issue','SORT-1',now(),'{"kind":"user","id":"alice"}',0,true
		from generate_series(1,50000) n`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `analyze graph_tuples`); err != nil {
		t.Fatal(err)
	}
	statement, args, err := backlinkCountStatement(ctx, model.Actor{}, "issue", []string{"SORT-1"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for _, row := range []struct {
		setting string
		spill   bool
	}{
		{setting: "4MB", spill: true},
		{setting: "8MB"},
	} {
		if _, err := tx.Exec(ctx, `select set_config('work_mem', $1, true)`, row.setting); err != nil {
			t.Fatal(err)
		}
		var raw []byte
		if err := tx.QueryRow(ctx, `explain (analyze, buffers, format json) `+statement, args...).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var plans []struct {
			Plan struct {
				Read    float64 `json:"Temp Read Blocks"`
				Written float64 `json:"Temp Written Blocks"`
			} `json:"Plan"`
		}
		if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
			t.Fatalf("decode %s plan: %v", row.setting, err)
		}
		read, written := plans[0].Plan.Read, plans[0].Plan.Written
		t.Logf("work_mem=%s: %.0f temp blocks read, %.0f written", row.setting, read, written)
		if spilled := read+written > 0; spilled != row.spill {
			t.Errorf("work_mem=%s spilled=%v, want %v", row.setting, spilled, row.spill)
		}
	}
}
