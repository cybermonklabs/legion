package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/dispatchwire/invocations"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

const (
	invocationStateNone      = "none"
	invocationStateInFlight  = "in_flight"
	invocationStateAnswered  = "answered"
	invocationStateCommitted = "committed"
	invocationStateRecovered = "recovered"
)

type invocationReadV2Query struct {
	StepKey []string `query:"step_key"`
}

func (s *server) getInvocationV2(w http.ResponseWriter, r *http.Request) {
	actor, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	id := r.PathValue("id")
	if !requestKeyPattern.MatchString(id) {
		writeError(w, r, apicode.KeyInvalid, fmt.Sprintf("the invocation id must be 1 to %d letters, digits, '.', '_', ':' or '-'",
			contracts.IdempotencyKeyMax))
		return
	}
	requested := v2Query[invocationReadV2Query](r).StepKey
	if len(requested) > maxListLimit {
		writeError(w, r, apicode.InvalidQuery, fmt.Sprintf("step_key names at most %d values (%d named)", maxListLimit, len(requested)))
		return
	}
	for _, key := range requested {
		if !requestKeyPattern.MatchString(key) {
			writeError(w, r, apicode.KeyInvalid, fmt.Sprintf("each step_key must be 1 to %d letters, digits, '.', '_', ':' or '-'",
				contracts.IdempotencyKeyMax))
			return
		}
	}
	digest, steps, err := s.readInvocationSteps(r.Context(), requestKeyLogin(actor, human), id, nil, false)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, invocations.Response{ID: id, Digest: digest, Steps: unionInvocationSteps(steps, requested)})
}

func invocationStepState(status *int, liveLease, hasRecovery, committed bool) string {
	switch {
	case status != nil:
		return invocationStateAnswered
	case liveLease:
		return invocationStateInFlight
	case hasRecovery:
		return invocationStateRecovered
	case committed:
		return invocationStateCommitted
	default:
		return invocationStateNone
	}
}

func (s *server) readInvocationSteps(ctx context.Context, owner, id string, matchingDigest *string, durableOnly bool) (*string, []invocations.Step, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select i.digest, step.step_key, step.status, coalesce(step.live_lease, false),
		       coalesce(step.has_recovery, false), coalesce(step.committed, false)
		from request_invocations i
		left join lateral (
			select s.step_key, k.status,
			       k.status is null and coalesce(k.leased_at >= statement_timestamp() - make_interval(secs => $3), false) as live_lease,
			       k.recovery is not null as has_recovery,
			       k.committed_at is not null as committed
			from request_invocation_steps s
			join request_keys k on k.login = s.login and k.idempotency_key = s.physical_key
			where s.login = i.login and s.generation = i.generation
			  and (not $5::boolean or k.committed_at is not null or k.recovery is not null)
		) step on true
		where i.login = $1 and i.invocation_id = $2
		  and i.created_at >= statement_timestamp() - make_interval(secs => $4)
	`, owner, id, s.keyLease().Seconds(), contracts.IdempotencyKeyTTL.Seconds(), durableOnly)
	if err != nil {
		return nil, nil, fmt.Errorf("read an invocation and its steps: %w", err)
	}
	defer rows.Close()
	var digest *string
	steps := []invocations.Step{}
	for rows.Next() {
		var bound string
		var key *string
		var status *int
		var liveLease, hasRecovery, committed bool
		if err := rows.Scan(&bound, &key, &status, &liveLease, &hasRecovery, &committed); err != nil {
			return nil, nil, fmt.Errorf("scan an invocation step: %w", err)
		}
		if matchingDigest != nil && bound != *matchingDigest {
			return nil, []invocations.Step{}, nil
		}
		if digest == nil {
			digest = &bound
		}
		if key != nil {
			steps = append(steps, invocations.Step{Key: *key, State: invocationStepState(status, liveLease, hasRecovery, committed), Status: status})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read an invocation's steps: %w", err)
	}
	slices.SortFunc(steps, func(left, right invocations.Step) int { return strings.Compare(left.Key, right.Key) })
	return digest, steps, nil
}

func unionInvocationSteps(stored []invocations.Step, requested []string) []invocations.Step {
	if len(requested) == 0 {
		return stored
	}
	keys := slices.Clone(requested)
	slices.Sort(keys)
	keys = slices.Compact(keys)
	steps := make([]invocations.Step, 0, len(stored)+len(keys))
	at := 0
	for _, key := range keys {
		for at < len(stored) && stored[at].Key < key {
			steps = append(steps, stored[at])
			at++
		}
		if at < len(stored) && stored[at].Key == key {
			steps = append(steps, stored[at])
			at++
		} else {
			steps = append(steps, invocations.Step{Key: key, State: invocationStateNone})
		}
	}
	return append(steps, stored[at:]...)
}

func (s *server) durableInvocationSteps(ctx context.Context, owner string, input *invocationInput) ([]invocations.Step, error) {
	if input == nil {
		return []invocations.Step{}, nil
	}
	_, steps, err := s.readInvocationSteps(ctx, owner, input.id, &input.digest, true)
	return steps, err
}
