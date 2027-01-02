package store

import (
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
)

const deliveryRelationshipsVersion = 20261229080701

// An installation that upgrades from before 20261229080701 copies the rows and drops their old tables in one run.
func TestAnUpgradeThatDropsTheOldDeliveryTablesKeepsTheirRows(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, migrationBefore(t, deliveryRelationshipsVersion))
	const queue = `[{"number": 8, "head": "h8", "group": "g8", "position": 2, "state": "QUEUED", "against_held": true},
		{"number": 7, "head": "h7", "group": "g7", "position": 1, "state": "AWAITING_CHECKS"}, {"position": 3, "state": "UNMERGEABLE"}]`
	execFixture(t, ctx, database, "the merge queue", `insert into merge_window_queues (repo, read_at, entries) values ('acme/queue', '2026-12-07T09:00:00Z', $1)`, queue)
	execFixture(t, ctx, database, "the queue read of the same moment", `insert into merge_bot_queue_reads (repo, read_at, groups) values ('acme/queue', '2026-12-07T09:00:00Z', '[]')`)
	execFixture(t, ctx, database, "the judgement", `insert into merge_bot_judgements (repo, judgement) values ('acme/queue', 11)`)
	execFixture(t, ctx, database, "the outcome claim", `insert into merge_bot_outcome_claims (repo, claimed_at) values ('acme/queue', '2026-12-07T09:01:00Z')`)
	execFixture(t, ctx, database, "the staging claim", `insert into merge_bot_staging_claims (repo, claimed_at, half_cursor_at, half_cursor_id, half_cursor_ordinal)
		values ('acme/queue', '2026-12-07T09:02:00Z', '2026-12-07T09:03:00Z', '00000000-0000-4000-8000-000000000010', 1)`)
	if err := database.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	for kept, row := range map[string]string{
		"queue": `from merge_bot_queue_reads where repo = 'acme/queue' and read_at = '2026-12-07T09:00:00Z' and entries = '` + queue + `'
			and groups = '[{"group_sha": "g8", "entries": [{"number": 8, "head": "h8", "position": 2}]},
				{"group_sha": "g7", "entries": [{"number": 7, "head": "h7", "position": 1}]}, {"entries": [{"position": 3}]}]'`,
		"judgement":     `from merge_bot_marks where repo = 'acme/queue' and kind = 'judgement' and judgement = 11`,
		"outcome claim": `from merge_bot_marks where repo = 'acme/queue' and kind = 'outcome' and claimed_at = '2026-12-07T09:01:00Z'`,
		"staging claim": `from merge_bot_marks where repo = 'acme/queue' and kind = 'staging' and claimed_at = '2026-12-07T09:02:00Z'
			and half_cursor_at = '2026-12-07T09:03:00Z' and half_cursor_id = '00000000-0000-4000-8000-000000000010' and half_cursor_ordinal = 1`,
	} {
		var stands bool
		if err := database.Pool.QueryRow(ctx, `select exists (select `+row+`)`).Scan(&stands); err != nil || !stands {
			t.Errorf("after the upgrade the %s stands in its new place: %t (%v)", kept, stands, err)
		}
	}
	if left := readText(t, database, `select coalesce(string_agg(name, ', '), '') from unnest('{merge_bot_judgements,merge_bot_outcome_claims,merge_bot_staging_claims,
		merge_bot_tree_claims,merge_window_queues,merge_bot_staging_prefixes,pull_request_texts}'::text[]) name where to_regclass('public.' || name) is not null`); left != "" {
		t.Errorf("after the upgrade these old tables stand: %s", left)
	}
}

func TestTheDeliveryRecordsWaitForPublicToLoseTheirTriggerFunctions(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, migrationBefore(t, deliveryRelationshipsVersion))
	execFixture(t, ctx, database, "give PUBLIC a function back", `grant execute on function public.delivery_runs_changed() to public`)
	err := database.MigrateThrough(ctx, deliveryRelationshipsVersion)
	if !ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState) || !strings.Contains(err.Error(), "PUBLIC may execute delivery_runs_changed(),") {
		t.Fatalf("the migration answers %v, want it refused for delivery_runs_changed alone", err)
	}
	execFixture(t, ctx, database, "take the function from PUBLIC", `revoke execute on function public.delivery_runs_changed() from public`)
	if err := database.MigrateThrough(ctx, deliveryRelationshipsVersion); err != nil {
		t.Errorf("the migration once PUBLIC has none of the functions: %v", err)
	}
}
