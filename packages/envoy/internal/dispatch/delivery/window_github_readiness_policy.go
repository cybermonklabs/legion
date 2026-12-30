package delivery

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const readinessPolicyLockKey = `hashtextextended('merge-window-readiness-policy:' || $1, 0)`

func lockReadinessPolicy(ctx context.Context, tx pgx.Tx, repo string) error {
	return store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(`+readinessPolicyLockKey+`)`, repo)
}

func lockReadinessPolicyShared(ctx context.Context, tx pgx.Tx, repo string) error {
	return store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock_shared(`+readinessPolicyLockKey+`)`, repo)
}

type windowReadinessPolicy struct {
	Action string `json:"action"`
	githubapp.BranchRulesetSnapshot
}

// recordReadinessPolicy writes the ruleset of a repository_ruleset event (rulesetWitness) into the
// repository's copy of its rulesets, over an earlier revision. A deletion always replaces it, and
// nothing replaces a deletion: GitHub gives a deleted ruleset's id to no other ruleset, so an edit
// delivered after the deletion is older than it, whatever revision it names. A witness of the same
// revision replaces it only where it carries the ruleset, not its id alone, and carries its rules
// where the stored witness does. A ruleset the copy holds no row of is written only where its
// revision is not older than the copy's boundary (recordWindowRulesRead): the latest read at a
// server start did not list it, so an older edit or creation of it, delivered after that read, names
// a ruleset GitHub had deleted or applied to no branch by then. GitHub's revisions have whole
// seconds, so the boundary is the second the read began in. A deletion, and a witness of the
// ruleset's id alone, are written whatever their revision: the id alone leaves the copy unable to
// say what the rules require, so the next pass reads the rulesets again and settles it.
func recordReadinessPolicy(ctx context.Context, tx pgx.Tx, source windowSource) error {
	witness := rulesetWitness(source)
	if witness.ID <= 0 {
		return fmt.Errorf("%w: a ruleset delivery names no ruleset", errWindowMalformed)
	}
	if err := lockReadinessPolicy(ctx, tx, source.repo); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `insert into merge_window_readiness_policy_fences (repo, ruleset_id, recorded_at, witness)
		select $1, $2, clock_timestamp(), $3::jsonb
		where $3::jsonb->>'action' = 'deleted' or coalesce($3::jsonb->>'enforcement', '') = ''
			or exists (select from merge_window_readiness_policy_fences s where s.repo = $1 and s.ruleset_id = $2)
			or not exists (select from merge_window_readiness_policy_fences b where b.repo = $1 and b.ruleset_id = $4
				and ($3::jsonb->>'updated_at')::timestamptz < date_trunc('second', (b.witness->>'updated_at')::timestamptz))
		on conflict (repo, ruleset_id) do update set recorded_at = excluded.recorded_at, witness = excluded.witness
		where excluded.witness->>'action' = 'deleted'
			or merge_window_readiness_policy_fences.witness->>'action' is distinct from 'deleted' and (
				(merge_window_readiness_policy_fences.witness->>'updated_at')::timestamptz < (excluded.witness->>'updated_at')::timestamptz
				or (merge_window_readiness_policy_fences.witness->>'updated_at')::timestamptz = (excluded.witness->>'updated_at')::timestamptz
					and coalesce(excluded.witness->>'enforcement', '') <> ''
					and (coalesce(jsonb_typeof(excluded.witness->'rules'), 'null') <> 'null'
						or coalesce(jsonb_typeof(merge_window_readiness_policy_fences.witness->'rules'), 'null') = 'null'))`,
		source.repo, witness.ID, witness, windowRulesReadID)
	return err
}

func readinessRuleValues(rules []githubapp.BranchRuleEvidence) []string {
	values := make([]string, 0, len(rules))
	for _, rule := range rules {
		if rule.Type == "" {
			return nil
		}
		var parameters any
		if len(rule.Parameters) != 0 {
			decoder := json.NewDecoder(bytes.NewReader(rule.Parameters))
			decoder.UseNumber()
			if err := decoder.Decode(&parameters); err != nil {
				return nil
			}
		}
		normal, err := json.Marshal(parameters)
		if err != nil {
			return nil
		}
		values = append(values, rule.Type+"\x00"+string(normal))
	}
	slices.Sort(values)
	return values
}
