package delivery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	// Conflict is whether two deliveries, or a delivery and a read at a server start, gave the ruleset
	// other rules at one revision, which the copy cannot order. The copy holds the ruleset's id alone,
	// and no witness at that revision fills it (recordReadinessPolicy): only a later revision, a
	// deletion, or a read that began after the conflict (recordWindowRulesRead).
	Conflict bool `json:"conflict,omitempty"`
	// Unordered is whether the copy holds the ruleset's id alone because it could not order the event
	// that named the ruleset against the latest list of the rulesets, which did not give it
	// (recordReadinessPolicy, recordWindowRulesRead). The copy does not hold such a ruleset: a later
	// event of it is admitted as for a ruleset with no row.
	Unordered bool `json:"unordered,omitempty"`
	githubapp.BranchRulesetSnapshot
}

// recordReadinessPolicy writes the ruleset of a repository_ruleset event (rulesetWitness) into the
// repository's copy of its rulesets, over an earlier revision. A deletion always replaces it, and
// nothing replaces a deletion: GitHub gives a deleted ruleset's id to no other ruleset, so an edit
// delivered after the deletion is older than it, whatever revision it names. A witness of the same
// revision replaces it only where it carries the ruleset, not its id alone, and carries its rules
// where the stored witness does. Where both carry the ruleset with its rules at the same revision,
// and they are not the same ruleset (sameRuleset, as a read at a server start compares them), the
// copy keeps the ruleset's id alone with a conflict mark: whole-second revisions cannot order two
// edits in one second, and deliveries can come out of order, so the next pass reads the rulesets
// again and settles it. A further witness at that revision cannot settle it, since it too can be
// older than the others, so it leaves the mark.
//
// A ruleset the copy does not hold (no row, or its id alone marked unordered) is one the latest read
// at a server start did not list, or one GitHub made since. Against the copy's boundary
// (recordWindowRulesRead), the read that began at updated_at and whose list had come back by
// listed_until, an event of such a ruleset is:
//
//   - older than the second that read began in: not written where it carries the ruleset. The read's
//     list came after it and did not hold the ruleset, so GitHub had deleted it or applied it to no
//     branch by then;
//   - later than listed_until: written. GitHub's list may have come before it;
//   - else, or where it names the ruleset's id alone (its delivery left the ruleset out): written as
//     the ruleset's id alone, marked unordered. Whole-second revisions cannot say whether the list
//     came before or after it, and the id alone leaves the copy unable to say what the rules require,
//     so the next pass reads the rulesets again and settles it. The mark keeps a later event at such
//     a revision out as well, so that a second edit in the read's seconds does not bring back a
//     ruleset the list did not give.
//
// A deletion is written whatever its revision. A ruleset that the copy holds, whole or by an event
// that named its id alone, is written as above, over an earlier revision.
func recordReadinessPolicy(ctx context.Context, tx pgx.Tx, source windowSource) error {
	witness := rulesetWitness(source)
	if witness.ID <= 0 {
		return fmt.Errorf("%w: a ruleset delivery names no ruleset", errWindowMalformed)
	}
	if err := lockReadinessPolicy(ctx, tx, source.repo); err != nil {
		return err
	}
	var stored windowReadinessPolicy
	err := tx.QueryRow(ctx, `select witness from merge_window_readiness_policy_fences where repo = $1 and ruleset_id = $2`,
		source.repo, witness.ID).Scan(&stored)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	whole := func(p windowReadinessPolicy) bool { return p.Enforcement != "" && p.Rules != nil }
	conflict := err == nil && stored.Action != "deleted" && witness.Action != "deleted" && stored.UpdatedAt.Equal(witness.UpdatedAt) &&
		(stored.Conflict || whole(stored) && whole(witness) && !sameRuleset(stored, witness))
	_, err = tx.Exec(ctx, `insert into merge_window_readiness_policy_fences as f (repo, ruleset_id, recorded_at, witness)
		select $1, $2, clock_timestamp(),
			case when not e.deletion and not e.held and b.since is not null and e.revision <= coalesce(b.until, '-infinity')
				then ($3::jsonb - 'enforcement' - 'rules') || '{"unordered": true}'::jsonb else $3::jsonb end
		from (select coalesce($3::jsonb->>'action', '') = 'deleted' as deletion,
				coalesce($3::jsonb->>'action', '') = 'deleted' or coalesce($3::jsonb->>'enforcement', '') = '' as loose,
				exists (select from merge_window_readiness_policy_fences s where s.repo = $1 and s.ruleset_id = $2
					and not (s.witness ? 'unordered')) as held,
				($3::jsonb->>'updated_at')::timestamptz as revision) e
		left join lateral (select (m.witness->>'updated_at')::timestamptz as since, (m.witness->>'listed_until')::timestamptz as until
			from merge_window_readiness_policy_fences m where m.repo = $1 and m.ruleset_id = $4) b on true
		where e.loose or e.held or b.since is null or e.revision >= date_trunc('second', b.since)
		on conflict (repo, ruleset_id) do update set recorded_at = excluded.recorded_at,
			witness = case when $5 then (excluded.witness - 'enforcement' - 'rules') || '{"conflict": true}'::jsonb
				else excluded.witness end
		where excluded.witness->>'action' = 'deleted'
			or f.witness->>'action' is distinct from 'deleted' and (
				(f.witness->>'updated_at')::timestamptz < (excluded.witness->>'updated_at')::timestamptz
				or (f.witness->>'updated_at')::timestamptz = (excluded.witness->>'updated_at')::timestamptz
					and coalesce(excluded.witness->>'enforcement', '') <> ''
					and (coalesce(jsonb_typeof(excluded.witness->'rules'), 'null') <> 'null'
						or coalesce(jsonb_typeof(f.witness->'rules'), 'null') = 'null'))`,
		source.repo, witness.ID, witness, windowRulesReadID, conflict)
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
