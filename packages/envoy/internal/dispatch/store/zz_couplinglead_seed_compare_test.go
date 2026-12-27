package store

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Scratch measurement, not for merging: seed the real set and log each table's row count and
// every value of the columns whose applyOrderSeedValues entries #13820 deletes.
var zzCouplingLeadDerivedKeys = []string{
	"artifact_reviews.state",
	"block_grammar_owed.kind",
	"check_results.verdict",
	"check_run_verdicts.conclusion",
	"check_states.state",
	"ci_loss_recovery.phase",
	"comment_deliveries.delivery",
	"comment_mentions.delivery",
	"core_outage_effects.operation",
	"delivery_intents.post_kind",
	"delivery_intents.reason",
	"delivery_intents.state",
	"delivery_runs.kind",
	"embedding_window_states.kind",
	"embeddings.kind",
	"embeddings_write_counts.class",
	"going_plan_rows.state",
	"going_plans.state",
	"issue_components.mode",
	"issue_filings.class",
	"issue_links.kind",
	"kept_delivery_expiries.post_kind",
	"merge_bot_merges.action",
	"merge_bot_outcomes.kind",
	"merge_bot_queue_actions.action",
	"merge_window_label_writes.action",
	"merge_window_label_writes.outcome",
	"merge_window_verdicts.conclusion",
	"message_deliveries.delivery",
	"outbox_role_undelivered_notes.reason",
	"project_access.principal_kind",
	"project_privacy_preparations.state",
	"project_privacy_acks.held",
	"pull_request_heads.state",
	"pull_request_reads_owed.reason",
	"pull_request_reviews.state",
	"refs_decisions_forms_owed.kind",
	"refs_decisions_forms_seed_owed.kind",
	"refs_one_source_owed.kind",
	"refs_one_source_seed_owed.kind",
	"refs_result_forms_owed.kind",
	"refs_store_forms_owed.kind",
	"search_items.kind",
	"search_records.source",
	"search_records.status",
	"search_text_versions.kind",
	"search_text_versions_spec.spec_vector",
	"spec_check_results.verdict",
	"write_suggestions.role",
	"write_suggestions.source_kind",
}

func TestZZCouplingLeadSeedCompare(t *testing.T) {
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	conn, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if err := seedEveryTable(func(string, ...any) {})(ctx, conn); err != nil {
		t.Fatalf("seed: %v", err)
	}
	digests, tables, err := rowDigests(ctx, store.Pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		t.Logf("ZZROW %s %d", table, digests[table].rows)
	}
	for _, key := range zzCouplingLeadDerivedKeys {
		table, column, _ := strings.Cut(key, ".")
		var present bool
		if err := store.Pool.QueryRow(ctx, "select to_regclass($1) is not null", table).Scan(&present); err != nil {
			t.Fatal(err)
		}
		if !present {
			t.Logf("ZZVAL %s <table absent>", key)
			continue
		}
		var values []string
		if err := store.Pool.QueryRow(ctx, "select coalesce(array_agg(coalesce("+column+"::text, '<null>') order by 1), '{}') from "+table).Scan(&values); err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		t.Logf("ZZVAL %s %s", key, strings.Join(values, "|"))
	}
}
