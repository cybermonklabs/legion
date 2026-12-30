package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// copyWaitingTextTriggers holds the trigger by which the server tells whether each text that waits in
// embedding_queue also waits in embeddings (search_upkeep_kept_triggers_stand). The copy empties that
// queue, so without the trigger it would lose those texts.
var copyWaitingTextTriggers = []string{"issues_embeddings_enqueue"}

// copyTriggerNameFailures names each table of copyQuietTables and each trigger of the copy's lists
// that the schema does not hold. The copy pauses by these names, and a pause by a name that a
// migration dropped or renamed pauses nothing and reports nothing: the trigger that took its place
// would write over the replicas' rows. A trigger that is there but disabled is no failure, since a
// resumed copy finds its own pauses. Some names may be absent, each on the schema of an older
// server: what keeps a table (KeptBy) that the schema lacks, the trigger of a table that has no order
// boundary (copyBoundaryTriggers), and the triggers of a step order (copyStepOrderTriggers), of a
// readiness (copyReadinessTriggers) and of a search upkeep (copyUpkeepTriggers,
// copyWaitingTextTriggers) that it does not keep.
func copyTriggerNameFailures(ctx context.Context, pool *store.Pool) ([]string, error) {
	meta, err := loadCopyTableMeta(ctx, pool)
	if err != nil {
		return nil, err
	}
	rows, err := pool.Query(ctx, `select distinct t.tgname::text from pg_trigger t join pg_class c on c.oid = t.tgrelid
		where c.relnamespace = 'public'::regnamespace and not t.tgisinternal`)
	if err != nil {
		return nil, fmt.Errorf("read the schema's triggers: %w", err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the schema's triggers: %w", err)
	}
	lists := map[string][]string{
		"copyTextVectors":            copyVectorTriggers(),
		"copyOwedTriggers":           copyOwedTriggers,
		"copyReviewPinTriggers":      copyReviewPinTriggers,
		"copyWrittenVersionTriggers": copyWrittenVersionTriggers,
	}
	for _, table := range copyBoundaryTables(meta) {
		if name, ok := copyBoundaryTriggers[table]; ok {
			lists["copyBoundaryTriggers"] = append(lists["copyBoundaryTriggers"], name)
		}
	}
	if meta["workflow_task_github_readiness_owed"] != nil {
		lists["copyReadinessTriggers"] = copyReadinessTriggers
	}
	if meta["workflow_step_order"] != nil {
		lists["copyStepOrderTriggers"] = copyStepOrderTriggers
	}
	if meta["search_upkeep_state"] != nil {
		lists["copyUpkeepTriggers"] = copyUpkeepTriggers
		lists["copyWaitingTextTriggers"] = copyWaitingTextTriggers
	}
	for table, names := range copyPausedTriggers {
		lists[fmt.Sprintf("copyPausedTriggers[%q]", table)] = names
	}
	for table, rule := range copyRules {
		if rule.KeptBy != "" && meta[table] != nil {
			lists[fmt.Sprintf("copyRules[%q].KeptBy", table)] = strings.Split(rule.KeptBy, ",")
		}
	}
	var failures []string
	for _, table := range copyQuietTables {
		if meta[table] == nil {
			failures = append(failures, fmt.Sprintf("copyQuietTables names the table %q, which the schema does not hold", table))
		}
	}
	for _, list := range slices.Sorted(maps.Keys(lists)) {
		for _, name := range lists[list] {
			if name = strings.TrimSpace(name); !slices.Contains(held, name) {
				failures = append(failures, fmt.Sprintf("%s names the trigger %q, which the schema does not hold", list, name))
			}
		}
	}
	return failures, nil
}
