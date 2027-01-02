package refs

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// TestTheStatesOfAnOwnersBlocksReadNoOtherOwnersWindows plans the read of the block states on a table
// of 2,000 owners without statistics, where a list of kinds other than the index's own makes the
// planner choose embeddings_kind_project.
func TestTheStatesOfAnOwnersBlocksReadNoOtherOwnersWindows(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `alter table embeddings set (autovacuum_enabled = false)`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into embeddings (kind, id, text_snapshot, content_hash)
		select kind, 'owner' || owner || '#s' || n, 'window text', 'hash'
		from unnest(array['document_block', 'comment_block', 'ask_part']) kind, generate_series(1, 2000) owner, generate_series(1, 5) n
	`); err != nil {
		t.Fatalf("write the owners' windows: %v", err)
	}
	for _, mode := range []string{"force_generic_plan", "force_custom_plan"} {
		plan := json.RawMessage(explaintest.ExplainAfter(t, ctx, database.Pool, nil,
			explaintest.Statement{SQL: blockEmbeddingStatesStatement, Args: []any{DocumentWindowKind, "owner7"}}, mode, "json"))
		explaintest.NewIndexKeys(database.Pool).RequireIndexKeyed(t, plan, "embeddings_window_owner", "the read of the block states ("+mode+")", explaintest.CondRequired)
		if unkeyed := explaintest.ScansWithoutIndexCondOf(t, plan, "embeddings"); len(unkeyed) != 0 {
			t.Errorf("%s: the read of the block states reads embeddings by no key: %v\n%s", mode, unkeyed, plan)
		}
	}
}
