package delivery

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

const readinessPolicyLockKey = `hashtextextended('merge-window-readiness-policy:' || $1, 0)`

type windowReadinessPolicy struct {
	Action string `json:"action"`
	githubapp.BranchRulesetSnapshot
}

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

// A ruleset that explicitly stopped applying must disappear from the effective branch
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
		full := "refs/heads/" + branch
		excluded, excludesKnown := matchesReadinessRefPatterns(ref.Exclude, full)
		included, includesKnown := matchesReadinessRefPatterns(ref.Include, full)
		if excluded || ref.Include != nil && includesKnown && !included {
			return len(effective) == 0
		}
		if !excludesKnown || !includesKnown {
			return false
		}
	}
	if len(effective) != len(p.Rules) {
		return false
	}
	want := readinessRuleValues(p.Rules)
	got := readinessRuleValues(effective)
	return want != nil && got != nil && slices.Equal(want, got)
}

func matchesReadinessRefPatterns(patterns []string, ref string) (matched, known bool) {
	known = true
	for _, pattern := range patterns {
		hit, valid := matchesReadinessRefPattern(pattern, ref)
		if hit {
			return true, true
		}
		known = known && valid
	}
	return false, known
}

func matchesReadinessRefPattern(pattern, ref string) (matched, known bool) {
	switch pattern {
	case "~ALL", "~DEFAULT_BRANCH":
		return true, true
	}
	if strings.HasPrefix(pattern, "~") || strings.ContainsAny(pattern, `\`) || strings.Contains(pattern, "[^") {
		return false, false
	}
	hasSets := strings.Contains(pattern, "[")
	if hasSets {
		var valid bool
		if pattern, valid = readinessRefSetsForPath(pattern); !valid {
			return false, false
		}
	}
	if !hasSets && !strings.HasPrefix(pattern, "**/") && !strings.Contains(pattern, "/**/") {
		hit, err := path.Match(pattern, ref)
		return hit, err == nil
	}
	if _, err := path.Match(pattern, ""); err != nil {
		return false, false
	}
	fallbackPattern, fallbackRef := "", ""
	for {
		p, patternTail, patternSlash := strings.Cut(pattern, "/")
		if p == "**" && patternSlash {
			pattern, fallbackPattern, fallbackRef = patternTail, patternTail, ref
			continue
		}
		part, refTail, refSlash := strings.Cut(ref, "/")
		if hit, _ := path.Match(p, part); hit && patternSlash == refSlash {
			if !patternSlash {
				return true, true
			}
			pattern, ref = patternTail, refTail
			continue
		}
		_, tail, more := strings.Cut(fallbackRef, "/")
		if !more {
			return false, true
		}
		pattern, ref, fallbackRef = fallbackPattern, tail, tail
	}
}

func readinessRefSetsForPath(pattern string) (string, bool) {
	var normalized strings.Builder
	normalized.Grow(len(pattern))
	for {
		prefix, after, hasSet := strings.Cut(pattern, "[")
		normalized.WriteString(prefix)
		if !hasSet {
			return normalized.String(), true
		}
		set, rest, closed := strings.Cut(after, "]")
		if !closed || strings.ContainsAny(set, "/[") {
			return "", false
		}
		normalized.WriteByte('[')
		if positive, negated := strings.CutPrefix(set, "!"); negated {
			normalized.WriteByte('^')
			set = positive
		}
		writeMember := func(r rune) {
			if r == '-' {
				normalized.WriteByte('\\')
			}
			normalized.WriteRune(r)
		}
		for set != "" {
			lo, n := utf8.DecodeRuneInString(set)
			writeMember(lo)
			set = set[n:]
			if len(set) > 1 && set[0] == '-' {
				hi, n := utf8.DecodeRuneInString(set[1:])
				if lo <= hi {
					normalized.WriteByte('-')
				}
				writeMember(hi)
				set = set[1+n:]
			}
		}
		normalized.WriteByte(']')
		pattern = rest
	}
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
