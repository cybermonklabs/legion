package store

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const olderUpkeepGoneMigration = 20270101203006

const (
	olderUpkeepSwitchRelease  = "legion-envoy-v91.0.0"
	olderUpkeepRemovalRelease = "legion-envoy-v102.3.0"
)

var (
	olderUpkeepTables = []string{
		"search_coverage_counts", "search_coverage_deltas", "search_coverage_issues", "embedding_issue_sources",
	}
	olderUpkeepFunctions = []string{
		"embeddings_enqueue_issue", "embeddings_enqueue_issue_spec", "embeddings_enqueue", "embeddings_enqueue_window",
		"search_coverage_issues_refresh", "search_coverage_artifacts_refresh", "search_coverage_artifact_versions_refresh",
		"search_coverage_count_rows", "search_coverage_count_embeddings", "search_coverage_truncated",
		"search_coverage_issue_classes", "search_coverage_issue_refresh", "search_coverage_issue_inputs", "search_upkeep_off",
		"search_coverage_issues_row_security_stamp", "embedding_issue_sources_row_security_stamp",
	}
	olderUpkeepColumns = []string{"next_attempt_at", "attempt_count", "confirmed_failures", "dead", "dead_model"}

	searchUpkeepInputs = []string{
		"issues", "artifacts", "artifact_versions", "embeddings", "components", "check_results", "handoffs", "embedding_queue",
	}
)

const olderUpkeepStandingSQL = `select 'table ' || relname from pg_catalog.pg_class
		where relnamespace = 'public'::regnamespace and relname = any($1::text[])
	union all
	select 'column embeddings.' || attname from pg_catalog.pg_attribute
		where attrelid = to_regclass('public.embeddings') and attname = any($2::text[]) and not attisdropped
	union all
	select distinct 'function ' || proname from pg_catalog.pg_proc
		where pronamespace = 'public'::regnamespace and proname = any($3::text[])
	order by 1`

func refuseOlderUpkeep(ctx context.Context, tx pgx.Tx, migrations []pgmigrate.Migration, recorded map[int]bool, selected func(int) bool) error {
	if len(recorded) == 0 || recorded[olderUpkeepGoneMigration] || !selected(olderUpkeepGoneMigration) ||
		!slices.ContainsFunc(migrations, func(m pgmigrate.Migration) bool { return m.Version == olderUpkeepGoneMigration }) {
		return nil
	}
	rows, err := tx.Query(ctx, olderUpkeepStandingSQL, olderUpkeepTables, olderUpkeepColumns, olderUpkeepFunctions)
	if err != nil {
		return fmt.Errorf("read what stands of the older search upkeep: %w", err)
	}
	standing, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read what stands of the older search upkeep: %w", err)
	}
	if len(standing) == 0 {
		return nil
	}
	filled, err := firstFilledTable(ctx, tx, searchUpkeepInputs)
	if err != nil || filled == "" {
		return err
	}
	return fmt.Errorf("migrations refused, none applied: the database holds content (table %s) and still has %d objects of the older search upkeep (the first is the %s), which this build neither reads nor removes: first take the steps of \"To upgrade an existing database\" in the guide Running Dispatch. Where \"select activated_at from search_upkeep_state\" answers no time, begin with step 5, which runs %s. Otherwise begin with step 6, which runs %s until both of its queries answer true. Then start this build",
		filled, len(standing), standing[0], olderUpkeepSwitchRelease, olderUpkeepRemovalRelease)
}

func firstFilledTable(ctx context.Context, tx pgx.Tx, tables []string) (string, error) {
	rows, err := tx.Query(ctx, `select name from unnest($1::text[]) with ordinality t(name, n)
		where to_regclass('public.' || name) is not null order by n`, tables)
	if err != nil {
		return "", fmt.Errorf("read which tables of search upkeep stand: %w", err)
	}
	standing, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return "", fmt.Errorf("read which tables of search upkeep stand: %w", err)
	}
	for _, name := range standing {
		var filled bool
		if err := tx.QueryRow(ctx, "select exists (select from "+pgx.Identifier{"public", name}.Sanitize()+")").Scan(&filled); err != nil {
			return "", fmt.Errorf("read whether %s holds a row: %w", name, err)
		}
		if filled {
			return name, nil
		}
	}
	return "", nil
}
