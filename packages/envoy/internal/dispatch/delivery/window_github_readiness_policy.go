package delivery

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

// readinessPolicyLockKey serializes a repository's policy event and observation writes.
const readinessPolicyLockKey = `hashtextextended('merge-window-readiness-policy:' || $1, 0)`

// windowReadinessPolicy is a ruleset revision delivered by GitHub, possibly without its body.
type windowReadinessPolicy struct {
	Action string `json:"action"`
	githubapp.BranchRulesetSnapshot
}

// recordReadinessPolicy records a ruleset's newest delivery under the repository's policy lock.
func recordReadinessPolicy(ctx context.Context, tx pgx.Tx, source windowSource) error {
	witness := source.readinessPolicy
	if witness == nil {
		id, _ := strconv.ParseInt(source.p["ruleset_id"], 10, 64)
		witness = &windowReadinessPolicy{Action: source.p["action"], BranchRulesetSnapshot: githubapp.BranchRulesetSnapshot{ID: id}}
		if at := envelopeTime(source.p["ruleset_updated_at"]); at != nil {
			witness.UpdatedAt = *at
		}
	}
	// This is also the barrier for the first observation, before any facts row exists.
	// The writer takes the shared lock only for a short DB transaction, never on GitHub I/O.
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(`+readinessPolicyLockKey+`)`, source.repo); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `insert into merge_window_readiness_policy_fences (repo, ruleset_id, recorded_at, witness)
		values ($1, $2, clock_timestamp(), $3)
		on conflict (repo, ruleset_id) do update set recorded_at = excluded.recorded_at, witness = excluded.witness
		where (merge_window_readiness_policy_fences.witness->>'updated_at')::timestamptz <= (excluded.witness->>'updated_at')::timestamptz
			or excluded.witness->>'action' = 'deleted'`, source.repo, witness.ID, witness)
	return err
}

// readReadinessPolicies returns every policy witness and the latest database time among them.
func (r *WindowReconcile) readReadinessPolicies(ctx context.Context, repo string) ([]windowReadinessPolicy, time.Time, error) {
	rows, err := r.pool.Query(ctx, `select witness, recorded_at from merge_window_readiness_policy_fences where repo = $1`, repo)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer rows.Close()
	var policies []windowReadinessPolicy
	var policyAt time.Time
	for rows.Next() {
		var witness windowReadinessPolicy
		var at time.Time
		if err := rows.Scan(&witness, &at); err != nil {
			return nil, time.Time{}, err
		}
		policies = append(policies, witness)
		if at.After(policyAt) {
			policyAt = at
		}
	}
	return policies, policyAt, rows.Err()
}

// matches requires an inactive or non-applying ruleset to be absent from the effective branch
// rules. For an active ruleset, the exact contribution must match the witnessed revision.
func (p windowReadinessPolicy) matches(branch string, effective []githubapp.BranchRuleEvidence) bool {
	if p.ID <= 0 {
		return false
	}
	if p.Action == "deleted" || p.Enforcement == "disabled" || p.Enforcement == "evaluate" {
		return len(effective) == 0
	}
	if p.Enforcement != "active" || p.Rules == nil {
		return false
	}
	if ref := p.Conditions.RefName; ref != nil {
		// An omitted include list does not prove non-applicability. Unless an
		// exclusion matches, the window still needs to compare the effective rules.
		condition := *ref
		if condition.Include == nil {
			condition.Include = []string{"~ALL"}
		}
		applies, err := condition.MatchesBranch(branch, true)
		if err != nil {
			return false
		}
		if !applies {
			return len(effective) == 0
		}
	}
	if len(effective) != len(p.Rules) {
		return false
	}
	want := readinessRuleValues(p.Rules)
	got := readinessRuleValues(effective)
	return want != nil && got != nil && slices.Equal(want, got)
}

// readinessRuleValues normalizes each rule for an order-independent comparison.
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

// verifyReadinessPolicies checks which revisions the effective rules show. If a delivery omitted
// its body, only a repository-visible snapshot at least as recent can stand in for it.
func (r *WindowReconcile) verifyReadinessPolicies(ctx context.Context, repo windowRepo, rules windowRulesRead,
	policies []windowReadinessPolicy) error {
	for _, p := range policies {
		actual := rules.byRuleset[p.ID]
		if p.matches(rules.branch, actual) {
			continue
		}
		if p.ID > 0 && p.Action != "deleted" && p.Rules == nil && !p.UpdatedAt.IsZero() {
			// An omitted body can be recovered with a repository-visible revision read.
			// Read it every time until another webhook supplies the full witness, so
			// a later worker cannot restore older branch rules using the omitted body.
			token, err := r.github.RepositoryToken(ctx, repo.owner, repo.name)
			if err != nil {
				return err
			}
			snapshot, err := r.github.BranchRuleset(ctx, token, repo.owner, repo.name, p.ID)
			if err == nil && !snapshot.UpdatedAt.Before(p.UpdatedAt) &&
				(windowReadinessPolicy{BranchRulesetSnapshot: snapshot}).matches(rules.branch, actual) {
				continue
			}
		}
		return fmt.Errorf("effective branch rules do not show the delivered policy of ruleset %d", p.ID)
	}
	return nil
}
